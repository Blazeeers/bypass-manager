package routing

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"
	"strconv"
	"strings"
)

// Remembered — выученное решение для сети (стратегия zapret и узел).
type Remembered struct {
	Strategy string
	Server   string
	AtMS     int64
}

// OwnTUNPrefix — префикс имён собственных TUN-интерфейсов моста
// (bypass-tun-*). Их маршруты, адреса и DNS не являются сменой исходной сети.
const OwnTUNPrefix = "bypass-tun-"

// OfflineNetworkKey — ключ состояния «сети нет»: снимок без маршрута,
// адресов и идентификаторов. Отличается от пустого ключа (детектор ничего
// не сообщил) и от любого рабочего ключа, поэтому исчезновение и возврат
// сети — два перехода.
const OfflineNetworkKey = "net-offline"

// IsOwnTUNInterface сообщает, что имя интерфейса принадлежит нашему мосту.
func IsOwnTUNInterface(name string) bool {
	return strings.HasPrefix(strings.TrimSpace(name), OwnTUNPrefix)
}

// DefaultRoute — маршрут по умолчанию, выбранный ОС для семейства адресов.
// Metric — эффективная метрика (маршрут + интерфейс), меньшая лучше.
type DefaultRoute struct {
	Family    string `json:"family"` // "4" или "6"
	Gateway   string `json:"gateway"`
	Interface string `json:"iface"`
	IfIndex   int    `json:"ifindex"`
	Metric    int    `json:"metric"`
}

// NetworkSnapshot — снимок исходной сети (P1 §5): маршруты по умолчанию
// (v4/v6), индекс и имя интерфейса-источника, его адреса и DNS. Собственные
// TUN-интерфейсы (bypass-tun-*) сюда не попадают — их отфильтровывают
// детекторы и повторно Key.
type NetworkSnapshot struct {
	SSID           string
	Gateway        string
	MAC            string
	Interface      string
	InterfaceIndex int
	DefaultRoutes  []DefaultRoute
	// Addresses — адреса интерфейсов-источников в виде "ip/prefix".
	Addresses []string
	// DNS — серверы имён интерфейсов-источников.
	DNS []string
}

// bestRouteLocked выбирает лучший (минимальная метрика, затем стабильный
// порядок) маршрут по умолчанию семейства вне собственного TUN. Если
// несколько маршрутов семейства имеют различную эффективную метрику,
// берётся лучший; одинаковые метрики разрешаются по имени интерфейса и
// индексу, чтобы ключ был детерминирован.
func (n NetworkSnapshot) bestRoute(family string) (DefaultRoute, bool) {
	var best DefaultRoute
	found := false
	for _, r := range n.DefaultRoutes {
		if r.Family != family || IsOwnTUNInterface(r.Interface) {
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

// Key — ключ сети по каноническому снимку исходной сети: выбранные
// маршруты по умолчанию (адрес шлюза, имя и индекс интерфейса, метрика),
// адреса v4/v6 и DNS интерфейсов-источников. Изменения собственного TUN
// (bypass-tun-*) игнорируются. Если маршрутов нет, ключ строится по
// идентификаторам (MAC→шлюз→SSID) и адресам/DNS; полностью пустой снимок
// даёт "" (неизвестно), а не OfflineNetworkKey — это решает вызывающий.
func (n NetworkSnapshot) Key() string {
	var parts []string
	for _, family := range []string{"4", "6"} {
		if r, ok := n.bestRoute(family); ok {
			parts = append(parts, fmt.Sprintf("route:%s:%s:%s:%d:%d", r.Family, strings.TrimSpace(r.Gateway), strings.TrimSpace(r.Interface), r.IfIndex, r.Metric))
		}
	}
	addrs := make([]string, 0, len(n.Addresses))
	for _, a := range n.Addresses {
		a = strings.TrimSpace(a)
		if a != "" {
			addrs = append(addrs, a)
		}
	}
	sort.Strings(addrs)
	addrs = compactStrings(addrs)
	for _, a := range addrs {
		parts = append(parts, "addr:"+a)
	}
	dns := make([]string, 0, len(n.DNS))
	for _, d := range n.DNS {
		d = strings.TrimSpace(d)
		if d != "" {
			dns = append(dns, d)
		}
	}
	sort.Strings(dns)
	dns = compactStrings(dns)
	for _, d := range dns {
		parts = append(parts, "dns:"+d)
	}
	if len(parts) == 0 {
		// Только идентификаторы (SSID/MAC/шлюз): совместимость с прежним
		// ключом, когда маршрут/адреса недоступны.
		source := strings.TrimSpace(n.MAC)
		if source == "" {
			source = strings.TrimSpace(n.Gateway)
		}
		if source == "" {
			source = strings.TrimSpace(n.SSID)
		}
		if source == "" {
			return ""
		}
		parts = append(parts, "id:"+source)
	} else if iface := strings.TrimSpace(n.Interface); iface != "" && !IsOwnTUNInterface(iface) {
		parts = append(parts, "iface:"+iface+":"+strconv.Itoa(n.InterfaceIndex))
	}
	sum := sha256.Sum256([]byte(strings.Join(parts, "|")))
	return "net-" + hex.EncodeToString(sum[:8])
}

// StableKey — Key с явным состоянием «сети нет»: пустой снимок даёт
// OfflineNetworkKey (исчезновение сети — переход, а не отсутствие данных).
func (n NetworkSnapshot) StableKey() string {
	if k := n.Key(); k != "" {
		return k
	}
	return OfflineNetworkKey
}

func compactStrings(sorted []string) []string {
	if len(sorted) < 2 {
		return sorted
	}
	out := sorted[:1]
	for _, s := range sorted[1:] {
		if s != out[len(out)-1] {
			out = append(out, s)
		}
	}
	return out
}

// NetworkKey — ключ сети: MAC шлюза → шлюз → SSID (первое непустое);
// префикс "net-" и хэш для стабильной длины. Пустые компоненты
// пропускаются; все пустые — пустой ключ. Совместимый простой ключ для
// детекторов без снимка (NetworkSnapshot.Key — расширенный ключ §5).
func NetworkKey(ssid, gateway, mac string) string {
	ssid = strings.TrimSpace(ssid)
	gateway = strings.TrimSpace(gateway)
	mac = strings.TrimSpace(mac)
	source := mac
	if source == "" {
		source = gateway
	}
	if source == "" {
		source = ssid
	}
	if source == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(source))
	return "net-" + hex.EncodeToString(sum[:8])
}

// CommonUplink returns a single physical interface only when all available
// default routes select it. More specific on-link routes are not defaults.
func (n NetworkSnapshot) CommonUplink() (string, bool) {
	var name string
	for _, family := range []string{"4", "6"} {
		r, ok := n.bestRoute(family)
		if !ok {
			continue
		}
		if r.Interface == "" || name != "" && name != r.Interface {
			return "", false
		}
		name = r.Interface
	}
	return name, name != ""
}
