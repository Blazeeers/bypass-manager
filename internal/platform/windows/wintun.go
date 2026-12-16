//go:build windows

package windows

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"unsafe"
)

// wintun.dll — сторонний TUN-драйвер (WireGuard/Wintun). Проект без внешних
// зависимостей: загрузка через syscall (LoadDLL по абсолютному доверенному пути
// + FindProc по имени). DLL нет рядом с бинарником — честный отказ (без ложного
// успеха). Elevated-процесс хэлпера уже повышен (UAC), поэтому вызовы wintun
// выполняются напрямую.
//
// Публичный API wintun (wintun.h): WintunCreateAdapter(Name, TunnelType,
// *GUID) -> handle (0 — ошибка, GetLastError); WintunCloseAdapter(handle);
// WintunOpenAdapter(Name); WintunDeleteDriver() — удаление ВСЕГО драйвера.
// Отдельного удаления одного адаптера в API нет.

// wintunTunnelType — строка типа туннеля wintun для нашего TUN-адаптера.
// wintun.h не определяет тип туннеля (TunnelType — свободная строка, которую
// передаёт вызывающий); значение должно совпадать с типом TUN, зарегистрированным
// в драйвере владельца. Требует подтверждения до реального исполнения.
const wintunTunnelType = "bypass-tun"

// errWintunMissing — wintun.dll недоступен (не найден/не загружен/нет функции):
// честный отказ TUN-операции, без ложного успеха.
var errWintunMissing = errors.New("wintun.dll недоступен: TUN-адаптер не может быть создан")

// wintunBackend — функции wintun (шв): create/close. Продакшн заполняется
// loadWintun (LoadDLL + FindProc); тесты подставляют фейк. handle — дескриптор
// адаптера WINTUN_ADAPTER_HANDLE (uintptr; 0 — ошибка).
type wintunBackend struct {
	create func(name, tunnelType string) (uintptr, error)
	close  func(handle uintptr)
}

// loadWintunExeDir загружает wintun.dll из каталога бинарника хэлпера
// (доверенный абсолютный путь — без DLL-preloading). Отсутствие DLL/функций —
// пустой бэкенд (TUN-операции честно отказывают).
func loadWintunExeDir() wintunBackend {
	exe, err := os.Executable()
	if err != nil {
		return wintunBackend{}
	}
	return loadWintun(filepath.Join(filepath.Dir(exe), "wintun.dll"))
}

// loadWintun загружает wintun.dll по пути и разрешает функции по имени
// (WintunCreateAdapter/WintunCloseAdapter). DLL остаётся загруженной на время
// работы бэкенда (дескрипторы процедур должны оставаться действительными).
// Любая неудача — пустой бэкенд (честный отказ при вызове).
func loadWintun(path string) wintunBackend {
	if path == "" {
		return wintunBackend{}
	}
	dll, err := syscall.LoadDLL(path)
	if err != nil {
		return wintunBackend{}
	}
	createProc, err := dll.FindProc("WintunCreateAdapter")
	if err != nil {
		return wintunBackend{}
	}
	closeProc, err := dll.FindProc("WintunCloseAdapter")
	if err != nil {
		return wintunBackend{}
	}
	return wintunBackend{
		create: func(name, tunnelType string) (uintptr, error) {
			np, err := syscall.UTF16PtrFromString(name)
			if err != nil {
				return 0, err
			}
			tp, err := syscall.UTF16PtrFromString(tunnelType)
			if err != nil {
				return 0, err
			}
			// RequestedGUID опционален (wintun.h _In_opt_) — передаём 0 (nil).
			r, _, _ := createProc.Call(uintptr(unsafe.Pointer(np)), uintptr(unsafe.Pointer(tp)), 0)
			if r == 0 {
				return 0, syscall.GetLastError()
			}
			return r, nil
		},
		close: func(handle uintptr) {
			closeProc.Call(handle)
		},
	}
}

// CreateTUNAdapter создаёт TUN-адаптер wintun с именем name. Имя должно содержать
// маркер владельца "bypass-tun" (isOurTUN) — посторонние имена не создаём. Тип
// туннеля — wintunTunnelType. После создания закрываем наш дескриптор (адаптер
// остаётся устройством). Ошибка — если адаптер не создан (без ложного успеха).
func (w wintunBackend) CreateTUNAdapter(name string) error {
	if !isOurTUN(name) {
		return fmt.Errorf("создание TUN: имя %q без маркера владельца %q — отказ", name, tunOwnerMarker)
	}
	if w.create == nil {
		return errWintunMissing
	}
	h, err := w.create(name, wintunTunnelType)
	if err != nil {
		return err
	}
	if w.close != nil {
		w.close(h)
	}
	return nil
}

// RemoveTUNAdapter — честный отказ: в публичном API wintun нет удаления одного
// адаптера (только WintunDeleteDriver — удаление всего драйвера, что задело бы
// чужие TUN, например рабочий Tailscale, и является высоким риском, исключённым
// владельцем). Удаление устройства — отдельное решение владельца.
func (w wintunBackend) RemoveTUNAdapter(name string) error {
	if !isOurTUN(name) {
		return fmt.Errorf("удаление TUN: имя %q без маркера владельца %q — отказ", name, tunOwnerMarker)
	}
	return errors.New("удаление TUN-адаптера wintun недоступно: в API wintun нет удаления одного адаптера; удаление устройства — высокий риск (исключён владельцем)")
}
