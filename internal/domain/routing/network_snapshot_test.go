package routing

import "testing"

func baseSnap() NetworkSnapshot {
	return NetworkSnapshot{
		SSID:           "home-wifi",
		Interface:      "wlan0",
		InterfaceIndex: 12,
		DefaultRoutes: []DefaultRoute{
			{Family: "4", Gateway: "192.168.1.1", Interface: "wlan0", IfIndex: 12, Metric: 35},
			{Family: "6", Gateway: "fe80::1", Interface: "wlan0", IfIndex: 12, Metric: 40},
		},
		Addresses: []string{"192.168.1.50/24", "fe80::1234/64"},
		DNS:       []string{"192.168.1.1", "1.1.1.1"},
	}
}

// Wi-Fi→Ethernet при активных обоих: меняется выбранный маршрут по
// умолчанию (метрика/индекс/имя), ключ меняется даже если шлюз совпадает.
func TestNetworkSnapshotWiFiToEthernet(t *testing.T) {
	wifi := baseSnap()
	both := baseSnap()
	both.DefaultRoutes = []DefaultRoute{
		{Family: "4", Gateway: "192.168.1.1", Interface: "wlan0", IfIndex: 12, Metric: 55},
		{Family: "4", Gateway: "192.168.1.1", Interface: "eth0", IfIndex: 7, Metric: 25},
		{Family: "6", Gateway: "fe80::1", Interface: "eth0", IfIndex: 7, Metric: 30},
	}
	both.Interface, both.InterfaceIndex = "eth0", 7
	both.Addresses = []string{"192.168.1.60/24", "fe80::5678/64"}
	if wifi.Key() == both.Key() {
		t.Fatalf("ключ не изменился при Wi-Fi→Ethernet: %q", wifi.Key())
	}
	// Порядок маршрутов в снимке не влияет: выбирается лучшая метрика.
	reordered := both
	reordered.DefaultRoutes = []DefaultRoute{both.DefaultRoutes[2], both.DefaultRoutes[1], both.DefaultRoutes[0]}
	if reordered.Key() != both.Key() {
		t.Fatalf("ключ зависит от порядка маршрутов: %q != %q", reordered.Key(), both.Key())
	}
	// Только тот же шлюз при другом интерфейсе — всё равно смена.
	onlyIdx := baseSnap()
	onlyIdx.DefaultRoutes = []DefaultRoute{{Family: "4", Gateway: "192.168.1.1", Interface: "wlan0", IfIndex: 99, Metric: 35}}
	onlyIdx.Addresses, onlyIdx.DNS, onlyIdx.Interface, onlyIdx.InterfaceIndex = nil, nil, "wlan0", 99
	base := baseSnap()
	base.DefaultRoutes = base.DefaultRoutes[:1]
	base.Addresses, base.DNS = nil, nil
	if onlyIdx.Key() == base.Key() {
		t.Fatal("смена индекса интерфейса не изменила ключ")
	}
}

// Новый адрес при том же имени интерфейса — смена сети.
func TestNetworkSnapshotAddressChangeSameName(t *testing.T) {
	a := baseSnap()
	b := baseSnap()
	b.Addresses = []string{"192.168.1.77/24", "fe80::1234/64"}
	if a.Key() == b.Key() {
		t.Fatal("новый IPv4 при том же имени интерфейса не изменил ключ")
	}
	c := baseSnap()
	c.Addresses = []string{"192.168.1.50/24", "2001:db8::5/64"}
	if a.Key() == c.Key() {
		t.Fatal("новый IPv6 не изменил ключ")
	}
}

// Смена DNS — смена ключа.
func TestNetworkSnapshotDNSChange(t *testing.T) {
	a := baseSnap()
	b := baseSnap()
	b.DNS = []string{"192.168.1.1", "8.8.8.8"}
	if a.Key() == b.Key() {
		t.Fatal("смена DNS не изменила ключ")
	}
	if baseSnap().Key() != baseSnap().Key() {
		t.Fatal("ключ нестабилен")
	}
}

// Изменения собственного TUN (bypass-tun-*) игнорируются: маршрут через
// TUN, его шлюз/индекс/адреса не меняют ключ исходной сети.
func TestNetworkSnapshotIgnoresOwnTUN(t *testing.T) {
	before := baseSnap()
	after := baseSnap()
	after.DefaultRoutes = append(after.DefaultRoutes, DefaultRoute{Family: "4", Gateway: "198.18.0.1", Interface: "bypass-tun-abcd", IfIndex: 77, Metric: 1})
	if before.Key() != after.Key() {
		t.Fatalf("TUN изменил ключ: %q != %q", before.Key(), after.Key())
	}
	// Если детектор по ошибке отдал только TUN-маршрут, он не становится
	// источником: ключ строится по идентификаторам/адресам.
	tunOnly := NetworkSnapshot{DefaultRoutes: []DefaultRoute{{Family: "4", Gateway: "198.18.0.1", Interface: "bypass-tun-1", IfIndex: 77, Metric: 1}}, Addresses: []string{"198.18.0.2/30"}}
	if IsOwnTUNInterface("bypass-tun-1") != true || IsOwnTUNInterface("eth0") {
		t.Fatal("IsOwnTUNInterface")
	}
	if tunOnly.Key() == "" {
		t.Fatal("снимок с адресом без идентификаторов не должен быть пустым")
	}
}

// Исчезновение сети: пустой снимок → OfflineNetworkKey (не пустой ключ).
func TestNetworkSnapshotOffline(t *testing.T) {
	var empty NetworkSnapshot
	if empty.Key() != "" {
		t.Fatalf("пустой Key = %q", empty.Key())
	}
	if empty.StableKey() != OfflineNetworkKey {
		t.Fatalf("StableKey = %q, хотим %q", empty.StableKey(), OfflineNetworkKey)
	}
	if baseSnap().StableKey() == OfflineNetworkKey {
		t.Fatal("рабочая сеть совпала с offline-ключом")
	}
	// Порядок адресов/DNS не влияет на ключ.
	shuffled := baseSnap()
	shuffled.Addresses = []string{"fe80::1234/64", "192.168.1.50/24"}
	shuffled.DNS = []string{"1.1.1.1", "192.168.1.1"}
	if shuffled.Key() != baseSnap().Key() {
		t.Fatal("порядок адресов/DNS влияет на ключ")
	}
}

func TestCommonUplink(t *testing.T) {
	n := NetworkSnapshot{DefaultRoutes: []DefaultRoute{
		{Interface: "wan1", Family: "4", Metric: 20},
		{Interface: "wan2", Family: "4", Metric: 5},
		{Interface: "wan2", Family: "6", Metric: 5},
		{Interface: "bypass-tun-1234", Family: "4"},
	}}
	if name, ok := n.CommonUplink(); !ok || name != "wan2" {
		t.Fatal(name, ok)
	}
	n.DefaultRoutes[2].Interface = "wan1"
	if _, ok := n.CommonUplink(); ok {
		t.Fatal("mixed egress accepted")
	}
	if _, ok := (NetworkSnapshot{}).CommonUplink(); ok {
		t.Fatal("no default accepted")
	}
}
