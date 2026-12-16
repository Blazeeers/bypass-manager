//go:build windows

package windows

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sync"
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
var errWintunMissing = errors.New("нужна проверенная wintun.dll 0.14.1 amd64 рядом с bypass-manager.exe")

// wintunBackend — функции wintun (шв): create/close. Продакшн заполняется
// loadWintun (LoadDLL + FindProc); тесты подставляют фейк. handle — дескриптор
// адаптера WINTUN_ADAPTER_HANDLE (uintptr; 0 — ошибка).
type wintunBackend struct {
	create func(name, tunnelType string) (uintptr, error)
	close  func(handle uintptr)
	owner  *tunRegistry
}

// tunRegistry — владелец TUN-ресурса (R08): дескриптор создателя удерживается
// до подтверждённой остановки. Закрытие дескриптора удаляет созданный адаптер
// (wintun.h 0.14.1, WINTUN_CLOSE_ADAPTER_FUNC), поэтому раннее закрытие —
// дефект: адаптер не доживает до конца сеанса. При выходе процесса-владельца
// ОС закрывает дескриптор — адаптер возвращается автоматически (ограниченное
// восстановление без привилегированного процесса без механизма завершения).
type tunRegistry struct {
	mu      sync.Mutex
	handles map[string]uintptr
}

func newTUNRegistry() *tunRegistry { return &tunRegistry{handles: map[string]uintptr{}} }

func (r *tunRegistry) set(name string, h uintptr) {
	r.mu.Lock()
	r.handles[name] = h
	r.mu.Unlock()
}

// take — забрать дескриптор владельца (подтверждённая остановка); повторный
// вызов для того же имени дескриптор не возвращает (закрытие не повторяется).
func (r *tunRegistry) take(name string) (uintptr, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	h, ok := r.handles[name]
	if ok {
		delete(r.handles, name)
	}
	return h, ok
}

func (r *tunRegistry) held(name string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	_, ok := r.handles[name]
	return ok
}

// forceRelease — симуляция преждевременного выхода владельца (тесты): все
// удерживаемые дескрипторы закрываются ровно по одному разу.
func (r *tunRegistry) forceRelease(closeFn func(uintptr)) int {
	r.mu.Lock()
	hs := r.handles
	r.handles = map[string]uintptr{}
	r.mu.Unlock()
	for _, h := range hs {
		closeFn(h)
	}
	return len(hs)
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
	// Use only the AMD64 library shipped in the verified upstream 0.14.1 archive.
	if runtime.GOARCH != "amd64" || !filepath.IsAbs(path) {
		return wintunBackend{}
	}
	raw, err := os.ReadFile(path)
	if err != nil || fmt.Sprintf("%x", sha256.Sum256(raw)) != "e5da8447dc2c320edc0fc52fa01885c103de8c118481f683643cacc3220dafce" {
		return wintunBackend{}
	}
	dll, err := syscall.LoadDLL(path)
	if err != nil {
		return wintunBackend{}
	}
	funcs := map[string]*syscall.Proc{}
	for _, name := range []string{"WintunCreateAdapter", "WintunCloseAdapter", "WintunStartSession", "WintunEndSession", "WintunGetRunningDriverVersion", "WintunGetReadWaitEvent"} {
		proc, err := dll.FindProc(name)
		if err != nil {
			dll.Release()
			return wintunBackend{}
		}
		funcs[name] = proc
	}
	createProc, closeProc := funcs["WintunCreateAdapter"], funcs["WintunCloseAdapter"]
	var mu sync.Mutex
	sessions := map[uintptr]uintptr{}
	return wintunBackend{
		owner: newTUNRegistry(),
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
			r, _, callErr := createProc.Call(uintptr(unsafe.Pointer(np)), uintptr(unsafe.Pointer(tp)), 0)
			if r == 0 {
				return 0, fmt.Errorf("WintunCreateAdapter: %w", callErr)
			}
			version, _, verErr := funcs["WintunGetRunningDriverVersion"].Call()
			if version == 0 {
				closeProc.Call(r)
				return 0, fmt.Errorf("WintunGetRunningDriverVersion: %w", verErr)
			}
			session, _, startErr := funcs["WintunStartSession"].Call(r, 0x400000)
			if session == 0 {
				closeProc.Call(r)
				return 0, fmt.Errorf("WintunStartSession: %w", startErr)
			}
			event, _, evErr := funcs["WintunGetReadWaitEvent"].Call(session)
			if event == 0 {
				funcs["WintunEndSession"].Call(session)
				closeProc.Call(r)
				return 0, fmt.Errorf("WintunGetReadWaitEvent: %w", evErr)
			}
			mu.Lock()
			sessions[r] = session
			mu.Unlock()
			return r, nil
		},
		close: func(handle uintptr) {
			mu.Lock()
			session := sessions[handle]
			delete(sessions, handle)
			mu.Unlock()
			if session != 0 {
				funcs["WintunEndSession"].Call(session)
			}
			closeProc.Call(handle)
		},
	}
}

// CreateTUNAdapter создаёт TUN-адаптер wintun с именем name. Имя должно содержать
// маркер владельца "bypass-tun" (isOurTUN) — посторонние имена не создаём. Тип
// туннеля — wintunTunnelType. R08: дескриптор создателя удерживается владельцем
// до подтверждённой остановки (раннее закрытие удалило бы адаптер). Ошибка —
// если адаптер не создан (без ложного успеха); при ошибке удерживать нечего.
func (w wintunBackend) CreateTUNAdapter(name string) error {
	if !isOurTUN(name) {
		return fmt.Errorf("создание TUN: имя %q без маркера владельца %q — отказ", name, tunOwnerMarker)
	}
	if w.create == nil {
		return errWintunMissing
	}
	if w.owner == nil || w.owner.held(name) {
		return errors.New("нет свободного владельца Wintun")
	}
	h, err := w.create(name, wintunTunnelType)
	if err != nil {
		return err
	}

	w.owner.set(name, h)
	return nil
}

// RemoveTUNAdapter — подтверждённая остановка: ровно одно закрытие удерживаемого
// дескриптора (удаляет этот адаптер; WintunDeleteDriver не используется — он
// задел бы чужие TUN). Повторный вызов для того же имени закрытие не повторяет.
func (w wintunBackend) RemoveTUNAdapter(name string) error {
	if !isOurTUN(name) {
		return fmt.Errorf("удаление TUN: имя %q без маркера владельца %q — отказ", name, tunOwnerMarker)
	}
	if w.owner == nil {
		return errors.New("удаление TUN: реестр владельца не подключён")
	}
	h, ok := w.owner.take(name)
	if !ok {
		return fmt.Errorf("удаление TUN: адаптер %q не удерживается владельцем (уже возвращён или не создавался)", name)
	}
	if w.close != nil {
		w.close(h)
	}
	return nil
}
