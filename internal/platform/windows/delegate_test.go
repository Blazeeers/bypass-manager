//go:build windows

package windows

import (
	"errors"
	"testing"

	"github.com/Blazeeers/bypass-manager/internal/helper"
)

// helperFake — фейк-бэкенд хэлпера (helper.Backend) для офлайн-теста
// делегирования: хэлпер-канал подключается к ChannelServer демона.
type helperFake struct {
	tunCreated []string
}

func (f *helperFake) TUNCreate(name string) error {
	f.tunCreated = append(f.tunCreated, name)
	return nil
}
func (f *helperFake) TUNRemove(name string) error           { return nil }
func (f *helperFake) ServiceControl(name, cmd string) error { return nil }

// TestDelegateElevatedOp — делегирование elevated-операции: демон слушает
// канал, "запуск" хэлпера (шв) подключает фейк-хэлпер, операция выполняется.
func TestDelegateElevatedOp(t *testing.T) {
	b := &helperFake{}
	launch := func(addr, token string) error {
		go helper.ChannelClient(addr, token, b)
		return nil
	}
	res, err := DelegateElevatedOp("helper.exe", helper.Request{Type: helper.OpTUNCreate, Name: "bypass-tun"}, launch)
	if err != nil {
		t.Fatal(err)
	}
	if !res.OK || res.Type != helper.OpTUNCreate {
		t.Errorf("результат = %+v", res)
	}
	if len(b.tunCreated) != 1 || b.tunCreated[0] != "bypass-tun" {
		t.Errorf("бэкенд хэлпера = %v", b.tunCreated)
	}
}

// TestDelegateElevatedOpLaunchFail — отказ UAC-запуска — ошибка (без ложного
// успеха; хэлпер не запущен, операция не выполнена).
func TestDelegateElevatedOpLaunchFail(t *testing.T) {
	launch := func(addr, token string) error { return errors.New("UAC отказ") }
	if _, err := DelegateElevatedOp("helper.exe", helper.Request{Type: helper.OpTUNCreate}, launch); err == nil {
		t.Error("отказ запуска должен возвращать ошибку")
	}
}

// TestDelegateElevatedOpEmptyPath — пустой путь хэлпера — ошибка до запуска.
func TestDelegateElevatedOpEmptyPath(t *testing.T) {
	launch := func(addr, token string) error { return nil }
	if _, err := DelegateElevatedOp("", helper.Request{Type: helper.OpTUNCreate}, launch); err == nil {
		t.Error("пустой путь — ошибка")
	}
}
