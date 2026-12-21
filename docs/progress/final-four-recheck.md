# final-four-recheck — журнал контрольной ревизии b09f795

База: `b09f7950452b0590c90793b2b59a0d7eabfc1d4f` (HEAD == origin/Go-migration на старте).
Окружение: Windows 11, PowerShell 7, Go 1.27.4 windows/amd64; нет gcc (race локально недоступен),
нет Linux/VM и реальных VPN; привилегированные операции на основной машине не выполняются.

Формат: критерий — симптом → тест → исправление → команда → наблюдение → SHA → остаток.
Статусы: PASS (локально доказано), FAIL, BLOCKED (нет среды), NOT_RUN.

## Исходные проверки (до правок)

- `go test -count=1 -timeout 300s ./...` (лог `bm-recheck/baseline-unit.txt`): FAIL —
  `internal/supervisor TestSupervisor_RealWorkerGracefulStopNoProcessAfter`
  («штатная остановка вернула supervisor: лимит перезапусков исчерпан»); все прочие пакеты ok.
  Это исходный сбой окружения/таймингов supervisor, к правкам отношения не имеет.
- `go vet -tags 'integration components' ./...`: PASS (exit 0).
- Воспроизведение T1: `go test -count=1 -run '^TestReviewSplit$' ./internal/daemon` до правок →
  `tun_split accepted but adaptive session is nil` (FAIL).

## P0 · tun_split до исполнителя (T1–T4)

Симптом: settings.patch принимает `capture_mode=tun_split`, `buildRoutingInput` даёт
`TunSplit=true, TunEnabled=false, AdaptiveAll=true`, но `newAdaptive` возвращал nil из-за
`cfg.TunEnabled`; `confirmSessionExecutor` передавал `FullTunnel = settings.TunEnabled`
(т.е. split становился полным туннелем).

Исправление:
- `internal/domain/config/config.go`: `Input.CaptureMode()` (tun_split→tun_full→existing_proxy) и
  `Input.FullTunnel()` = `TunEnabled && !TunSplit` (только строгий режим).
- `internal/domain/routing/settings.go`: `Settings.Capture()`, `ValidateCapturePatch` —
  конфликтующие явные `tun_enabled`+`capture_mode` в одном патче отклоняются.
- `internal/daemon/settings.go`: проверка конфликта в `handleSettingsPatch`.
- `internal/daemon/adaptive.go`: `newAdaptive` не блокирует split; full/all по-прежнему без сессии;
  split с ручной политикой (reachability off) не становится `all_captured`.
- `internal/daemon/executor.go`: `ExecutorCandidate.CaptureMode`; `FullTunnel` только из
  `routingInput.FullTunnel()`; ошибка `capability_missing` от платформы → `reason_code=capability_missing`.
- `cmd/bypass-manager/executor.go`, `external.go`: режим захвата передаётся явно; `tun_full`
  без adaptive; `tun_split` с собственным TUN узла отклоняется до изменений системы;
  `tun_split` идёт в `openSplitTunnel`; ошибка режима — до загрузки узла.
- `cmd/bypass-manager/capture.go`, `tunnel_windows.go`, `tunnel_other.go`: `openSplitTunnel`
  возвращает `capability_missing` на Windows и не-Windows, пока нет привязки исходящих сокетов
  движка к физическому выходу (защита от рекурсивного захвата direct). Маршруты не трогаются.

| Критерий | Статус | Доказательство | Остаток |
|---|---|---|---|
| T1 TestReviewSplit | PASS | `go test -count=1 -run '^TestReviewSplit$' ./internal/daemon` до: FAIL («session is nil»), после: ok | — |
| T2 исполнитель получает split+adaptive, full строгий | PASS (daemon-кандидат), PASS (cmd-валидация) | `TestReviewSplitCandidateAndFullStrict`, `TestReviewCaptureModeConflict`, `TestReviewSplitPlatformRefusal`, `TestReviewUnknownCaptureRejected` | платформенный запуск split = capability_missing (см. T3) |
| T3 приложение без прокси → две цели через разные выходы (TCP+UDP, по журналам получателей) | BLOCKED (Windows и Linux) | `openSplitTunnel` отказывает `capability_missing` до системных изменений; реальные получатели в разных выходах не запускались | нужна VM/привилегии + привязка сокетов движка к физическому интерфейсу |
| T4 DNS/IPv6, отказ, повторная остановка, без утечек и чужих изменений | BLOCKED (Windows и Linux) | защитный отказ до изменений; реальный TUN не поднимался | нужна изолированная VM; сценарий — `tools/lab`/CI wintun-live |

