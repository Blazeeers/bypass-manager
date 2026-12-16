//go:build windows

package windows

import (
	"fmt"
	"strings"
	"syscall"
	"unsafe"
)

// UAC-запуск elevated-хэлпера (W2). Демон непривилегирован; elevated-операции
// (TUN/служба) выполняет хэлпер, запущенный повышенным через UAC "runas".
// ShellExecuteW "runas" запускает detached-процесс (UAC-prompt: согласие
// владельца); канал связи — сокет демона, адрес и токен передаются аргументами
// (-socket/-token). Путь к хэлперу — доверенный бинарник комплекта (не от GUI).

var shell32 = syscall.NewLazyDLL("shell32.dll")

var procShellExecuteW = shell32.NewProc("ShellExecuteW")

// shellExecuteW — шв для инъекции в тестах (продакшн — ShellExecuteW "runas").
// Возвращает код HINSTANCE (> 32 — успех, <= 32 — ошибка SE_ERR_*).
var shellExecuteW = func(verb, file, params string) uintptr {
	v, _ := syscall.UTF16PtrFromString(verb)
	f, _ := syscall.UTF16PtrFromString(file)
	p, _ := syscall.UTF16PtrFromString(params)
	r, _, _ := procShellExecuteW.Call(0, uintptr(unsafe.Pointer(v)), uintptr(unsafe.Pointer(f)),
		uintptr(unsafe.Pointer(p)), 0, 1) // SW_SHOWNORMAL
	return r
}

// HelperParams — аргументы запуска роли helper: первым элементом идёт роль
// (общий диспетчер cmd/bypass-manager переключается по args[0]; без роли
// диспетчер возвращает код 2), затем параметры канала. Значения с пробелами
// или кавычками экранируются по правилам Windows. Токен в сообщениях об
// ошибках не используется.
func HelperParams(socketAddr, token string) (string, error) {
	if socketAddr == "" || token == "" {
		return "", fmt.Errorf("helper params: нужны адрес сокета и токен")
	}
	return "helper -socket " + quoteWin(socketAddr) + " -token " + quoteWin(token), nil
}

// quoteWin — экранирование аргумента Windows: кавычки при пробелах/кавычках,
// внутренние кавычки удваиваются.
func quoteWin(v string) string {
	if !strings.ContainsAny(v, " \t\"") {
		return v
	}
	return "\"" + strings.ReplaceAll(v, "\"", "\\\"") + "\""
}

// LaunchHelperElevated запускает хэлпер повышенным (UAC "runas") с аргументами
// роли helper и канала (HelperParams). Возвращает ошибку при отказе запуска
// (код <= 32, включая отказ UAC — владелец отклонил prompt). Ложного успеха нет.
func LaunchHelperElevated(helperPath, socketAddr, token string) error {
	if helperPath == "" || socketAddr == "" || token == "" {
		return fmt.Errorf("UAC-запуск: нужны путь хэлпера, адрес сокета и токен")
	}
	params, perr := HelperParams(socketAddr, token)
	if perr != nil {
		return perr
	}
	r := shellExecuteW("runas", helperPath, params)
	if r <= 32 {
		return fmt.Errorf("UAC-запуск хэлпера отклонён (код %d; включая отказ владельца в prompt)", r)
	}
	return nil
}
