package windows

import "testing"

// TestSystemProxyForeign — чужой прокси: Foreign, состояние не тронуто.
func TestSystemProxyForeign(t *testing.T) {
	b := &fakeBackend{proxy: ProxyState{Enabled: true, Server: "http=corp:8080", Bypass: "<local>", OwnerTag: "foreign"}}
	p := NewSystemProxy(b)
	res, err := p.Apply(SystemProxyState{Enabled: true, Server: "http=127.0.0.1:10818", Bypass: "<local>"})
	if err != nil {
		t.Fatal(err)
	}
	if !res.Foreign || res.OK {
		t.Errorf("чужой прокси: %+v", res)
	}
	if b.proxy.Server != "http=corp:8080" {
		t.Errorf("чужой прокси изменён: %+v", b.proxy)
	}
}

// TestSystemProxyApply — Apply(true, Server, Bypass): ProxySet получил
// поля, RefreshWinINet вызван, Previous сохранён.
func TestSystemProxyApply(t *testing.T) {
	b := &fakeBackend{}
	p := NewSystemProxy(b)
	res, err := p.Apply(SystemProxyState{Enabled: true, Server: "http=127.0.0.1:10818", Bypass: "<local>;example.com"})
	if err != nil {
		t.Fatal(err)
	}
	if !res.OK {
		t.Fatalf("Apply: %+v", res)
	}
	if b.proxy.Server != "http=127.0.0.1:10818" || b.proxy.Bypass != "<local>;example.com" {
		t.Errorf("ProxySet не получил поля: %+v", b.proxy)
	}
	if b.proxy.OwnerTag != MarkerTag || !b.proxy.Enabled {
		t.Errorf("состояние после Apply: %+v", b.proxy)
	}
	if b.refreshCalls != 1 {
		t.Errorf("refreshCalls = %d, хотим 1", b.refreshCalls)
	}
	if res.Previous.Enabled {
		t.Errorf("Previous при пустом старте: %+v", res.Previous)
	}
}

// TestSystemProxyRestore — Restore(previous) возвращает прежние
// Enabled/Server/Bypass; выключение очищает прокси.
func TestSystemProxyRestore(t *testing.T) {
	b := &fakeBackend{proxy: ProxyState{Enabled: true, Server: "http=127.0.0.1:10818", Bypass: "<local>", OwnerTag: MarkerTag}}
	p := NewSystemProxy(b)
	// Выключение: прокси очищен, Previous сохранён целиком.
	res, err := p.Apply(SystemProxyState{Enabled: false})
	if err != nil {
		t.Fatal(err)
	}
	if !res.OK || b.proxy.Enabled || b.proxy.Server != "" || b.proxy.Bypass != "" {
		t.Errorf("выключение: %+v, %+v", res, b.proxy)
	}
	if res.Previous.Server != "http=127.0.0.1:10818" || res.Previous.Bypass != "<local>" {
		t.Errorf("Previous не сохранён целиком: %+v", res.Previous)
	}
	// Восстановление прежнего состояния.
	res, err = p.Restore(res.Previous)
	if err != nil {
		t.Fatal(err)
	}
	if !res.OK || !b.proxy.Enabled || b.proxy.Server != "http=127.0.0.1:10818" || b.proxy.Bypass != "<local>" {
		t.Errorf("Restore: %+v, %+v", res, b.proxy)
	}
}

// TestSystemProxyBypassKeptOnReapply — повторное включение без Bypass
// не затирает существующий ProxyOverride (пустой — не трогаем).
func TestSystemProxyBypassKeptOnReapply(t *testing.T) {
	b := &fakeBackend{proxy: ProxyState{Enabled: true, Server: "http=127.0.0.1:10818", Bypass: "<local>", OwnerTag: MarkerTag}}
	p := NewSystemProxy(b)
	if _, err := p.Apply(SystemProxyState{Enabled: true, Server: "http=127.0.0.1:10818"}); err != nil {
		t.Fatal(err)
	}
	if b.proxy.Bypass != "<local>" {
		t.Errorf("Bypass затёрт: %+v", b.proxy)
	}
}
