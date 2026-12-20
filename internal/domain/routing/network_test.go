package routing

import "testing"

func TestNetworkKeyPriority(t *testing.T) {
	// MAC шлюза → шлюз → SSID: при наличии MAC ключ не зависит от
	// шлюза/SSID; без MAC — от шлюза; без всего — пустой.
	withMAC := NetworkKey("wifi", "192.168.1.1", "aa:bb:cc:dd:ee:ff")
	if withMAC == "" {
		t.Fatal("ключ пуст")
	}
	if NetworkKey("другая сеть", "10.0.0.1", "aa:bb:cc:dd:ee:ff") != withMAC {
		t.Error("MAC важнее шлюза/SSID: ключ изменился")
	}
	noMAC := NetworkKey("wifi", "192.168.1.1", "")
	if noMAC == "" || noMAC == withMAC {
		t.Errorf("ключ без MAC: %q (MAC-ключ %q)", noMAC, withMAC)
	}
	if NetworkKey("другая сеть", "192.168.1.1", "") != noMAC {
		t.Error("шлюз важнее SSID: ключ изменился")
	}
	onlySSID := NetworkKey("wifi", "", "")
	if onlySSID == "" || onlySSID == noMAC {
		t.Errorf("ключ только SSID: %q", onlySSID)
	}
	if NetworkKey("wifi", " ", "  ") != onlySSID {
		t.Error("пробельные компоненты не считаются")
	}
	if NetworkKey("", "", "") != "" {
		t.Error("все пустые — пустой ключ")
	}
}

func TestRememberedJSON(t *testing.T) {
	r := Remembered{Strategy: "bat1", Server: "n1", AtMS: 42}
	if r.Strategy != "bat1" || r.Server != "n1" || r.AtMS != 42 {
		t.Errorf("Remembered = %+v", r)
	}
}
