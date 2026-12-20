package linux

import "testing"

// TestSystemProxyForeignLinux — чужой прокси: Foreign, не трогаем.
func TestSystemProxyForeignLinux(t *testing.T) {
	b := &fakeBackend{proxy: ProxyState{Enabled: true, Mode: "manual", Host: "corp", Port: 8080, OwnerTag: "foreign"}}
	p := NewSystemProxy(b)
	res, err := p.Apply(SystemProxyState{Enabled: true, Server: "127.0.0.1:10818"})
	if err != nil {
		t.Fatal(err)
	}
	if !res.Foreign || res.OK {
		t.Errorf("чужой прокси: %+v", res)
	}
	if b.proxy.Host != "corp" {
		t.Errorf("чужой прокси изменён: %+v", b.proxy)
	}
}

// TestSystemProxyApplyLinux — Apply(true, host:port): mode manual,
// host/port записаны; Previous сохранён.
func TestSystemProxyApplyLinux(t *testing.T) {
	b := &fakeBackend{}
	p := NewSystemProxy(b)
	res, err := p.Apply(SystemProxyState{Enabled: true, Server: "127.0.0.1:10818", Bypass: "<local>;example.com"})
	if err != nil {
		t.Fatal(err)
	}
	if !res.OK {
		t.Fatalf("Apply: %+v", res)
	}
	if !b.proxy.Enabled || b.proxy.Mode != "manual" || b.proxy.Host != "127.0.0.1" || b.proxy.Port != 10818 {
		t.Errorf("ProxySet не получил поля: %+v", b.proxy)
	}
	if b.proxy.OwnerTag != MarkerTag {
		t.Errorf("метка владельца: %+v", b.proxy)
	}
	// Битый Server — понятная причина, состояние не тронуто.
	res, err = p.Apply(SystemProxyState{Enabled: true, Server: "битый"})
	if err != nil {
		t.Fatal(err)
	}
	if res.OK || res.Reason == "" {
		t.Errorf("битый сервер: %+v", res)
	}
}

// TestSystemProxyRestoreLinux — Restore возвращает прежнее состояние;
// выключение очищает host/port.
func TestSystemProxyRestoreLinux(t *testing.T) {
	b := &fakeBackend{proxy: ProxyState{Enabled: true, Mode: "manual", Host: "127.0.0.1", Port: 10818, OwnerTag: MarkerTag}}
	p := NewSystemProxy(b)
	res, err := p.Apply(SystemProxyState{Enabled: false})
	if err != nil {
		t.Fatal(err)
	}
	if !res.OK || b.proxy.Enabled || b.proxy.Host != "" || b.proxy.Port != 0 {
		t.Errorf("выключение: %+v, %+v", res, b.proxy)
	}
	if res.Previous.Server != "127.0.0.1:10818" {
		t.Errorf("Previous не сохранён: %+v", res.Previous)
	}
	res, err = p.Restore(res.Previous)
	if err != nil {
		t.Fatal(err)
	}
	if !res.OK || !b.proxy.Enabled || b.proxy.Host != "127.0.0.1" || b.proxy.Port != 10818 {
		t.Errorf("Restore: %+v, %+v", res, b.proxy)
	}
}
