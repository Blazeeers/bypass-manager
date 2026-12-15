package windows

import (
	"testing"

	"github.com/Blazeeers/bypass-manager/go/internal/platform"
)

// fakeBackend — фейк операций ОС (офлайн: без системных эффектов).
type fakeBackend struct {
	proxy     ProxyState
	autostart string
	tun       []string
}

func (f *fakeBackend) ProxyGet() (ProxyState, error)          { return f.proxy, nil }
func (f *fakeBackend) ProxySet(s ProxyState) error            { f.proxy = s; return nil }
func (f *fakeBackend) AutostartGet() (string, error)          { return f.autostart, nil }
func (f *fakeBackend) AutostartSet(cmd string) error          { f.autostart = cmd; return nil }
func (f *fakeBackend) TUNList() ([]string, error)             { return f.tun, nil }
func (f *fakeBackend) TUNRemove(name string) error            { return nil }

var (
	sessionInit = platform.Initiator{Owner: platform.OwnerSession, Name: "tray"}
	serviceInit = platform.Initiator{Owner: platform.OwnerService, Name: "helper"}
)

func TestProxyPortOwnership(t *testing.T) {
	// Чужой прокси — не трогаем (типизированный отказ).
	b := &fakeBackend{proxy: ProxyState{Enabled: true, Server: "http=corp:8080", OwnerTag: "other-app"}}
	a := NewAdapter(b)
	res, err := a.SystemProxy().Apply(platform.State{Enabled: false}, sessionInit)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Foreign {
		t.Errorf("чужой прокси: %+v", res)
	}
	if !b.proxy.Enabled {
		t.Error("чужой прокси тронут")
	}
	// Наш прокси — трогаем, метка сохраняется.
	b.proxy = ProxyState{Enabled: true, Server: "http=127.0.0.1:10818", OwnerTag: MarkerTag}
	res, err = a.SystemProxy().Apply(platform.State{Enabled: false}, sessionInit)
	if err != nil || !res.OK {
		t.Fatalf("наш прокси: %+v, %v", res, err)
	}
	if b.proxy.Enabled || b.proxy.OwnerTag != "" {
		t.Errorf("прокси выключен не полностью: %+v", b.proxy)
	}
	if res.Previous.OwnerTag != MarkerTag {
		t.Errorf("Previous не сохранён: %+v", res.Previous)
	}
}

func TestAutostartPort(t *testing.T) {
	b := &fakeBackend{autostart: "bypass-manager serve"}
	a := NewAdapter(b)
	st, err := a.Autostart().Read()
	if err != nil || !st.Enabled {
		t.Fatalf("Read = %+v, %v", st, err)
	}
	res, err := a.Autostart().Apply(platform.State{Enabled: false}, sessionInit)
	if err != nil || !res.OK || b.autostart != "" {
		t.Errorf("Apply = %+v, %v, autostart=%q", res, err, b.autostart)
	}
	// Восстановление.
	if _, err := a.Autostart().Restore(platform.State{Enabled: true}, sessionInit); err != nil {
		t.Fatal(err)
	}
	if b.autostart == "" {
		t.Error("восстановление не вернуло автозапуск")
	}
}

func TestTUNPortPrivileges(t *testing.T) {
	b := &fakeBackend{tun: []string{"Wintun"}}
	a := NewAdapter(b)
	// Сессия на привилегированном порту — типизированный отказ.
	res, err := a.TUN().Apply(platform.State{Enabled: false}, sessionInit)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Denied {
		t.Errorf("сессия на TUN: %+v", res)
	}
	// Помощник — можно.
	res, err = a.TUN().Apply(platform.State{Enabled: false}, serviceInit)
	if err != nil || !res.OK {
		t.Errorf("помощник на TUN: %+v, %v", res, err)
	}
	if !res.Previous.Enabled {
		t.Errorf("Previous не сохранён: %+v", res.Previous)
	}
}

func TestContractSuiteOnAdapter(t *testing.T) {
	// Контрактный набор H01 на адаптере с фейковым бэкендом (офлайн):
	// непривилегированный порт прокси.
	b := &fakeBackend{proxy: ProxyState{Enabled: true, OwnerTag: MarkerTag}}
	a := NewAdapter(b)
	platform.RunContractSuite(t, func() platform.Port { return a.SystemProxy() },
		platform.ResourceSystemProxy, platform.PrivilegeNone)
}