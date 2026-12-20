//go:build windows

package zapret2

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"unsafe"

	"github.com/Blazeeers/bypass-manager/internal/service"
)

// Кандидаты установки winws2 на Windows (zapret-win-bundle переносим;
// единого стандартного каталога нет — проверяем известные расположения).
// Пути проходят через a.path (песочница тестов).
func winws2Candidates(a *Adapter) []string {
	var out []string
	add := func(base string) {
		if base == "" {
			return
		}
		base = a.path(base)
		out = append(out,
			filepath.Join(base, "zapret2"),
			filepath.Join(base, "zapret-win-bundle"),
		)
	}
	add(os.Getenv("ProgramFiles"))
	add(os.Getenv("ProgramFiles(x86)"))
	add(os.Getenv("LocalAppData"))
	return out
}

// detectExternalWindows — обнаружение внешней установки winws2: сборка,
// разрядность, обязательные библиотеки (Cygwin), состояние WinDivert.
// Отсутствие зависимости показывается до запуска; драйвер не устанавливается.
func (a *Adapter) detectExternalWindows(ctx context.Context) service.Detection {
	var found string
	var machine uint16
	var peErr error
	for _, dir := range winws2Candidates(a) {
		exe := filepath.Join(dir, "winws2.exe")
		if _, err := os.Lstat(exe); err != nil {
			continue
		}
		machine, peErr = peMachine(exe)
		if peErr != nil {
			continue // битый файл — не считаем установкой
		}
		if _, err := os.Lstat(filepath.Join(dir, "cygwin1.dll")); err != nil {
			return service.Detection{
				Mode:   service.ModeExternal,
				Owner:  "файловая система (" + dir + ")",
				Reason: "найден winws2 без Cygwin-библиотек: запуск невозможен",
				Action: "восстановите состав сборки (cygwin1.dll)",
			}
		}
		found = dir
		break
	}
	if found == "" {
		return service.Detection{Mode: service.ModeAbsent, Reason: "внешняя установка winws2 не обнаружена"}
	}
	if !winws2MachineOK(machine, winwsHostArch()) {
		return service.Detection{
			Mode:   service.ModeExternal,
			Owner:  "файловая система (" + found + ")",
			Reason: fmt.Sprintf("сборка winws2 %s несовместима с хостом", peMachineName(machine)),
			Action: "установите совместимую сборку",
		}
	}
	// Состояние системного компонента WinDivert (read-only).
	driverState := a.windivertState()
	return service.Detection{
		Mode:    service.ModeExternal,
		Owner:   "файловая система (" + found + ")",
		Version: peMachineName(machine),
		Reason:  "обнаружена внешняя установка winws2 (" + peMachineName(machine) + "), WinDivert: " + driverState,
		Action:  "остановите внешнюю службу, если нужно управление ядром",
	}
}

// windivertState — состояние драйвера WinDivert (read-only: sc query).
func (a *Adapter) windivertState() string {
	out, err := a.run("sc", "query", "WinDivert")
	if err != nil {
		if _, ferr := os.Lstat(a.path(`C:\Windows\System32\drivers\Windivert.sys`)); ferr != nil {
			return "драйвер не установлен"
		}
		return "драйвер есть, служба не отвечает (sc query недоступен)"
	}
	low := strings.ToLower(out)
	switch {
	case strings.Contains(low, "running"):
		return "active"
	case strings.Contains(low, "stopped"):
		return "установлен, остановлен"
	}
	return "неизвестно"
}

// windowsPrereqs — предпосылки managed-запуска winws2: WinDivert-драйвер и
// права администратора. Драйвер автоматически не устанавливается.
func (a *Adapter) windowsPrereqs(ctx context.Context) error {
	if _, err := os.Lstat(a.path(`C:\Windows\System32\drivers\Windivert.sys`)); err != nil {
		return errors.New("драйвер WinDivert не установлен: запустите внешнюю установку вручную (автоустановка запрещена)")
	}
	if !isAdmin() {
		return errors.New("winws2 требует прав администратора (WinDivert)")
	}
	return nil
}

// isAdmin — член ли текущий поток в группе администраторов (CheckTokenMembership).
func isAdmin() bool {
	advapi32 := syscall.NewLazyDLL("advapi32.dll")
	convert := advapi32.NewProc("ConvertStringSidToSidW")
	check := advapi32.NewProc("CheckTokenMembership")
	free := advapi32.NewProc("LocalFree")
	sidStr := syscall.StringToUTF16Ptr("S-1-5-32-544")
	sidPtr, _, _ := convert.Call(uintptr(unsafe.Pointer(sidStr)))
	if sidPtr == 0 {
		return false
	}
	defer free.Call(sidPtr)
	var result int32
	ok, _, _ := check.Call(0, sidPtr, uintptr(unsafe.Pointer(&result)))
	return ok != 0 && result != 0
}
