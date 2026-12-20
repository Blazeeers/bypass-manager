package zapret2

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/Blazeeers/bypass-manager/internal/service"
)

// Каталог установки zapret2 по умолчанию (сверка с bypass-omarchy 925f9f2:
// /opt/zapret2, юнит zapret2.service).
const linuxInstallDir = "/opt/zapret2"

// Каталоги юнитов systemd (как Z2_UNIT_DIRS в omarchy zapret2-state.sh).
var linuxUnitDirs = []string{
	"/etc/systemd/system",
	"/usr/lib/systemd/system",
	"/usr/local/lib/systemd/system",
	"/lib/systemd/system",
}

// detectExternalLinux — обнаружение внешней установки zapret2 на Linux.
// Различает: нет установки; есть каталог без юнита; юнит без systemd;
// inactive; failed; active без подтверждённой готовности; ready.
// Только чтение: ни unit, ни таймеры, ни правила не изменяются.
func (a *Adapter) detectExternalLinux(ctx context.Context) service.Detection {
	installDir := a.path(linuxInstallDir)
	dirExists := false
	if st, err := os.Lstat(installDir); err == nil && st.IsDir() {
		dirExists = true
	} else if _, err := os.Lstat(filepath.Join(installDir, "config")); err == nil {
		dirExists = true
	}
	unitPath := a.findLinuxUnit("zapret2.service")
	unitExists := unitPath != ""

	if !dirExists && !unitExists {
		// След zapret первого поколения — не zapret2 (не подменяем имя).
		return service.Detection{Mode: service.ModeAbsent, Reason: "внешняя установка zapret2 не обнаружена"}
	}

	// Юнит есть — проверяем состояние через systemctl (если доступен).
	if unitExists {
		out, err := a.run("systemctl", "is-active", "zapret2.service")
		state := strings.TrimSpace(out)
		if err != nil && !a.systemctlPresent() {
			return service.Detection{
				Mode:   service.ModeExternal,
				Owner:  "systemd (юнит " + unitPath + ")",
				Reason: "systemd недоступен: состояние службы не установлено",
				Action: "проверьте установку вручную",
			}
		}
		switch state {
		case "active":
			return service.Detection{
				Mode:   service.ModeExternal,
				Owner:  "systemd (zapret2.service)",
				Reason: "внешняя служба активна: второй запуск заблокирован",
				Action: "остановите внешнюю службу, если нужно управление ядром",
			}
		case "failed":
			return service.Detection{
				Mode:   service.ModeExternal,
				Owner:  "systemd (zapret2.service)",
				Reason: "внешняя служба в состоянии failed",
				Action: "проверьте журнал systemctl status zapret2.service",
			}
		case "inactive", "unknown":
			return service.Detection{
				Mode:   service.ModeExternal,
				Owner:  "systemd (zapret2.service)",
				Reason: "внешняя служба не активна (" + state + ")",
			}
		}
		return service.Detection{
			Mode:   service.ModeUnknown,
			Owner:  "systemd (zapret2.service)",
			Reason: "состояние службы не распознано: " + state,
		}
	}

	// Каталог без юнита: установка есть, служба отсутствует.
	return service.Detection{
		Mode:   service.ModeExternal,
		Owner:  "файловая система (" + linuxInstallDir + ")",
		Reason: "каталог установки без systemd-юнита: запуск не выполняется автоматически",
	}
}

// findLinuxUnit — первый существующий файл юнита из каталогов (без systemctl:
// детект работает и без dbus, как в omarchy).
func (a *Adapter) findLinuxUnit(name string) string {
	for _, dir := range linuxUnitDirs {
		p := a.path(dir)
		if _, err := os.Lstat(filepath.Join(p, name)); err == nil {
			return filepath.Join(dir, name)
		}
	}
	return ""
}

// systemctlPresent — доступен ли systemctl (отсутствие — отдельное состояние).
func (a *Adapter) systemctlPresent() bool {
	_, err := a.run("systemctl", "--version")
	return err == nil
}

// linuxPrereqs — предпосылки managed-запуска nfqws2 на Linux (отказ до
// запуска): root-права и поддержка NFQUEUE ядром.
func (a *Adapter) linuxPrereqs(ctx context.Context) error {
	if os.Geteuid() != 0 {
		return errors.New("nfqws2 требует root-прав (перехват NFQUEUE)")
	}
	// Модуль ядра nfnetlink_queue: read-only проверка /proc/modules.
	if raw, err := os.ReadFile(a.path("/proc/modules")); err == nil {
		if !strings.Contains(string(raw), "nfnetlink_queue") && !strings.Contains(string(raw), "nf_queue") {
			return errors.New("ядро не поддерживает NFQUEUE (модуль nfnetlink_queue не загружен)")
		}
	}
	return nil
}
