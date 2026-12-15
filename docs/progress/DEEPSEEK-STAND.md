# Стенд VM DeepSeek (локальный, вне Git)

Дата: 2026-12-15. Хост: Windows 11 Home (build 26300), Ryzen 7 3700X, 64 GB RAM, процесс без прав администратора.

## Доступное железо и ограничения
- `Virtualization Enabled In Firmware: No` — SVM/VT-x в прошивке выключен; включение только владельцем в BIOS/UEFI.
- Hyper-V в редакции Home отсутствует; `VirtualMachinePlatform` и `Microsoft-Windows-Subsystem-Linux` выключены (включение требует администратора и перезагрузки).
- Установлен 7-Zip; QEMU 11.2.0-rc4 распакован из официального установщика в пользовательский каталог без установки в систему.

## Раскладка (вне репозитория)
- `D:\bypass-vm-stand\` — `qemu\`, `images\`, `seeds\`, `keys\` (стендовый SSH-ключ, не публикуется), `scripts\vm.py`, `vms\<имя>\disk.qcow2`, `logs\`, `results\`, `share\`.
- `stand.config.json` — локальная конфигурация стенда; пример с фиктивными значениями — [stand.example.json](stand.example.json).
- `images\alpine-stand-base.qcow2` — подготовленная база: Alpine Linux 3.25.0 (cloudinit qcow2, kernel 7.3.7-1-virt), корень 8.4 GiB, Go 1.27.5 (CGO выключен), bash, curl, ca-certificates, sshd.
- Чистый снимок = свежий qcow2-overlay поверх базы (`vm.py rollback <имя>`); база не изменяется, результаты выгружаются на хост до отката.
- SHA-256 базы: `310F1481099609E84F0A59670E926F341D5C4CE0E2A8E43DAA87C41F24475FF7` (`results\base-image.sha256`).

## Прогоны в госте (Alpine 3.25.0, QEMU TCG, 4 vCPU, 3 GiB, kernel 7.3.7-1-virt)
Репозиторий HEAD `83a6b5c561639fce3c81d5514a3a612b3e4acac7` доставлен `git archive` в `/root/bypass-manager`.

| Проверка | Результат |
|---|---|
| `go build ./...` (CGO_ENABLED=0) | OK, 2m44s холодная сборка в TCG |
| `go vet ./...` | OK |
| `go test -count=1 -timeout 1200s ./...` | все пакеты ok, 2m36s |
| `go test -tags integration -count=1 -timeout 1500s ./tests/integration ./internal/...` | все ok; `tests/integration` 38.5s, `internal/daemon` 38.1s, `internal/storage` 78.3s |
| `go test -tags system -count=1 -timeout 1500s -v -run '^TestHosted$' ./tests/system` | PASS 14.6s: Lifecycle (worker PID 9922 → 9941 → stopped), Recovery, Updater, Load, Resilience; лог `results\system-test-hosted-alpine-3.25.log` |

## Доказательство чистого возврата
1. В госте созданы `/root/ROLLBACK-MARKER.txt` и `/tmp/dirty-artifact`, журнал теста выгружен на хост в `results\`.
2. `vm.py rollback clean`: QEMU остановлен, overlay удалён, создан новый overlay от базы.
3. После загрузки: `marker-exists=NO`, `tmp-artifact-exists=NO`, `repo-exists=NO`, корень снова 502.0M занято, Go 1.27.5 на месте. Гостевые процессы прежнего запуска отсутствуют (новый QEMU PID).

## Что этим стендом не проверено
- Windows-гость (bypass-tray): нужен Windows-образ/лицензия и аппаратная виртуализация (или другой гипервизор с правами администратора). Process tests для Windows идут в CI `windows-latest`, но не в VM с независимым наблюдением.
- Реальная сессия Omarchy (Hyprland/Wayland, systemd --user, D-Bus, gsettings, NetworkManager): в Alpine-госте только SSH-сессия root; системные адаптеры Linux на целевой ОС остаются непроверенными (DS3-03).
- Реальный сетевой выход Xray и реальные подписки: использованы только синтетические локальные цели.
