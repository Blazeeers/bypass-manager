package config

import (
	"fmt"
	"net/netip"
	"sort"
	"strings"
)

// serviceRouteHasMatchers — есть ли у группы matcher'ы нового образца
// (не-legacy Domains). Legacy-поля обрабатываются старым путём, чтобы
// golden-конфиги встроенных групп не менялись.
func serviceRouteHasMatchers(sr ServiceRoute) bool {
	return len(sr.ExactDomains) > 0 || len(sr.Suffixes) > 0 || len(sr.IPs) > 0 ||
		len(sr.CIDRs) > 0 || len(sr.Protocols) > 0 || len(sr.Ports) > 0 ||
		len(sr.PortRanges) > 0 || len(sr.Processes) > 0 || len(sr.GamePorts) > 0
}

func serviceXrayDomains(sr ServiceRoute) []string {
	var out []string
	seen := map[string]bool{}
	add := func(v string) {
		v = strings.TrimSpace(v)
		if v == "" || seen[v] {
			return
		}
		seen[v] = true
		out = append(out, v)
	}
	// Точный домен: в Xray — full: (без поиска подстроки), в
	// sing-box — domain.
	for _, d := range sr.ExactDomains {
		if name := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(d), ".")); name != "" {
			add("full:" + name)
		}
	}
	// Суффикс: Xray "domain:x"; sing-box domain_suffix.
	for _, s := range sr.Suffixes {
		s = strings.ToLower(strings.TrimPrefix(strings.TrimSpace(s), "."))
		if s != "" {
			add("domain:" + s)
		}
	}
	return out
}

func serviceSingDomains(sr ServiceRoute) (exact, suffix []string) {
	seenExact, seenSuffix := map[string]bool{}, map[string]bool{}
	add := func(dst []string, seen map[string]bool, v string) []string {
		v = strings.TrimSpace(v)
		if v == "" || seen[v] {
			return dst
		}
		seen[v] = true
		return append(dst, v)
	}
	for _, d := range sr.ExactDomains {
		exact = add(exact, seenExact, strings.ToLower(strings.TrimSuffix(strings.TrimSpace(d), ".")))
	}
	for _, s := range sr.Suffixes {
		suffix = add(suffix, seenSuffix, strings.ToLower(strings.TrimPrefix(strings.TrimSpace(s), ".")))
	}
	return exact, suffix
}

func serviceIPs(sr ServiceRoute) []string {
	var out []string
	seen := map[string]bool{}
	add := func(v string) {
		v = strings.TrimSpace(v)
		if v == "" || seen[v] {
			return
		}
		seen[v] = true
		out = append(out, v)
	}
	for _, raw := range sr.IPs {
		text := strings.TrimSpace(raw)
		if addr, err := netip.ParseAddr(text); err == nil {
			add(netip.PrefixFrom(addr, addr.BitLen()).String())
		} else {
			add(text)
		}
	}
	for _, raw := range sr.CIDRs {
		text := strings.TrimSpace(raw)
		if prefix, err := netip.ParsePrefix(text); err == nil {
			add(prefix.Masked().String())
		} else {
			add(text)
		}
	}
	return out
}

// serviceNetwork — сетевой протокол для Xray network / sing-box network.
// tcp/udp/any — прямо; https/http/tls — tcp; mtproto — tcp+udp. Игровые
// порты добавляют udp, если протокол явно не ограничен только tcp.
func serviceNetwork(sr ServiceRoute) []string {
	if len(sr.Protocols) == 0 && len(sr.GamePorts) == 0 {
		return nil
	}
	tcp, udp := false, false
	for _, raw := range sr.Protocols {
		switch strings.ToLower(strings.TrimSpace(raw)) {
		case "any":
			return nil
		case "tcp", "http", "https", "tls":
			tcp = true
		case "udp":
			udp = true
		case "mtproto":
			tcp, udp = true, true
		}
	}
	if len(sr.GamePorts) > 0 {
		explicitTCPOnly := len(sr.Protocols) > 0 && tcp && !udp
		if !explicitTCPOnly {
			udp = true
		}
	}
	var out []string
	if tcp {
		out = append(out, "tcp")
	}
	if udp {
		out = append(out, "udp")
	}
	return out
}

func servicePortTokens(sr ServiceRoute) []string {
	var out []string
	seen := map[string]bool{}
	add := func(tok string) {
		if tok == "" || seen[tok] {
			return
		}
		seen[tok] = true
		out = append(out, tok)
	}
	for _, p := range sr.Ports {
		if p > 0 {
			add(fmt.Sprintf("%d", p))
		}
	}
	for _, r := range sr.PortRanges {
		r = strings.TrimSpace(r)
		if r != "" {
			add(r)
		}
	}
	for _, p := range sr.GamePorts {
		if p > 0 {
			add(fmt.Sprintf("%d", p))
		}
	}
	return out
}

func serviceSingPorts(sr ServiceRoute) (ports []int, ranges []string) {
	seenPort, seenRange := map[int]bool{}, map[string]bool{}
	for _, p := range append(append([]int(nil), sr.Ports...), sr.GamePorts...) {
		if p > 0 && !seenPort[p] {
			seenPort[p] = true
			ports = append(ports, p)
		}
	}
	for _, raw := range sr.PortRanges {
		text := strings.TrimSpace(raw)
		fromS, toS, ok := strings.Cut(text, "-")
		if !ok {
			continue
		}
		norm := fromS + ":" + toS // формат sing-box port_range
		if !seenRange[norm] {
			seenRange[norm] = true
			ranges = append(ranges, norm)
		}
	}
	sort.Ints(ports)
	return ports, ranges
}

// XrayServiceRules — правила Xray для не-legacy matcher'ов группы:
// domain, ip, port+network, processName. Правила кладутся в тот же
// outboundTag, что и доменные (цепочка ordered_paths/fallback не рвётся).
func XrayServiceRules(sr ServiceRoute, tag string) []map[string]any {
	if !serviceRouteHasMatchers(sr) {
		return nil
	}
	var rules []map[string]any
	if domains := serviceXrayDomains(sr); len(domains) > 0 {
		rules = append(rules, map[string]any{
			"type": "field", "outboundTag": tag, "domain": domains,
		})
	}
	if ips := serviceIPs(sr); len(ips) > 0 {
		rules = append(rules, map[string]any{
			"type": "field", "outboundTag": tag, "ip": ips,
		})
	}
	ports := servicePortTokens(sr)
	network := serviceNetwork(sr)
	if len(ports) > 0 || len(network) > 0 {
		rule := map[string]any{"type": "field", "outboundTag": tag}
		if len(ports) > 0 {
			rule["port"] = strings.Join(ports, ",")
		}
		if len(network) > 0 {
			rule["network"] = strings.Join(network, ",")
		}
		rules = append(rules, rule)
	}
	if len(sr.Processes) > 0 {
		rule := map[string]any{
			"type": "field", "outboundTag": tag,
			"processName": append([]string(nil), sr.Processes...),
		}
		if len(ports) == 0 && len(network) > 0 {
			rule["network"] = strings.Join(network, ",")
		}
		rules = append(rules, rule)
	}
	return rules
}

// CompileSingServiceRules — правила sing-box route для не-legacy
// matcher'ов группы: domain/domain_suffix, ip_cidr, port/port_range+
// network, process_name. action/outbound задаёт путь группы.
func CompileSingServiceRules(sr ServiceRoute, outbound string) []map[string]any {
	if !serviceRouteHasMatchers(sr) {
		return nil
	}
	base := func() map[string]any {
		if outbound == "block" {
			return map[string]any{"action": "reject"}
		}
		return map[string]any{"action": "route", "outbound": outbound}
	}
	var rules []map[string]any
	exact, suffix := serviceSingDomains(sr)
	if len(exact) > 0 || len(suffix) > 0 {
		rule := base()
		if len(exact) > 0 {
			rule["domain"] = exact
		}
		if len(suffix) > 0 {
			rule["domain_suffix"] = suffix
		}
		rules = append(rules, rule)
	}
	if ips := serviceIPs(sr); len(ips) > 0 {
		rule := base()
		rule["ip_cidr"] = ips
		rules = append(rules, rule)
	}
	ports, ranges := serviceSingPorts(sr)
	network := serviceNetwork(sr)
	if len(ports) > 0 || len(ranges) > 0 || len(network) > 0 {
		rule := base()
		if len(ports) > 0 {
			rule["port"] = ports
		}
		if len(ranges) > 0 {
			rule["port_range"] = ranges
		}
		if len(network) > 0 {
			rule["network"] = network
		}
		rules = append(rules, rule)
	}
	if len(sr.Processes) > 0 {
		rule := base()
		rule["process_name"] = append([]string(nil), sr.Processes...)
		if len(ports) == 0 && len(ranges) == 0 && len(network) > 0 {
			rule["network"] = network
		}
		rules = append(rules, rule)
	}
	return rules
}
