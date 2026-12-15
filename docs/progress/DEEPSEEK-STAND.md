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

## Omarchy VM (образ владельца, 15 декабря 2026)

Образ: `C:\Users\Egor Egorov\Downloads\omarchy-4.6.1-x86.iso` (6 427 947 008 байт, SHA-256 `9421056D1963885737E2748CCD8E4C64776A04C335588C8DD70C97B621D4A594`), запущен в QEMU 11.2.0-rc4 под UEFI (OVMF `edk2-x86_64-code.fd`), TCG, 4 vCPU, 4 GiB RAM, диск 40 GiB (`vms/omarchy-live/disk.qcow2`), VNC `127.0.0.1:5901`, монитор `127.0.0.1:5601`, SSH `127.0.0.1:2223` (стендовый ключ `keys/id_ed25519`, пользователь `omarchy`, sudo без пароля). Загрузка live-сессии Omarchy 4.6.1 под TCG заняла около 10 минут; SSH-доступ настроен через добавление стендового ключа в `~/.ssh/authorized_keys` из live-терминала.

Подтверждённая среда сессии (через SSH):
- `loginctl show-session`: `Type=wayland`, `Desktop=Hyprland`, `Remote=no`, `State=active`; `systemctl --user is-system-running` → `running`; `DBUS_SESSION_BUS_ADDRESS=unix:path=/run/user/1000/bus`.
- `hyprctl version`: Hyprland 0.57.2 (commit 11cbc6c577b84ffb1edf4df3fc5b6128c3ae6947), подпись инстанса `11cbc6c577b84ffb1edf4df3fc5b6128c3ae6947_1797364569_1551388738`.
- Гость: Omarchy, Linux 7.3.6-17-omarchy x86_64, 4 CPU, 3.9 GiB RAM, корень live-образа 2.0 GiB (≈1.5 GiB свободно), Go 1.27.4 установлен через `pacman -Sy go` по разрешению владельца, git/curl/pacman/hyprctl/loginctl присутствуют.

Прогоны в live-сессии Omarchy на HEAD `035ab8f5` (код `28e2b40` + журнал), `CGO_ENABLED=0`:
| Проверка | Результат |
|---|---|
| `go build ./...` | OK, 5m35s (TCG) |
| `go vet ./...` | OK |
| `go test -count=1 -timeout 1500s ./...` | все пакеты ok, 5m06s; единственный сбой первого холодного прогона — `TestSupervisor_RealWorkerGracefulStopNoProcessAfter` (тайм-аут помощника 5s на холодной сборке под TCG), повторный прогон `./internal/supervisor` — ok 0.55s |
| `go test -tags integration -count=1 -timeout 1500s ./tests/integration ./internal/...` | все ok, 2m52s |
| `go test -tags system -count=1 -timeout 1500s -v -run '^TestHosted$' ./tests/system` | PASS 22.18s: Lifecycle (worker PID 18498 → 18516 → stopped), Recovery, Updater, Load (RSS ~8.4→13.5 MiB, fds 13), Resilience; лог `results/omarchy-hosted-live-4.6.1.log` |

Ограничения: образ live (не установленная система на диске), без реальных системных изменений сети/прокси; Windows-гость не запускался по указанию владельца (образ `D:\Torrent\ru_windows_11_25h2_Pro_x64_2026_26200.7840.iso` скачан, SHA-256 `4CA08E4FA3181DDB1AC8EDFBCCE681B07ADD2BA2D064B7538B37E261F7A913B5`; попытка загрузки под TCG UEFI упёрлась в таймаут DVD в OVMF).

### Linux Backend (DS3-03, 15 декабря 2026)

Добавлен продакшн `internal/platform/linux/exec_backend.go` (`ExecBackend`, `ExecRunner`) и исправлен `Adapter.Service()` (имя пользовательской службы по умолчанию `bypass-manager.service`; ранее было пустым). В живой Omarchy-сессии подтверждено наличие `gsettings`, `ip`, `systemctl`, `hyprctl`; `gsettings get org.gnome.system.proxy mode` → `'none'`; `XDG_RUNTIME_DIR=/run/user/1000 systemctl --user is-active dbus-broker.service` → `active`; `go test ./internal/platform/...` в госте — все пакеты ok. Реальное применение/откат прокси/автозапуска/TUN/службы в живой сессии, отказ прав, конец сеанса/логин/reboot и подключение Backend к daemon (DS3-02) ещё не выполнялись.

### Живые проверки Linux Backend в Omarchy (liveguest, 15 декабря 2026)

В живой сессии Omarchy 4.6.1 выполнены реальные тесты `internal/platform/linux/exec_backend_live_test.go` (тег `liveguest`, `go test -tags liveguest -run TestLive ./internal/platform/linux` — PASS 12.1s):
- `TestLiveProxyAutostartRoundTrip`: gsettings `org.gnome.system.proxy`: исходно `mode=none`; `Adapter.SystemProxy().Apply(Enabled:true)` → `Verify` даёт `Enabled=true, OwnerTag=bypass-tray`; `Restore(previous)` возвращает `mode=none`, файл метки владельца удалён; `.desktop` автозапуска: Apply → файл с `Exec=bypass-manager serve` → Restore → файл удалён.
- `TestLiveTUNAndServiceRoundTrip`: создан `tun`-интерфейс `bypass-t0` через `sudo -n ip tuntap add`; `TUNList` его видит; `Adapter.TUN().Apply(Enabled:false, OwnerService)` удаляет через `sudo -n ip link delete dev`; `Verify` показывает отсутствие TUN. Временный пользовательский unit `bypass-live-test.service` (`systemd --user`): `Adapter.Service().Apply(start)` → независимая проверка `is-active` = active → попытка из сеанса отклонена (`Denied`) → `Cancel(stop)` → `is-active` = inactive; unit и файл удалены.
- Состояние после тестов: `gsettings mode=none`, TUN-интерфейсов нет, autostart-файла нет, служба inactive. Не проверялись: конец сеанса/логин/reboot, отказ прав ОС для TUN, перечень неподдерживаемых окружений.

### DS3-02: подключение Linux Backend к бинарю (15 декабря 2026)

`internal/daemon` не импортирует `internal/platform` (depguard сохранён): добавлена DI-точка `daemon.PlatformProbe`/`SetPlatformProbe`/`RunWithProbe`, а связывание живёт в `cmd/bypass-manager` (`platform_probe_linux.go`: `linux.NewAdapter(linux.NewExecBackend())` → четыре реальных порта; `platform_probe_other.go`: `nil` → health честно `platform.available=false` с причиной). `core.health` отдаёт `platform.{available, resources:[{resource, enabled, owner?, error?}], reason?}`. В живой Omarchy 4.6.1 собран linux-бинарник, запущен `bypass-manager serve -data-dir /tmp/bmdata`, вызван `bypass-ctl status` по реальному IPC: `platform.available=true`, реальные ресурсы прочитаны (`system_proxy`, `autostart`, `tun`, `service` — все enabled=false), `core.health` status=ok, worker running, readiness diagnostics true. Не подключено: IPC-методы изменения платформенных ресурсов (сейчас только чтение через health), Windows Backend.
