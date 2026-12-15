package linux

import (
	"errors"
	"testing"

	"github.com/Blazeeers/bypass-manager/internal/platform"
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

// failingBackend — бэкенд с отказом операций ОС (F3-02: до действия,
// во время действия; состояние не изменяется).
type failingBackend struct {
	fakeBackend
	failGet bool
	failSet bool
}

func (f *failingBackend) ProxyGet() (ProxyState, error) {
	if f.failGet {
		return ProxyState{}, errors.New("чтение прокси недоступно")
	}
	return f.fakeBackend.ProxyGet()
}

func (f *failingBackend) ProxySet(s ProxyState) error {
	if f.failSet {
		return errors.New("запись прокси отклонена")
	}
	return f.fakeBackend.ProxySet(s)
}

func TestProxyPortFailures(t *testing.T) {
	// До действия: чтение недоступно — Read возвращает ошибку.
	b := &failingBackend{fakeBackend: fakeBackend{proxy: ProxyState{Enabled: true, OwnerTag: MarkerTag}}, failGet: true}
	a := NewAdapter(b)
	if _, err := a.SystemProxy().Read(); err == nil {
		t.Error("отказ чтения не возвращён")
	}
	// Во время действия: запись отклонена — Apply возвращает ошибку,
	// состояние бэкенда прежнее.
	b.failGet = false
	b.failSet = true
	res, err := a.SystemProxy().Apply(platform.State{Enabled: false}, sessionInit)
	if err == nil {
		t.Error("отказ применения не возвращён")
	}
	if res.OK || res.Denied || res.Foreign {
		t.Errorf("результат при отказе: %+v", res)
	}
	if !b.proxy.Enabled || b.proxy.OwnerTag != MarkerTag {
		t.Errorf("состояние изменено при отказе: %+v", b.proxy)
	}
	// Снятие отказа: применение работает, Previous сохранён.
	b.failSet = false
	res, err = a.SystemProxy().Apply(platform.State{Enabled: false}, sessionInit)
	if err != nil || !res.OK {
		t.Fatalf("применение после отказа: %+v, %v", res, err)
	}
	if !res.Previous.Enabled {
		t.Errorf("Previous не сохранён: %+v", res.Previous)
	}
}

// lyingBackend — запись принимается, но не применяется (F3-02: отказ
// после действия — Verify показывает расхождение).
type lyingBackend struct{ fakeBackend }

func (f *lyingBackend) ProxySet(s ProxyState) error { return nil } // пишется в никуда

func TestProxyPortVerifyAfterAction(t *testing.T) {
	b := &lyingBackend{fakeBackend{proxy: ProxyState{Enabled: true, OwnerTag: MarkerTag}}}
	a := NewAdapter(b)
	if _, err := a.SystemProxy().Apply(platform.State{Enabled: false}, sessionInit); err != nil {
		t.Fatal(err)
	}
	// После действия: фактическое состояние расходится с желаемым —
	// Verify это показывает (включено, хотя Apply просил выключить).
	v, err := a.SystemProxy().Verify()
	if err != nil {
		t.Fatal(err)
	}
	if !v.Enabled {
		t.Error("расхождение после действия не обнаружено Verify")
	}
}
