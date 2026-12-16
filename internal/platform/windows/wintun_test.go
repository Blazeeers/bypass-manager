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

// fakeWintun — wintun-бэкенд с фейк-функциями (без wintun.dll) и реестром
// владельца (R08: фиктивные дескрипторы).
func fakeWintun(calls *fakeWintunCalls, createErr error) wintunBackend {
	return wintunBackend{
		owner: newTUNRegistry(),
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

// TestCreateTUNAdapterHoldsDescriptor — R08.4: после Start закрытий ноль;
// во время владения ресурс наблюдается (дескриптор удерживается). Раннее
// закрытие удалило бы адаптер (wintun.h 0.14.1) — этого больше нет.
func TestCreateTUNAdapterHoldsDescriptor(t *testing.T) {
	calls := &fakeWintunCalls{}
	w := fakeWintun(calls, nil)
	if err := w.CreateTUNAdapter("bypass-tun0"); err != nil {
		t.Fatal(err)
	}
	if len(calls.created) != 1 || calls.created[0] != "bypass-tun0|"+wintunTunnelType {
		t.Errorf("создано = %v, хотим bypass-tun0|<тип>", calls.created)
	}
	if len(calls.closed) != 0 {
		t.Errorf("после Start закрытий нет, получено %v", calls.closed)
	}
	if !w.owner.held("bypass-tun0") {
		t.Error("ресурс не наблюдается: дескриптор не удерживается владельцем")
	}
}

// TestRemoveTUNAdapterClosesOnce — R08.4: после Stop закрытие одно (ровно
// удерживаемый дескриптор); повторный Stop закрытие не повторяет.
func TestRemoveTUNAdapterClosesOnce(t *testing.T) {
	calls := &fakeWintunCalls{}
	w := fakeWintun(calls, nil)
	if err := w.CreateTUNAdapter("bypass-tun0"); err != nil {
		t.Fatal(err)
	}
	if err := w.RemoveTUNAdapter("bypass-tun0"); err != nil {
		t.Fatal(err)
	}
	if len(calls.closed) != 1 || calls.closed[0] != 0x1234 {
		t.Errorf("закрытие после Stop = %v, хотим один раз 0x1234", calls.closed)
	}
	if w.owner.held("bypass-tun0") {
		t.Error("ресурс всё ещё удерживается после Stop")
	}
	if err := w.RemoveTUNAdapter("bypass-tun0"); err == nil {
		t.Error("повторный Stop — ошибка (адаптер не удерживается)")
	}
	if len(calls.closed) != 1 {
		t.Errorf("повторный Stop повторил закрытие: %v", calls.closed)
	}
}

// TestCreateTUNAdapterFailNoLeak — R08.4: ошибка после (не)создания — удерживать
// нечего, закрытий нет, ложного успеха нет.
func TestCreateTUNAdapterFailNoLeak(t *testing.T) {
	calls := &fakeWintunCalls{}
	w := fakeWintun(calls, errors.New("драйвер не установлен"))
	if err := w.CreateTUNAdapter("bypass-tun0"); err == nil {
		t.Error("отказ создания — ошибка (без ложного успеха)")
	}
	if len(calls.closed) != 0 {
		t.Errorf("при отказе закрытий нет, получено %v", calls.closed)
	}
	if w.owner.held("bypass-tun0") {
		t.Error("при отказе ресурс не удерживается")
	}
}

// TestOwnerPrematureExitAndRecovery — R08.4: преждевременный выход владельца
// (все дескрипторы закрыты ровно по разу) и повторный запуск после
// восстановления: создание снова работает, остановка — снова по одному разу.
func TestOwnerPrematureExitAndRecovery(t *testing.T) {
	calls := &fakeWintunCalls{}
	w := fakeWintun(calls, nil)
	if err := w.CreateTUNAdapter("bypass-tun0"); err != nil {
		t.Fatal(err)
	}
	if n := w.owner.forceRelease(w.close); n != 1 {
		t.Errorf("преждевременный выход: закрыто %d, хотим 1", n)
	}
	if len(calls.closed) != 1 || calls.closed[0] != 0x1234 {
		t.Errorf("закрытие при выходе владельца = %v", calls.closed)
	}
	if err := w.RemoveTUNAdapter("bypass-tun0"); err == nil {
		t.Error("остановка после выхода владельца — ошибка (ресурс уже возвращён ОС)")
	}
	if len(calls.closed) != 1 {
		t.Errorf("закрытие не повторено: %v", calls.closed)
	}
	// Повторный запуск после восстановления.
	if err := w.CreateTUNAdapter("bypass-tun0"); err != nil {
		t.Fatal(err)
	}
	if !w.owner.held("bypass-tun0") {
		t.Error("ресурс не удерживается после повторного запуска")
	}
	if err := w.RemoveTUNAdapter("bypass-tun0"); err != nil {
		t.Fatal(err)
	}
	if len(calls.closed) != 2 {
		t.Errorf("итоговые закрытия = %v, хотим два (по одному на сеанс)", calls.closed)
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

// TestCreateTUNAdapterMissingDLL — wintun.dll недоступен (create == nil) —
// типизированный честный отказ errWintunMissing.
func TestCreateTUNAdapterMissingDLL(t *testing.T) {
	w := wintunBackend{} // create == nil
	if err := w.CreateTUNAdapter("bypass-tun0"); !errors.Is(err, errWintunMissing) {
		t.Errorf("нет wintun.dll — errWintunMissing, получено %v", err)
	}
}

// TestRemoveTUNAdapterForeignRefused — чужое имя при удалении — отказ
// (WintunDeleteDriver не используется; чужие TUN не затрагиваются).
func TestRemoveTUNAdapterForeignRefused(t *testing.T) {
	calls := &fakeWintunCalls{}
	w := fakeWintun(calls, nil)
	if err := w.RemoveTUNAdapter("Tailscale Tunnel"); err == nil {
		t.Error("чужое имя — отказ")
	}
	if len(calls.closed) != 0 {
		t.Errorf("чужой ресурс не закрывается: %v", calls.closed)
	}
}

// TestHelperBackendTUNDelegates — helperBackend делегирует TUNCreate/TUNRemove
// wintun-бэкенду: создание удерживает дескриптор, остановка закрывает его
// ровно один раз.
func TestHelperBackendTUNDelegates(t *testing.T) {
	calls := &fakeWintunCalls{}
	b := newHelperBackendWithTUN(fakeWintun(calls, nil))
	if err := b.TUNCreate("bypass-tun0"); err != nil {
		t.Fatal(err)
	}
	if len(calls.created) != 1 || len(calls.closed) != 0 {
		t.Errorf("TUNCreate: создано=%v закрыто=%v", calls.created, calls.closed)
	}
	if err := b.TUNRemove("bypass-tun0"); err != nil {
		t.Fatal(err)
	}
	if len(calls.closed) != 1 || calls.closed[0] != 0x1234 {
		t.Errorf("TUNRemove: закрытия = %v, хотим один раз 0x1234", calls.closed)
	}
}
