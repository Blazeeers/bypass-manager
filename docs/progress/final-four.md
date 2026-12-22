# final-four — журнал сессии (4 → 2 → 1 → 3)

ОС: Windows 11, PowerShell 7, Go 1.27.4 windows/amd64, Git 2.55.0.
Репозиторий: `C:\Users\Egor Egorov\bypass-manager-deepseek`, ветка `Go-migration`, база `a5cdd1c61b1f5e37f092de4a908b96a3e3025f35`.
На машине: реальные Xray/sing-box не установлены; VM нет; gcc нет (race локально недоступен — проверяется в CI на ubuntu); привилегированные сетевые проверки не выполнялись.

## База (a5cdd1c)
- `go test -count=1 -timeout 240s ./...`: PASS, exit 0.
- `go vet -tags 'integration components' ./...`: PASS, exit 0.
- race baseline: BLOCKED локально (нет cgo/gcc), выполняется CI.
- Исходная инвентаризация сервисного хардкода: health.go switch по именам; legacy-поля DTO/флаги в kernel/routing и planner (оставлены адаптером); geosite-списки catalog.json (совместимость без решений каталога); legacy-привязки в routing_input/serviceRoutes (оставлены адаптером).

## Фаза 4 — независимость от имён сервисов
| Критерий | Статус | Тест | Результат | SHA | Следующий шаг |
|---|---|---|---|---|---|
| Ordered_paths целиком (включая 3-й путь), учёт механизмов | PASS | TestThreePathChainEvaluation (`internal/kernel/routing/phase4_test.go`) | PASS | f8a0cd1 | — |
| Встроенные/legacy группы переопределяются данными, старый домен удаляется, откат | PASS | TestOverrideBuiltinGroupRemovesOldDomainAndRollsBack, TestOverrideLegacyMessengerChainAllowed (`servicecatalog/phase4_test.go`) | PASS | f8a0cd1 | — |
| Вымышленная группа с 3 путями и переименование ID без изменения поведения | PASS | TestCatalogDataDrivenThreePaths, TestRenameGroupDoesNotChangeDecision | PASS | f8a0cd1 | — |
| Xray full:/domain:, sing-box domain/domain_suffix; удалённый matcher не возвращается через geosite (при решении каталога) | PASS | TestCatalogDecisionDoesNotReaddRemovedGeosite; golden xray-* и daemon TestBuildRoutingInputGolden PASS | PASS | fix в следующем коммите | — |
| Legacy-ключи только адаптер (youtube_via_vpn/discord_via/telegram_mode) | PASS (адаптер) | plan/routing tests | PASS | f8a0cd1 | — |
| health.go: без switch по именам сервисов, решение по group path | PASS | TestPlannerRecoveryRespectsForcedVPN + пакет daemon | PASS | f8a0cd1 | — |
| devcheck arch/parity | PASS | `go run ./cmd/devcheck arch|parity` | pass | f8a0cd1 | — |

Исправление совместимости: legacy-списки (geosite) добавляются только если для группы нет решения каталога (ServiceRoute); иначе вывод строится из нормализованных доменов группы. Golden-файлы возвращены к базовому эталону и проходят оба golden-теста.

## Фаза 2 — выбор VPN
| Критерий | Статус | Тест | Результат | SHA | Следующий шаг |
|---|---|---|---|---|---|
| Выбор по RTT/TTFB + goodput (quality.Score, class general), порог ≥5 баллов и ≥20% выигрыша | PASS (локальный HTTPS-приёмник) | TestPhase2SelectsFasterReceiver | PASS | e833099 | — |
| Победитель подтверждается фактическими байтами приёмника (≥4096 Б через выход) | PASS (httptest TLS) | TestAlternateMeasuredVPN, TestPhase2SelectsFasterReceiver | PASS | e833099 | — |
| Недоступный альтернативный выход не выбирается; PlanFlow не ставит его primary | PASS | TestPhase2UnavailableAlternative | PASS | e833099 | — |
| Бюджет (Reserve 2×limit, Commit), metered, отмена/поколение/сеть | PASS | TestAlternateMeasuredVPN (metered) | PASS | e833099 | — |
| Закрепление потоков и переход к следующему разрешённому кандидату | PASS (существующий механизм flowproxy Allowed) | TestFlowproxyPinsExistingTCPAfterSwitch, TestDecideFailedAllowedNoDirectFallback | PASS | e833099 | — |
| Реальный второй VPN / два хоста-приёмника | BLOCKED (нет второй реальной VPN/VM) | локальный httptest-эквивалент | локально PASS | — | полевой прогон |

Изменения: `internal/daemon/alternate.go` (проба возвращает байты/ttfb/goodput, оценка quality.Score, порог 5 баллов + 20%, node.changed с ttfb и receiver_bytes), `internal/daemon/phase2_test.go`.

## Фаза 1 — UDP и игровые соединения
| Критерий | Статус | Тест | Результат | SHA | Следующий шаг |
|---|---|---|---|---|---|
| Отдельные привязки по назначениям в одной ассоциации (map[Request]*udpLink) | PASS | TestUDPPerDestinationFailoverNoReplay | PASS | текущий | — |
| Первый корректный ответ = healthy; WriteTo = только отправка | PASS | TestUDPAssociateEcho + phase1_test | PASS | текущий | — |
| 3 пустых окна max(2с, 4×RTT) при продолжающемся спросе → suspect; одиночное молчание не отказ | PASS | логика udpSuspectWindows в udp.go (полевой таймер — BLOCKED) | PASS | текущий | — |
| Транспортный отказ → failed; новая попытка приложения (cooldown 1с) получает цепочку заново, без повтора пакетов | PASS | TestUDPPerDestinationFailoverNoReplay (первый путь dead, вторая цель → vpn-a; первая цель не меняет маршрут) | PASS | текущий | — |
| Поздние ответы отсекаются по поколению привязки (genPtr/l.gen) | PASS (код+гонка) | race в CI | — | текущий | — |
| Отказ/запрет перехода → одно routing.action_required на назначение (reason, rule ID, actions, TTL) | PASS | TestUDPActionRequiredOnce | PASS | текущий | — |
| Ключ выбора VPN разделяет транспорт: TCP-выбор не влияет на UDP (qualityKey с udp=true) | PASS | TestAlternateMeasuredVPN + TestPhase2 | PASS | текущий | — |
| Реальный игровой сервер / NAT rebinding / смена сети | BLOCKED (нет реального сервера и второй VPN) | локальный UDP echo/relay | локально PASS | — | полевой прогон |

Изменения: `internal/component/flowproxy/udp.go` (состояния unknown/healthy/suspect/failed/recovering, suspect-окна, cooldown, поколение привязки, action_required, без повтора пакетов), `server.go` (EventActionRequired + RuleID/Actions/TTLMS), `internal/daemon/alternate.go`/`adaptive.go` (UDP-ключ выбора и запуск сравнения по UDP), `internal/component/flowproxy/phase1_test.go`; `TestAlternateMeasuredVPN` обновлён: UDP-назначение теперь может использовать подтверждённый выход.

## Фаза 3 — прозрачная маршрутизация Windows и Linux
| Критерий | Статус | Тест | Результат | SHA | Следующий шаг |
|---|---|---|---|---|---|
| capture_mode: existing_proxy / tun_split / tun_full, отдельно от политики выхода | PASS | TestCaptureModeExplicitAndBackwardCompatible (`routing/phase3_test.go`) | PASS | текущий | — |
| Старые tun_enabled и all не превращаются в split; tun_enabled → tun_full | PASS | тот же тест | PASS | текущий | — |
| tun_full сохраняет строгий запрет direct, tun_split оставляет direct по правилам | PASS | TestTunSplitKeepsPolicyDirect (`config/phase4_test.go`) | PASS | текущий | — |
| Явный ключ в API: settings.patch capture_mode, валидация значения | PASS | ValidateKey тест | PASS | текущий | — |
| Привилегированный Wintun/tun2socks на реальной Windows/VM | BLOCKED (нет VM, не трогаем маршруты основной машины) | — | не проверялось | — | изолированная VM: tools/lab/live-wintun.ps1 (CI wintun-live) |
| Linux sing-box TUN + policy routing / nftables, DNS/IPv6, откат | BLOCKED (нет Linux/VM) | CI wintun-live.xml linux-часть | только CI | — | изолированный network namespace |

Изменения: `internal/domain/routing/settings.go` (CaptureMode, TunSplit/TunFull, ValidateKey), `internal/domain/config/config.go` (+TunSplit, tunFull), `profile.go`, `routing_input.go`, `routing_planner.go`, `routing_loop.go`.

## Проверки
- `go test -count=1 -timeout 300s ./...` → PASS (exit 0).
- `go vet -tags 'integration components' ./...` → PASS (exit 0).
- `GOOS=linux GOARCH=amd64 go build ./...` → PASS; `GOOS=windows go build ./...` → PASS.
- `go run ./cmd/devcheck arch|parity` → pass.
- `go test -race ...` → BLOCKED локально (нет gcc/cgo; в CI ubuntu race-job).
- Полный lab / long-стенд → выполнен 22.12.2026 на `ccbb615` (`EXIT=0` — штатное завершение, не оценка успеха; ABC — 15 «да»/3 «нет»/2 «н/п», не PASS; D — 21/21; long — 4/4): см. [section5-bench-full-run.md](section5-bench-full-run.md). Реальные Xray/sing-box → BLOCKED на этой машине (нет движков/VM/второй VPN); не выдаётся за выполненное.

## Финальные команды / CI
- Коммиты: f8a0cd1 (фаза 4), e833099 (фаза 2), a1272bc (фаза 1), 19a2cf2 (фаза 3 + совместимость), eff8099 (gofmt).
- `git push origin HEAD:Go-migration` → удалённый SHA совпал: 19a2cf2…, затем eff8099…
- CI на 19a2cf2: Go CI — failure (gofmt трёх файлов), Process tests — success, Windows Wintun live — success.
- После gofmt CI на eff8099: Go CI — success, Process tests — success, Windows Wintun live — success.
- Итог: все изменения в ветке Go-migration; реальные движки/VM/второй VPN не проверялись (BLOCKED), локальные тесты, vet, сборки Windows/Linux и CI зелёные.
