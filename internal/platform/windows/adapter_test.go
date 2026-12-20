package windows

import (
	"errors"
	"testing"

	"github.com/Blazeeers/bypass-manager/internal/platform"
)

// fakeBackend — фейк операций ОС (офлайн: без системных эффектов).
type fakeBackend struct {
	proxy         ProxyState
	autostart     string
	tun           []string
	serviceState  string
	serviceCmd    string
	refreshCalls  int
	refreshErr    error
}

func (f *fakeBackend) ProxyGet() (ProxyState, error) { return f.proxy, nil }
func (f *fakeBackend) ProxySet(s ProxyState) error   { f.proxy = s; return nil }
func (f *fakeBackend) RefreshWinINet() error {
	f.refreshCalls++
	return f.refreshErr
}
func (f *fakeBackend) AutostartGet() (string, error) { return f.autostart, nil }
func (f *fakeBackend) AutostartSet(cmd string) error { f.autostart = cmd; return nil }
func (f *fakeBackend) TUNList() ([]string, error)    { return f.tun, nil }
func (f *fakeBackend) TUNRemove(name string) error {
	for i, n := range f.tun {
		if n == name {
			f.tun = append(f.tun[:i], f.tun[i+1:]...)
			break
		}
	}
	return nil
}
func (f *fakeBackend) ServiceState(name string) (string, error) {
	return f.serviceState, nil
}
func (f *fakeBackend) ServiceControl(name, cmd string) error {
	f.serviceCmd = cmd
	if cmd == "start" {
		f.serviceState = "active"
	} else {
		f.serviceState = "inactive"
	}
	return nil
}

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
	b := &fakeBackend{tun: []string{"bypass-tun"}}
	a := NewAdapter(b)
	// Сессия на привилегированном порту — типизированный отказ.
	res, err := a.TUN().Apply(platform.State{Enabled: false}, sessionInit)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Denied {
		t.Errorf("сессия на TUN: %+v", res)
	}
	// Помощник — можно: previous (наш адаптер есть), удалён только наш.
	res, err = a.TUN().Apply(platform.State{Enabled: false}, serviceInit)
	if err != nil || !res.OK {
		t.Errorf("помощник на TUN: %+v, %v", res, err)
	}
	if !res.Previous.Enabled {
		t.Errorf("Previous не сохранён: %+v", res.Previous)
	}
	if len(b.tun) != 0 {
		t.Errorf("наш TUN не удалён: %v", b.tun)
	}
}

// TestTUNOwnershipNoFalsePositive — ownership-соотнесение: чужой рабочий
// TUN-адаптер ("Tailscale Tunnel", без маркера "bypass-tun") не считается
// нашим: Read без ложного срабатывания, Apply чужой адаптер не удаляет.
func TestTUNOwnershipNoFalsePositive(t *testing.T) {
	b := &fakeBackend{tun: []string{"Tailscale Tunnel"}}
	a := NewAdapter(b)
	st, err := a.TUN().Read()
	if err != nil {
		t.Fatal(err)
	}
	if st.Enabled {
		t.Error("Tailscale Tunnel — ложное срабатывание (не наш TUN)")
	}
	// Помощник Apply(false): чужой адаптер не удалён.
	if _, err := a.TUN().Apply(platform.State{Enabled: false}, serviceInit); err != nil {
		t.Fatal(err)
	}
	if len(b.tun) != 1 || b.tun[0] != "Tailscale Tunnel" {
		t.Errorf("чужой TUN затронут: %v", b.tun)
	}
	// Наш + чужой: previous=true, удалён только наш, чужой остался.
	b.tun = []string{"bypass-tun", "Tailscale Tunnel"}
	res, err := a.TUN().Apply(platform.State{Enabled: false}, serviceInit)
	if err != nil || !res.OK || !res.Previous.Enabled {
		t.Fatalf("наш+чужой: %+v, %v", res, err)
	}
	if len(b.tun) != 1 || b.tun[0] != "Tailscale Tunnel" {
		t.Errorf("после удаления нашего состав: %v, хотим [Tailscale Tunnel]", b.tun)
	}
}

func TestServicePortPrivileges(t *testing.T) {
	b := &fakeBackend{serviceState: "inactive"}
	a := NewAdapter(b)
	// Сессия на привилегированном порту службы — типизированный отказ.
	res, err := a.Service().Apply(platform.State{Enabled: true}, sessionInit)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Denied {
		t.Errorf("сессия на службе: %+v", res)
	}
	if b.serviceState != "inactive" {
		t.Error("служба тронута сессией (должен быть отказ)")
	}
	// Помощник (служба-инициатор) — можно: start, проверка состояния, возврат.
	res, err = a.Service().Apply(platform.State{Enabled: true}, serviceInit)
	if err != nil || !res.OK {
		t.Fatalf("помощник на службе: %+v, %v", res, err)
	}
	if b.serviceState != "active" || b.serviceCmd != "start" {
		t.Errorf("служба не запущена: state=%s cmd=%s", b.serviceState, b.serviceCmd)
	}
	if _, err := a.Service().Restore(platform.State{Enabled: false}, serviceInit); err != nil {
		t.Fatal(err)
	}
	if b.serviceState != "inactive" {
		t.Errorf("возврат не остановил службу: %s", b.serviceState)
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
	// состояние бэкенда прежнее, Previous не потерян.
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
