package main

import (
	"testing"

	"github.com/Blazeeers/bypass-manager/internal/domain/routing"
)

// Фикстура — вывод windowsNetInfoScript (форма PowerShell 5.1 ConvertTo-Json):
// Wi-Fi (индекс 12) и Ethernet (7) подняты одновременно, default route есть у
// обоих (Ethernet с меньшей метрикой), добавлен собственный TUN bypass-tun-ab12
// с метрикой 1 и своими адресами/DNS — он не должен влиять на ключ.
const psNetInfoFixtureBoth = `{"routes":[
 {"ifIndex":12,"iface":"Wi-Fi","dest":"0.0.0.0/0","gw":"192.168.1.1","metric":55},
 {"ifIndex":7,"iface":"Ethernet","dest":"0.0.0.0/0","gw":"192.168.1.1","metric":25},
 {"ifIndex":7,"iface":"Ethernet","dest":"::/0","gw":"fe80::1","metric":30},
 {"ifIndex":77,"iface":"bypass-tun-ab12","dest":"0.0.0.0/0","gw":"198.18.0.1","metric":1}],
 "addrs":[
 {"ifIndex":12,"iface":"Wi-Fi","cidr":"192.168.1.50/24"},
 {"ifIndex":7,"iface":"Ethernet","cidr":"192.168.1.60/24"},
 {"ifIndex":7,"iface":"Ethernet","cidr":"fe80::1234/64"},
 {"ifIndex":77,"iface":"bypass-tun-ab12","cidr":"198.18.0.2/30"},
 {"ifIndex":1,"iface":"Loopback Pseudo-Interface 1","cidr":"127.0.0.1/8"}],
 "dns":[
 {"ifIndex":12,"iface":"Wi-Fi","server":"192.168.1.1"},
 {"ifIndex":7,"iface":"Ethernet","server":"192.168.1.1"},
 {"ifIndex":7,"iface":"Ethernet","server":"1.1.1.1"},
 {"ifIndex":77,"iface":"bypass-tun-ab12","server":"198.18.0.1"}],
 "adapters":[
 {"ifIndex":12,"iface":"Wi-Fi","mac":"AA-BB-CC-DD-EE-01"},
 {"ifIndex":7,"iface":"Ethernet","mac":"AA-BB-CC-DD-EE-02"},
 {"ifIndex":77,"iface":"bypass-tun-ab12","mac":""}]}`

// Та же машина после отключения Wi-Fi: активен только Ethernet.
const psNetInfoFixtureEthOnly = `{"routes":[
 {"ifIndex":7,"iface":"Ethernet","dest":"0.0.0.0/0","gw":"192.168.1.1","metric":25},
 {"ifIndex":7,"iface":"Ethernet","dest":"::/0","gw":"fe80::1","metric":30},
 {"ifIndex":77,"iface":"bypass-tun-ab12","dest":"0.0.0.0/0","gw":"198.18.0.1","metric":1}],
 "addrs":[
 {"ifIndex":7,"iface":"Ethernet","cidr":"192.168.1.60/24"},
 {"ifIndex":7,"iface":"Ethernet","cidr":"fe80::1234/64"},
 {"ifIndex":77,"iface":"bypass-tun-ab12","cidr":"198.18.0.2/30"}],
 "dns":[
 {"ifIndex":7,"iface":"Ethernet","server":"192.168.1.1"},
 {"ifIndex":7,"iface":"Ethernet","server":"1.1.1.1"},
 {"ifIndex":77,"iface":"bypass-tun-ab12","server":"198.18.0.1"}],
 "adapters":[
 {"ifIndex":7,"iface":"Ethernet","mac":"AA-BB-CC-DD-EE-02"}]}`

func TestParsePowerShellNetInfoSelectsBestRouteAndExcludesTUN(t *testing.T) {
	snap, err := parsePowerShellNetInfo([]byte(psNetInfoFixtureBoth))
	if err != nil {
		t.Fatal(err)
	}
	if snap.Interface != "Ethernet" || snap.InterfaceIndex != 7 || snap.Gateway != "192.168.1.1" {
		t.Fatalf("источник = %q/%d gw=%q, хотим Ethernet/7/192.168.1.1", snap.Interface, snap.InterfaceIndex, snap.Gateway)
	}
	if snap.MAC != "AA-BB-CC-DD-EE-02" {
		t.Errorf("MAC = %q", snap.MAC)
	}
	if len(snap.DefaultRoutes) != 3 { // TUN-маршрут отброшен
		t.Errorf("маршруты = %+v", snap.DefaultRoutes)
	}
	for _, r := range snap.DefaultRoutes {
		if routing.IsOwnTUNInterface(r.Interface) {
			t.Errorf("TUN-маршрут попал в снимок: %+v", r)
		}
	}
	// Адреса только интерфейсов-источников (Ethernet), без TUN/loopback/Wi-Fi;
	// link-local fe80:: не входит (не характеризует исходную сеть).
	if len(snap.Addresses) != 1 || snap.Addresses[0] != "192.168.1.60/24" {
		t.Errorf("адреса = %v", snap.Addresses)
	}
	if len(snap.DNS) != 2 || snap.DNS[0] != "1.1.1.1" || snap.DNS[1] != "192.168.1.1" {
		t.Errorf("DNS = %v", snap.DNS)
	}
	// Исчезновение Wi-Fi (тот же Ethernet-источник) не меняет ключ:
	// адреса/DNS Wi-Fi в снимок не входили.
	ethOnly, err := parsePowerShellNetInfo([]byte(psNetInfoFixtureEthOnly))
	if err != nil {
		t.Fatal(err)
	}
	if snap.Key() != ethOnly.Key() {
		t.Errorf("ключ изменился без смены исходного маршрута: %q != %q", snap.Key(), ethOnly.Key())
	}
}

// Wi-Fi→Ethernet: до переключения лучший маршрут — Wi-Fi (метрика 20),
// после — Ethernet (метрика 25 против 55): ключ обязан измениться.
func TestParsePowerShellNetInfoWiFiToEthernet(t *testing.T) {
	wifi := `{"routes":[
 {"ifIndex":12,"iface":"Wi-Fi","dest":"0.0.0.0/0","gw":"192.168.1.1","metric":20},
 {"ifIndex":7,"iface":"Ethernet","dest":"0.0.0.0/0","gw":"192.168.1.1","metric":25}],
 "addrs":[{"ifIndex":12,"iface":"Wi-Fi","cidr":"192.168.1.50/24"},{"ifIndex":7,"iface":"Ethernet","cidr":"192.168.1.60/24"}],
 "dns":[{"ifIndex":12,"iface":"Wi-Fi","server":"192.168.1.1"},{"ifIndex":7,"iface":"Ethernet","server":"192.168.1.1"}],
 "adapters":[]}`
	eth := `{"routes":[
 {"ifIndex":12,"iface":"Wi-Fi","dest":"0.0.0.0/0","gw":"192.168.1.1","metric":55},
 {"ifIndex":7,"iface":"Ethernet","dest":"0.0.0.0/0","gw":"192.168.1.1","metric":25}],
 "addrs":[{"ifIndex":12,"iface":"Wi-Fi","cidr":"192.168.1.50/24"},{"ifIndex":7,"iface":"Ethernet","cidr":"192.168.1.60/24"}],
 "dns":[{"ifIndex":12,"iface":"Wi-Fi","server":"192.168.1.1"},{"ifIndex":7,"iface":"Ethernet","server":"192.168.1.1"}],
 "adapters":[]}`
	a, err := parsePowerShellNetInfo([]byte(wifi))
	if err != nil {
		t.Fatal(err)
	}
	b, err := parsePowerShellNetInfo([]byte(eth))
	if err != nil {
		t.Fatal(err)
	}
	if a.Interface != "Wi-Fi" || b.Interface != "Ethernet" {
		t.Fatalf("источники: %q, %q", a.Interface, b.Interface)
	}
	if a.Key() == b.Key() {
		t.Fatal("Wi-Fi→Ethernet (оба активны, тот же шлюз) не изменил ключ")
	}
}

// PowerShell 5.1 отдаёт одиночные объекты вместо массивов; пустой вывод и
// мусор — ошибка (вызывающий уходит в резерв).
func TestParsePowerShellNetInfoSingleObjectAndBadInput(t *testing.T) {
	one := `{"routes":{"ifIndex":7,"iface":"Ethernet","dest":"0.0.0.0/0","gw":"10.0.0.1","metric":10},"addrs":{"ifIndex":7,"iface":"Ethernet","cidr":"10.0.0.5/24"},"dns":{"ifIndex":7,"iface":"Ethernet","server":"10.0.0.1"},"adapters":{"ifIndex":7,"iface":"Ethernet","mac":"AA-BB"}}`
	snap, err := parsePowerShellNetInfo([]byte(one))
	if err != nil {
		t.Fatal(err)
	}
	if snap.Gateway != "10.0.0.1" || snap.InterfaceIndex != 7 || len(snap.Addresses) != 1 || len(snap.DNS) != 1 || snap.MAC != "AA-BB" {
		t.Fatalf("одиночные объекты не разобраны: %+v", snap)
	}
	if _, err := parsePowerShellNetInfo([]byte("  ")); err == nil {
		t.Fatal("пустой вывод должен быть ошибкой")
	}
	if _, err := parsePowerShellNetInfo([]byte("not json")); err == nil {
		t.Fatal("мусор должен быть ошибкой")
	}
}

// Linux: «ip -o -4/-6 route show default» + «ip -o addr show» + resolv.conf.
const ipRouteBoth = `default via 192.168.1.1 dev wlan0 proto dhcp src 192.168.1.50 metric 600
default via 192.168.1.1 dev eth0 proto dhcp src 192.168.1.60 metric 100
default dev bypass-tun-1a2b scope link metric 10`

const ipRoute6 = `default via fe80::1 dev eth0 proto ra metric 100 pref medium`

const ipAddrOut = `1: lo    inet 127.0.0.1/8 scope host lo\       valid_lft forever preferred_lft forever
12: wlan0    inet 192.168.1.50/24 brd 192.168.1.255 scope global dynamic wlan0\       valid_lft 86000sec preferred_lft 86000sec
7: eth0    inet 192.168.1.60/24 brd 192.168.1.255 scope global dynamic eth0\       valid_lft 86000sec preferred_lft 86000sec
7: eth0    inet6 fe80::1234/64 scope link \       valid_lft forever preferred_lft forever
7: eth0    inet6 2001:db8::5/64 scope global \       valid_lft forever preferred_lft forever
77: bypass-tun-1a2b    inet 198.18.0.2/30 scope global bypass-tun-1a2b\       valid_lft forever preferred_lft forever
77: bypass-tun-1a2b    inet 198.18.0.3/32 scope global bypass-tun-1a2b\       valid_lft forever preferred_lft forever`

func TestParseLinuxSnapshot(t *testing.T) {
	idx := map[string]int{"wlan0": 12, "eth0": 7}
	routes := append(parseIPRouteDefaults(ipRouteBoth, "4", idx), parseIPRouteDefaults(ipRoute6, "6", idx)...)
	if len(routes) != 3 {
		t.Fatalf("маршруты = %+v (TUN должен быть отброшен)", routes)
	}
	addrs := parseIPAddr(ipAddrOut)
	for _, a := range addrs {
		if routing.IsOwnTUNInterface(a.Iface) || a.Iface == "lo" {
			t.Fatalf("TUN/loopback адрес попал в разбор: %+v", a)
		}
	}
	dns := parseResolvConf("# comment\nnameserver 192.168.1.1\nnameserver 1.1.1.1\nsearch lan\n")
	snap := buildNetworkSnapshot(routes, addrs, []ifaceDNS{{Server: dns[0]}, {Server: dns[1]}}, nil, "home", "")
	if snap.Interface != "eth0" || snap.InterfaceIndex != 7 || snap.Gateway != "192.168.1.1" {
		t.Fatalf("источник = %+v", snap)
	}
	// Адреса только eth0, link-local отброшен.
	if len(snap.Addresses) != 2 || snap.Addresses[0] != "192.168.1.60/24" || snap.Addresses[1] != "2001:db8::5/64" {
		t.Errorf("адреса = %v", snap.Addresses)
	}
	if len(snap.DNS) != 2 {
		t.Errorf("DNS = %v", snap.DNS)
	}
	// Смена метрики (Wi-Fi стал источником) меняет ключ.
	routes2 := parseIPRouteDefaults("default via 192.168.1.1 dev wlan0 proto dhcp metric 50\ndefault via 192.168.1.1 dev eth0 proto dhcp metric 100", "4", idx)
	addrs2 := parseIPAddr(ipAddrOut)
	dns2 := parseResolvConf("nameserver 192.168.1.1\nnameserver 1.1.1.1\n")
	snap2 := buildNetworkSnapshot(routes2, addrs2, []ifaceDNS{{Server: dns2[0]}, {Server: dns2[1]}}, nil, "home", "")
	if snap2.Interface != "wlan0" || snap2.Key() == snap.Key() {
		t.Fatalf("Wi-Fi→Ethernet на Linux: %+v key=%q (был %q)", snap2, snap2.Key(), snap.Key())
	}
	// Изменение только TUN-адресов/маршрута не меняет снимок.
	addrs3 := parseIPAddr(ipAddrOut + "\n77: bypass-tun-1a2b    inet 198.18.0.9/32 scope global bypass-tun-1a2b\n")
	routes3 := append(parseIPRouteDefaults(ipRouteBoth, "4", idx), parseIPRouteDefaults(ipRoute6, "6", idx)...)
	routes3 = append(routes3, routing.DefaultRoute{Family: "4", Gateway: "198.18.0.1", Interface: "bypass-tun-1a2b", IfIndex: 77, Metric: 1})
	snap3 := buildNetworkSnapshot(routes3, addrs3, []ifaceDNS{{Server: dns[0]}, {Server: dns[1]}}, nil, "home", "")
	if snap3.Key() != snap.Key() {
		t.Errorf("изменение TUN изменило ключ Linux: %q != %q", snap3.Key(), snap.Key())
	}
	// Исчезновение сети (нет маршрутов/адресов) → offline-ключ.
	var empty routing.NetworkSnapshot
	if empty.StableKey() != routing.OfflineNetworkKey {
		t.Errorf("offline key = %q", empty.StableKey())
	}
}

// samePhysicalConnection: резервный снимок (без IPv6/DNS/MAC-формата Go)
// того же подключения считается тем же; изменение шлюза/индекса/адреса v4
// или отсутствие v4-маршрута — другое подключение.
func TestSamePhysicalConnection(t *testing.T) {
	ps, err := parsePowerShellNetInfo([]byte(psNetInfoFixtureBoth))
	if err != nil {
		t.Fatal(err)
	}
	fb := buildNetworkSnapshot(
		[]routing.DefaultRoute{{Family: "4", Gateway: "192.168.1.1", Interface: "Ethernet", IfIndex: 7}},
		[]ifaceAddr{{Iface: "Ethernet", IfIndex: 7, CIDR: "192.168.1.60/24"}},
		nil,
		[]ifaceMAC{{Iface: "Ethernet", IfIndex: 7, MAC: "aa:bb:cc:dd:ee:02"}},
		"home", "")
	if !samePhysicalConnection(ps, fb) {
		t.Fatalf("то же подключение (резерв без IPv6/DNS, MAC в другом формате) признано другим:\nps=%+v\nfb=%+v", ps, fb)
	}
	if samePhysicalConnection(ps, buildNetworkSnapshot(
		[]routing.DefaultRoute{{Family: "4", Gateway: "192.168.1.254", Interface: "Ethernet", IfIndex: 7}},
		[]ifaceAddr{{Iface: "Ethernet", IfIndex: 7, CIDR: "192.168.1.60/24"}},
		nil, nil, "home", "")) {
		t.Fatal("смена шлюза v4 не отличена")
	}
	if samePhysicalConnection(ps, buildNetworkSnapshot(
		[]routing.DefaultRoute{{Family: "4", Gateway: "192.168.1.1", Interface: "Ethernet", IfIndex: 8}},
		[]ifaceAddr{{Iface: "Ethernet", IfIndex: 8, CIDR: "192.168.1.60/24"}},
		nil, nil, "home", "")) {
		t.Fatal("смена индекса интерфейса не отличена")
	}
	if samePhysicalConnection(ps, buildNetworkSnapshot(
		[]routing.DefaultRoute{{Family: "4", Gateway: "192.168.1.1", Interface: "Ethernet", IfIndex: 7}},
		[]ifaceAddr{{Iface: "Ethernet", IfIndex: 7, CIDR: "192.168.1.61/24"}},
		nil, nil, "home", "")) {
		t.Fatal("смена адреса v4 не отличена")
	}
	if samePhysicalConnection(ps, buildNetworkSnapshot(nil,
		[]ifaceAddr{{Iface: "Ethernet", IfIndex: 7, CIDR: "192.168.1.60/24"}},
		nil, nil, "home", "")) {
		t.Fatal("отсутствие v4-маршрута в резерве не отличено")
	}
	// Собственный TUN в маршрутах резерва игнорируется.
	withTun := buildNetworkSnapshot(
		[]routing.DefaultRoute{
			{Family: "4", Gateway: "198.18.0.1", Interface: "bypass-tun-abcd", IfIndex: 77, Metric: 1},
			{Family: "4", Gateway: "192.168.1.1", Interface: "Ethernet", IfIndex: 7},
		},
		[]ifaceAddr{{Iface: "Ethernet", IfIndex: 7, CIDR: "192.168.1.60/24"}},
		nil, nil, "home", "")
	if !samePhysicalConnection(ps, withTun) {
		t.Fatal("маршрут собственного TUN в резерве помешал сравнению")
	}
}

func TestParseRoutePrint4Fallback(t *testing.T) {
	out := `===========================================================================
Interface List
 12...aa bb cc dd ee 01 ......Intel(R) Wi-Fi
  7...aa bb cc dd ee 02 ......Realtek Ethernet
===========================================================================
IPv4 Route Table
===========================================================================
Active Routes:
Network Destination        Netmask          Gateway       Interface  Metric
          0.0.0.0          0.0.0.0     192.168.1.1    192.168.1.60     25
===========================================================================`
	gw, ip := parseRoutePrint4Gateway(out)
	if gw != "192.168.1.1" || ip != "192.168.1.60" {
		t.Fatalf("route print fallback: gw=%q ip=%q", gw, ip)
	}
	if g, i := parseRoutePrint4Gateway("no routes here"); g != "" || i != "" {
		t.Fatalf("пустой route print: %q %q", g, i)
	}
}
