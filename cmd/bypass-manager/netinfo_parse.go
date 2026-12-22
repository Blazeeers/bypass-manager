package main

import (
	"encoding/json"
	"fmt"
	"net"
	"sort"
	"strconv"
	"strings"

	"github.com/Blazeeers/bypass-manager/internal/domain/routing"
)

// Разбор снимков сети (P1 §5) без привязки к ОС: реальные выводы утилит
// (PowerShell JSON, ip route/addr, resolv.conf, route print) проверяются
// тестами на фикстурах в netinfo_parse_test.go. Собственный TUN
// (bypass-tun-*) исключается из маршрутов, адресов и DNS.

type psNetInfo struct {
	Routes   []psRoute   `json:"routes"`
	Addrs    []psAddr    `json:"addrs"`
	DNS      []psDNS     `json:"dns"`
	Adapters []psAdapter `json:"adapters"`
}

type psRoute struct {
	IfIndex int    `json:"ifIndex"`
	Iface   string `json:"iface"`
	Dest    string `json:"dest"`
	Gw      string `json:"gw"`
	Metric  int    `json:"metric"`
}

type psAddr struct {
	IfIndex int    `json:"ifIndex"`
	Iface   string `json:"iface"`
	CIDR    string `json:"cidr"`
}

type psDNS struct {
	IfIndex int    `json:"ifIndex"`
	Iface   string `json:"iface"`
	Server  string `json:"server"`
}

type psAdapter struct {
	IfIndex int    `json:"ifIndex"`
	Iface   string `json:"iface"`
	MAC     string `json:"mac"`
}

type ifaceAddr struct {
	Iface   string
	IfIndex int
	CIDR    string
}

type ifaceDNS struct {
	Iface   string
	IfIndex int
	Server  string
}

type ifaceMAC struct {
	Iface   string
	IfIndex int
	MAC     string
}

// windowsNetInfoScript — один снимок исходной сети через NetTCPIP/DnsClient
// (Windows 10/11, без прав администратора): маршруты по умолчанию с
// эффективной метрикой, адреса, DNS по интерфейсам, MAC. Вывод — JSON;
// локализация не влияет (поля-свойства CIM, не текст).
const windowsNetInfoScript = `$ErrorActionPreference='SilentlyContinue'
$routes = @(Get-NetRoute -DestinationPrefix '0.0.0.0/0','::/0' | ForEach-Object { [pscustomobject]@{ ifIndex=[int]$_.InterfaceIndex; iface=[string]$_.InterfaceAlias; dest=[string]$_.DestinationPrefix; gw=[string]$_.NextHop; metric=[int]($_.RouteMetric + $_.InterfaceMetric) } })
$addrs = @(Get-NetIPAddress | Where-Object { $_.AddressFamily -eq 2 -or $_.AddressFamily -eq 23 } | ForEach-Object { [pscustomobject]@{ ifIndex=[int]$_.InterfaceIndex; iface=[string]$_.InterfaceAlias; cidr=([string]$_.IPAddress + '/' + [string]$_.PrefixLength) } })
$dns = @(Get-DnsClientServerAddress | ForEach-Object { $i=[int]$_.InterfaceIndex; $n=[string]$_.InterfaceAlias; foreach($s in @($_.ServerAddresses)){ if($s){ [pscustomobject]@{ ifIndex=$i; iface=$n; server=[string]$s } } } })
$adapters = @(Get-NetAdapter -IncludeHidden | ForEach-Object { [pscustomobject]@{ ifIndex=[int]$_.ifIndex; iface=[string]$_.Name; mac=[string]$_.MacAddress } })
[pscustomobject]@{ routes=$routes; addrs=$addrs; dns=$dns; adapters=$adapters } | ConvertTo-Json -Depth 5 -Compress`

func familyOfPrefix(prefix string) string {
	if strings.Contains(prefix, ":") {
		return "6"
	}
	if strings.Contains(prefix, ".") {
		return "4"
	}
	return ""
}

// buildNetworkSnapshot собирает снимок из сырых записей: маршруты по
// умолчанию без TUN, лучший маршрут каждого семейства определяет
// интерфейсы-источники; в адреса и DNS попадают только они (если маршрутов
// нет — все не-TUN интерфейсы). Это отсекает изменения TUN и посторонних
// интерфейсов.
func buildNetworkSnapshot(routes []routing.DefaultRoute, addrs []ifaceAddr, dns []ifaceDNS, macs []ifaceMAC, ssid, macFallback string) routing.NetworkSnapshot {
	clean := make([]routing.DefaultRoute, 0, len(routes))
	for _, r := range routes {
		if routing.IsOwnTUNInterface(r.Interface) || r.Interface == "" || (r.Family != "4" && r.Family != "6") {
			continue
		}
		r.Gateway = strings.TrimSpace(r.Gateway)
		clean = append(clean, r)
	}
	selected := map[string]bool{} // имена интерфейсов-источников
	selectedIdx := map[int]bool{} // их индексы (для записей без имени)
	snap := routing.NetworkSnapshot{DefaultRoutes: clean, SSID: strings.TrimSpace(ssid)}
	bestPerFamily := map[string]int{}
	for i, r := range clean {
		cur, ok := bestPerFamily[r.Family]
		if !ok || r.Metric < clean[cur].Metric ||
			(r.Metric == clean[cur].Metric && (r.Interface < clean[cur].Interface || (r.Interface == clean[cur].Interface && r.IfIndex < clean[cur].IfIndex))) {
			bestPerFamily[r.Family] = i
		}
	}
	for _, idx := range bestPerFamily {
		r := clean[idx]
		if r.Interface != "" {
			selected[r.Interface] = true
		}
		if r.IfIndex != 0 {
			selectedIdx[r.IfIndex] = true
		}
	}
	best4, has4 := bestPerFamily["4"]
	best6, has6 := bestPerFamily["6"]
	switch {
	case has4:
		r := clean[best4]
		snap.Gateway, snap.Interface, snap.InterfaceIndex = r.Gateway, r.Interface, r.IfIndex
	case has6:
		r := clean[best6]
		snap.Gateway, snap.Interface, snap.InterfaceIndex = r.Gateway, r.Interface, r.IfIndex
	}
	for _, a := range addrs {
		if routing.IsOwnTUNInterface(a.Iface) || a.Iface == "lo" || strings.HasPrefix(a.Iface, "Loopback") {
			continue
		}
		if !addressUsable(a.CIDR) {
			continue
		}
		if len(clean) > 0 && !selected[a.Iface] && !(a.Iface == "" && selectedIdx[a.IfIndex]) {
			continue
		}
		snap.Addresses = append(snap.Addresses, a.CIDR)
	}
	for _, d := range dns {
		if routing.IsOwnTUNInterface(d.Iface) || d.Server == "" {
			continue
		}
		// Глобальный DNS без интерфейса (resolv.conf) входит в снимок;
		// привязанный к другому интерфейсу — нет.
		if len(clean) > 0 && d.Iface != "" && !selected[d.Iface] {
			continue
		}
		if len(clean) > 0 && d.Iface == "" && d.IfIndex != 0 && !selectedIdx[d.IfIndex] {
			continue
		}
		snap.DNS = append(snap.DNS, d.Server)
	}
	_ = selectedIdx
	mac := strings.TrimSpace(macFallback)
	for _, m := range macs {
		if routing.IsOwnTUNInterface(m.Iface) || m.MAC == "" {
			continue
		}
		if snap.Interface != "" && m.Iface == snap.Interface {
			mac = m.MAC
			break
		}
		if mac == "" && m.IfIndex == snap.InterfaceIndex {
			mac = m.MAC
		}
	}
	snap.MAC = mac
	sort.Strings(snap.Addresses)
	sort.Strings(snap.DNS)
	return snap
}

// addressUsable отсекает loopback и link-local (169.254/16, fe80::/10):
// они не характеризуют исходную сеть и меняются вместе с TUN.
func addressUsable(cidr string) bool {
	ip, _, err := net.ParseCIDR(strings.TrimSpace(cidr))
	if err != nil || ip == nil {
		return false
	}
	if ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsUnspecified() {
		return false
	}
	return true
}

// parsePowerShellNetInfo разбирает JSON снимка (массивы или одиночные
// объекты — ConvertTo-Json в PowerShell 5.1 для одного элемента отдаёт
// объект, не массив).
func parsePowerShellNetInfo(data []byte) (routing.NetworkSnapshot, error) {
	trimmed := strings.TrimSpace(string(data))
	if trimmed == "" {
		return routing.NetworkSnapshot{}, fmt.Errorf("empty net info")
	}
	var raw struct {
		Routes   json.RawMessage `json:"routes"`
		Addrs    json.RawMessage `json:"addrs"`
		DNS      json.RawMessage `json:"dns"`
		Adapters json.RawMessage `json:"adapters"`
	}
	if err := json.Unmarshal([]byte(trimmed), &raw); err != nil {
		return routing.NetworkSnapshot{}, err
	}
	var routes []psRoute
	var addrs []psAddr
	var dns []psDNS
	var adapters []psAdapter
	if err := decodeArray(raw.Routes, &routes); err != nil {
		return routing.NetworkSnapshot{}, err
	}
	if err := decodeArray(raw.Addrs, &addrs); err != nil {
		return routing.NetworkSnapshot{}, err
	}
	if err := decodeArray(raw.DNS, &dns); err != nil {
		return routing.NetworkSnapshot{}, err
	}
	if err := decodeArray(raw.Adapters, &adapters); err != nil {
		return routing.NetworkSnapshot{}, err
	}
	rs := make([]routing.DefaultRoute, 0, len(routes))
	for _, r := range routes {
		dest := r.Dest
		if dest == "" {
			continue
		}
		fam := familyOfPrefix(dest)
		if fam == "" {
			continue
		}
		rs = append(rs, routing.DefaultRoute{Family: fam, Gateway: r.Gw, Interface: r.Iface, IfIndex: r.IfIndex, Metric: r.Metric})
	}
	as := make([]ifaceAddr, 0, len(addrs))
	for _, a := range addrs {
		as = append(as, ifaceAddr{Iface: a.Iface, IfIndex: a.IfIndex, CIDR: a.CIDR})
	}
	ds := make([]ifaceDNS, 0, len(dns))
	for _, d := range dns {
		ds = append(ds, ifaceDNS{Iface: d.Iface, IfIndex: d.IfIndex, Server: d.Server})
	}
	ms := make([]ifaceMAC, 0, len(adapters))
	for _, m := range adapters {
		ms = append(ms, ifaceMAC{Iface: m.Iface, IfIndex: m.IfIndex, MAC: m.MAC})
	}
	return buildNetworkSnapshot(rs, as, ds, ms, "", ""), nil
}

func decodeArray[T any](raw json.RawMessage, out *[]T) error {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return nil
	}
	if strings.HasPrefix(trimmed, "[") {
		return json.Unmarshal(raw, out)
	}
	var one T
	if err := json.Unmarshal(raw, &one); err != nil {
		return err
	}
	*out = append(*out, one)
	return nil
}

// parseIPRouteDefaults разбирает «ip -o -4/-6 route show default»: строки
// вида "default via 192.168.1.1 dev wlan0 proto dhcp src ... metric 600".
// ifIndexByName — соответствие имени интерфейса индексу ОС.
func parseIPRouteDefaults(out, family string, ifIndexByName map[string]int) []routing.DefaultRoute {
	var routes []routing.DefaultRoute
	for _, line := range strings.Split(out, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 3 || fields[0] != "default" {
			continue
		}
		r := routing.DefaultRoute{Family: family}
		for i := 1; i+1 < len(fields); i++ {
			switch fields[i] {
			case "via":
				r.Gateway = fields[i+1]
			case "dev":
				r.Interface = fields[i+1]
				r.IfIndex = ifIndexByName[r.Interface]
			case "metric":
				if m, err := strconv.Atoi(fields[i+1]); err == nil {
					r.Metric = m
				}
			}
		}
		if r.Interface == "" || routing.IsOwnTUNInterface(r.Interface) {
			continue
		}
		routes = append(routes, r)
	}
	return routes
}

// parseIPAddr разбирает «ip -o addr show»: "2: wlan0    inet 192.168.1.50/24
// brd ... scope global ..." и inet6-строки. Адреса собственного TUN и lo
// отбрасываются.
func parseIPAddr(out string) []ifaceAddr {
	var addrs []ifaceAddr
	for _, line := range strings.Split(out, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 4 {
			continue
		}
		idxStr := strings.TrimSuffix(fields[0], ":")
		ifIdx, err := strconv.Atoi(idxStr)
		if err != nil {
			continue
		}
		iface := strings.TrimSuffix(fields[1], ":")
		if iface == "" || iface == "lo" || routing.IsOwnTUNInterface(iface) {
			continue
		}
		for i := 2; i+1 < len(fields); i++ {
			if fields[i] != "inet" && fields[i] != "inet6" {
				continue
			}
			cidr := fields[i+1]
			if strings.Contains(cidr, "/") {
				addrs = append(addrs, ifaceAddr{Iface: iface, IfIndex: ifIdx, CIDR: cidr})
			}
			break
		}
	}
	return addrs
}

// parseResolvConf — серверы имён из /etc/resolv.conf.
func parseResolvConf(out string) []string {
	var servers []string
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) >= 2 && fields[0] == "nameserver" {
			servers = append(servers, fields[1])
		}
	}
	return servers
}

// bestDefaultRouteOf — лучший маршрут по умолчанию семейства вне
// собственного TUN (минимальная метрика, затем стабильный порядок).
func bestDefaultRouteOf(routes []routing.DefaultRoute, family string) (routing.DefaultRoute, bool) {
	var best routing.DefaultRoute
	found := false
	for _, r := range routes {
		if r.Family != family || routing.IsOwnTUNInterface(r.Interface) {
			continue
		}
		if !found || r.Metric < best.Metric ||
			(r.Metric == best.Metric && (r.Interface < best.Interface ||
				(r.Interface == best.Interface && r.IfIndex < best.IfIndex))) {
			best, found = r, true
		}
	}
	return best, found
}

func normalizeGateway(g string) string { return strings.ToLower(strings.TrimSpace(g)) }

func normalizeMAC(m string) string {
	r := strings.NewReplacer(":", "", "-", "", ".", "", " ", "")
	return strings.ToLower(r.Replace(strings.TrimSpace(m)))
}

// v4AddrSet — канонические IPv4 CIDR-адреса («ip/prefix») для сравнения
// снимков; IPv6/link-local и неразбираемое пропускаются.
func v4AddrSet(addrs []string) map[string]bool {
	out := map[string]bool{}
	for _, a := range addrs {
		ip, ipnet, err := net.ParseCIDR(strings.TrimSpace(a))
		if err != nil || ip == nil || ip.To4() == nil {
			continue
		}
		ones, _ := ipnet.Mask.Size()
		out[ip.To4().String()+"/"+strconv.Itoa(ones)] = true
	}
	return out
}

// samePhysicalConnection сравнивает последний удачный PowerShell-снимок с
// резервным (без PowerShell) по доступным обоим источникам полям: IPv4-
// маршрут по умолчанию (шлюз, индекс/имя интерфейса), IPv4-адреса источника,
// MAC. IPv6-маршруты/DNS в резерве недоступны и не сравниваются — их потеря
// это деградация источника, а не смена сети. Изменение любого из сравнимых
// полей означает другое физическое подключение.
func samePhysicalConnection(ps, fb routing.NetworkSnapshot) bool {
	p4, pok := bestDefaultRouteOf(ps.DefaultRoutes, "4")
	f4, fok := bestDefaultRouteOf(fb.DefaultRoutes, "4")
	if !pok || !fok {
		return false
	}
	if normalizeGateway(p4.Gateway) != normalizeGateway(f4.Gateway) {
		return false
	}
	if p4.IfIndex != 0 && f4.IfIndex != 0 && p4.IfIndex != f4.IfIndex {
		return false
	}
	if p4.Interface != "" && f4.Interface != "" && !strings.EqualFold(p4.Interface, f4.Interface) {
		return false
	}
	if p4.Interface == "" && f4.Interface == "" && p4.IfIndex == 0 && f4.IfIndex == 0 {
		return false
	}
	pa, fa := v4AddrSet(ps.Addresses), v4AddrSet(fb.Addresses)
	if len(pa) != len(fa) {
		return false
	}
	for a := range pa {
		if !fa[a] {
			return false
		}
	}
	if ps.MAC != "" && fb.MAC != "" && normalizeMAC(ps.MAC) != normalizeMAC(fb.MAC) {
		return false
	}
	return true
}

// parseRoutePrint4Gateway — резервный разбор «route print -4 0.0.0.0»
// (Windows) для случая, когда PowerShell недоступен: возвращает шлюз и
// локальный адрес интерфейса из первой строки 0.0.0.0/0.0.0.0.
func parseRoutePrint4Gateway(out string) (gateway, localIP string) {
	for _, line := range strings.Split(out, "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 5 && fields[0] == "0.0.0.0" && fields[1] == "0.0.0.0" {
			return fields[2], fields[3]
		}
	}
	return "", ""
}
