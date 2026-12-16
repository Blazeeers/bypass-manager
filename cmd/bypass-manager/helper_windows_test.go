//go:build windows

package main

import (
	"io"
	"strings"
	"testing"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/helper"
	"github.com/Blazeeers/bypass-manager/internal/platform/windows"
)

// fakeHelperBackend — фиктивный Backend хэлпера (R07.2): безопасная
// операция без UAC, драйверов и служб.
type fakeHelperBackend struct{ tunCreated []string }

func (f *fakeHelperBackend) TUNCreate(name string) error {
	f.tunCreated = append(f.tunCreated, name)
	return nil
}
func (f *fakeHelperBackend) TUNRemove(name string) error           { return nil }
func (f *fakeHelperBackend) ServiceControl(name, cmd string) error { return nil }

// TestHelperRoleRoundTrip — R07.2: реальный формирователь аргументов
// (windows.HelperParams) и общий диспетчер ролей в одном тесте. Параметры
// маршрутизируются в роль helper; безопасная операция фиктивного Backend
// выполняется через тестовую оболочку (канал демона, без UAC).
func TestHelperRoleRoundTrip(t *testing.T) {
	srv, err := helper.NewChannelServer()
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	fake := &fakeHelperBackend{}
	orig := newHelperBackend
	newHelperBackend = func() helper.Backend { return fake }
	defer func() { newHelperBackend = orig }()
	params, err := windows.HelperParams(srv.Addr(), srv.Token())
	if err != nil {
		t.Fatal(err)
	}
	args := strings.Fields(params) // тестовые значения без пробелов
	done := make(chan int, 1)
	go func() { done <- run(args, io.Discard, io.Discard) }()
	if err := srv.Accept(); err != nil {
		t.Fatal(err)
	}
	res, err := srv.Request(helper.Request{Type: helper.OpTUNCreate, Name: "bypass-tun"})
	if err != nil {
		t.Fatal(err)
	}
	if !res.OK || res.Type != helper.OpTUNCreate {
		t.Errorf("результат = %+v", res)
	}
	if len(fake.tunCreated) != 1 || fake.tunCreated[0] != "bypass-tun" {
		t.Errorf("фиктивный backend = %v", fake.tunCreated)
	}
	srv.Close()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("хэлпер не завершился после закрытия канала")
	}
}
