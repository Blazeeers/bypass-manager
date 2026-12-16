//go:build windows

package windows

import (
	"errors"
	"testing"
)

// fakeWintunCalls — записи вызовов фейк-wintun для офлайн-проверки.
type fakeWintunCalls struct {
	created []string
	closed  []uintptr
}

// fakeWintun — wintun-бэкенд с фейк-функциями (без wintun.dll).
func fakeWintun(calls *fakeWintunCalls, createErr error) wintunBackend {
	return wintunBackend{
		create: func(name, tunnelType string) (uintptr, error) {
			if createErr != nil {
				return 0, createErr
			}
			calls.created = append(calls.created, name+"|"+tunnelType)
			return 0x1234, nil // фиктивный дескриптор
		},
		close: func(h uintptr) { calls.closed = append(calls.closed, h) },
	}
}

// TestCreateTUNAdapterSuccess — создание: имя с маркером передаётся в wintun с
// типом туннеля, дескриптор закрывается, ошибки нет.
func TestCreateTUNAdapterSuccess(t *testing.T) {
	calls := &fakeWintunCalls{}
	w := fakeWintun(calls, nil)
	if err := w.CreateTUNAdapter("bypass-tun0"); err != nil {
		t.Fatal(err)
	}
	if len(calls.created) != 1 || calls.created[0] != "bypass-tun0|"+wintunTunnelType {
		t.Errorf("создано = %v, хотим bypass-tun0|<тип>", calls.created)
	}
	if len(calls.closed) != 1 || calls.closed[0] != 0x1234 {
		t.Errorf("дескриптор не закрыт = %v", calls.closed)
	}
}

// TestCreateTUNAdapterForeignNameRefused — имя без маркера владельца (например
// рабочий Tailscale TUN) не создаётся: отказ, вызов wintun не происходит.
func TestCreateTUNAdapterForeignNameRefused(t *testing.T) {
	calls := &fakeWintunCalls{}
	w := fakeWintun(calls, nil)
	if err := w.CreateTUNAdapter("Tailscale Tunnel"); err == nil {
		t.Error("чужое имя — отказ")
	}
	if len(calls.created) != 0 {
		t.Errorf("чужой адаптер не должен создаваться: %v", calls.created)
	}
}

// TestCreateTUNAdapterFailNoFalseSuccess — отказ wintun (драйвер не установлен и
// т.п.) — ошибка, без ложного успеха; дескриптор не закрывался бы.
func TestCreateTUNAdapterFailNoFalseSuccess(t *testing.T) {
	calls := &fakeWintunCalls{}
	w := fakeWintun(calls, errors.New("драйвер не установлен"))
	if err := w.CreateTUNAdapter("bypass-tun0"); err == nil {
		t.Error("отказ создания — ошибка (без ложного успеха)")
	}
	if len(calls.closed) != 0 {
		t.Errorf("при отказе дескриптор не закрывается: %v", calls.closed)
	}
}

// TestCreateTUNAdapterMissingDLL — wintun.dll недоступен (create == nil) —
// типизированный честный отказ errWintunMissing.
func TestCreateTUNAdapterMissingDLL(t *testing.T) {
	w := wintunBackend{} // create == nil
	if err := w.CreateTUNAdapter("bypass-tun0"); !errors.Is(err, errWintunMissing) {
		t.Errorf("нет wintun.dll — errWintunMissing, получено %v", err)
	}
}

// TestRemoveTUNAdapterHonestRefusal — удаление: чужое имя — отказ; наше имя —
// честный отказ (в API wintun нет удаления одного адаптера), без ложного успеха.
func TestRemoveTUNAdapterHonestRefusal(t *testing.T) {
	calls := &fakeWintunCalls{}
	w := fakeWintun(calls, nil)
	if err := w.RemoveTUNAdapter("Tailscale Tunnel"); err == nil {
		t.Error("чужое имя — отказ")
	}
	if err := w.RemoveTUNAdapter("bypass-tun0"); err == nil {
		t.Error("удаление нашего адаптера — честный отказ (без ложного успеха)")
	}
}

// TestHelperBackendTUNDelegates — helperBackend делегирует TUNCreate/TUNRemove
// wintun-бэкенду (создание с маркером проходит, удаление честно отказывает).
func TestHelperBackendTUNDelegates(t *testing.T) {
	calls := &fakeWintunCalls{}
	b := newHelperBackendWithTUN(fakeWintun(calls, nil))
	if err := b.TUNCreate("bypass-tun0"); err != nil {
		t.Fatal(err)
	}
	if len(calls.created) != 1 {
		t.Errorf("TUNCreate не делегирован: %v", calls.created)
	}
	if err := b.TUNRemove("bypass-tun0"); err == nil {
		t.Error("TUNRemove — честный отказ")
	}
}
