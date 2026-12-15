package linux

import (
	"testing"

	"github.com/Blazeeers/bypass-manager/go/internal/platform"
)

// fakeBackend — фейк операций ОС (офлайн: без системных эффектов).
type fakeBackend struct {
	proxy     ProxyState
	autostart string
	tun       []string
	service   string
}

func (f *fakeBackend) ProxyGet() (ProxyState, error)            { return f.proxy, nil }
func (f *fakeBackend) ProxySet(s ProxyState) error              { f.proxy = s; return nil }
func (f *fakeBackend) AutostartGet() (string, error)            { return f.autostart, nil }
func (f *fakeBackend) AutostartSet(cmd string) error            { f.autostart = cmd; return nil }
func (f *fakeBackend) TUNList() ([]string, error)               { return f.tun, nil }
func (f *fakeBackend) TUNRemove(name string) error              { return nil }
func (f *fakeBackend) ServiceState(name string) (string, error) { return f.service, nil }
func (f *fakeBackend) ServiceControl(name, cmd string) error {
	if cmd == "start" {
		f.service = "active"
	} else {
		f.service = "inactive"
	}
	return nil
}

var (
	sessionInit = platform.Initiator{Owner: platform.OwnerSession, Name: "panel"}
	serviceInit = platform.Initiator{Owner: platform.OwnerService, Name: "helper"}
)

func TestProxyPortOwnership(t *testing.T) {
	b := &fakeBackend{proxy: ProxyState{Enabled: true, OwnerTag: "other-app"}}
	a := NewAdapter(b)
	res, err := a.SystemProxy().Apply(platform.State{Enabled: false}, sessionInit)
	if err != nil || !res.Foreign {
		t.Errorf("чужой прокси: %+v, %v", res, err)
	}
	if !b.proxy.Enabled {
		t.Error("чужой прокси тронут")
	}
	b.proxy = ProxyState{Enabled: true, OwnerTag: MarkerTag}
	res, err = a.SystemProxy().Apply(platform.State{Enabled: false}, sessionInit)
	if err != nil || !res.OK {
		t.Fatalf("наш прокси: %+v, %v", res, err)
	}
	if res.Previous.OwnerTag != MarkerTag {
		t.Errorf("Previous не сохранён: %+v", res.Previous)
	}
}

func TestServicePortElevated(t *testing.T) {
	b := &fakeBackend{service: "inactive"}
	a := NewAdapter(b)
	// Сессия на привилегированном порту — типизированный отказ.
	res, err := a.Service().Apply(platform.State{Enabled: true}, sessionInit)
	if err != nil || !res.Denied {
		t.Errorf("сессия на службе: %+v, %v", res, err)
	}
	res, err = a.Service().Apply(platform.State{Enabled: true}, serviceInit)
	if err != nil || !res.OK {
		t.Fatalf("служба: %+v, %v", res, err)
	}
	st, _ := a.Service().Verify()
	if !st.Enabled {
		t.Error("служба не активна после start")
	}
}

func TestContractSuiteOnAdapter(t *testing.T) {
	b := &fakeBackend{proxy: ProxyState{Enabled: true, OwnerTag: MarkerTag}}
	a := NewAdapter(b)
	platform.RunContractSuite(t, func() platform.Port { return a.SystemProxy() },
		platform.ResourceSystemProxy, platform.PrivilegeNone)
}
