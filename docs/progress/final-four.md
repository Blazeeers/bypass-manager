# final-four — журнал сессии (4 → 2 → 1 → 3)

ОС: Windows 11, PowerShell 7, Go 1.27.4 windows/amd64, Git 2.55.0.
Репозиторий: `C:\Users\Egor Egorov\bypass-manager-deepseek`, ветка `Go-migration`, база `a5cdd1c61b1f5e37f092de4a908b96a3e3025f35`.
На машине: реальные Xray/sing-box не установлены; привилегированные сетевые проверки выполняются только имитацией (отдельной VM нет).

## База (a5cdd1c)
- `go test -count=1 -timeout 240s ./...`: PASS, exit 0.
- `go vet -tags 'integration components' ./...`: PASS, exit 0.
- race baseline: TODO.
- Исходная инвентаризация сервисного хардкода: п. раздела 4 ниже.

## Фаза 4 — независимость от имён сервисов
| Критерий | Статус | Тест | Результат | SHA | Следующий шаг |
|---|---|---|---|---|---|
| Ordered_paths целиком (включая 3-й путь), учёт механизмов | PASS | TestThreePathChainEvaluation (`internal/kernel/routing/phase4_test.go`) | PASS | текущий | — |
| Встроенные/legacy группы переопределяются данными, старый домен удаляется, откат | PASS | TestOverrideBuiltinGroupRemovesOldDomainAndRollsBack, TestOverrideLegacyMessengerChainAllowed (`servicecatalog/phase4_test.go`) | PASS | текущий | — |
| Вымышленная группа с 3 путями и переименование ID без изменения поведения | PASS | TestCatalogDataDrivenThreePaths, TestRenameGroupDoesNotChangeDecision | PASS | текущий | — |
| Xray full:/domain:, sing-box domain/domain_suffix; удалённый matcher не возвращается через geosite | PASS | TestCatalogDecisionDoesNotReaddRemovedGeosite; golden xray-* обновлены | PASS | текущий | — |
| Legacy-ключи только адаптер: youtube_via_vpn/discord_via/telegram_mode | PASS (адаптер) | существующие plan/routing tests | PASS | текущий | — |
| health.go: без switch по именам сервисов, решение по group path | PASS | TestPlannerRecoveryRespectsForcedVPN + пакет daemon | PASS | текущий | — |
| devcheck arch/parity | PASS | `go run ./cmd/devcheck arch|parity` | pass | текущий | — |

Изменения фазы 4: `policy_fallback.go` (обобщённый обход ordered_paths, pathAvailable), `catalog.go` (снят запрет переопределять цепочку legacy-групп), `config.go` (ServiceRoute.xrayDomains без geosite; legacy-списки только без решений каталога), `health.go` (решение по group path, адаптер legacy полей HealthEnv), golden `testdata/domain/expected/xray/*`.

## Фаза 2 — выбор VPN
| Критерий | Статус | Тест | Результат | SHA | Следующий шаг |
|---|---|---|---|---|---|
| Выбор по RTT/TTFB + goodput (quality.Score, class general), порог ≥5 баллов и ≥20% выигрыша | PASS (локальный HTTPS-приёмник) | TestPhase2SelectsFasterReceiver | PASS | текущий | — |
| Победитель подтверждается фактическими байтами приёмника (≥4096 Б через выход) | PASS (httptest TLS) | TestAlternateMeasuredVPN, TestPhase2SelectsFasterReceiver | PASS | текущий | — |
| Недоступный альтернативный выход не выбирается; PlanFlow не ставит его primary | PASS | TestPhase2UnavailableAlternative | PASS | текущий | — |
| Бюджет (Reserve 2×limit, Commit), metered, отмена/поколение/сеть | PASS | TestAlternateMeasuredVPN (metered) | PASS | текущий | — |
| Закрепление потоков и переход к следующему разрешённому кандидату | PASS (существующий механизм flowproxy Allowed) | TestFlowproxyPinsExistingTCPAfterSwitch, TestDecideFailedAllowedNoDirectFallback | PASS | текущий | — |
| Реальный второй VPN/два хоста-приёмника | BLOCKED (нет второй реальной VPN/VM на машине) | сценарий — tools/lab + локальный httptest-эквивалент | локально PASS | текущий | вынести в отдельный полевой прогон |

Изменения: `internal/daemon/alternate.go` (проба возвращает байты/ttfb/goodput, оценка quality.Score, порог 5 баллов + 20%, событие node.changed с ttfb и receiver_bytes), тест `internal/daemon/phase2_test.go`.

## Фаза 1 — UDP
TODO.

## Фаза 3 — TUN
TODO.

## Финальные команды / CI
TODO.
