package main

import (
	"encoding/json"
	"errors"
	"net"
	"os"
	"strconv"
	"strings"
)

// pinnedDNSOutboundTag is the dedicated direct outbound used by pinned
// sing-box DNS servers. It carries bind_interface, so DNS queries made by the
// engine itself leave through the physical uplink instead of being captured
// by the TUN bridge (full tunnel auto_route captures private nets and DNS).
const pinnedDNSOutboundTag = "bypass-pin-dns"

// systemResolvConfPath is only read when a sing-box config has no dns section
// and an outbound server is a domain name. Tests override it.
var systemResolvConfPath = "/etc/resolv.conf"

// pinSingBoxDNS keeps sing-box DNS on the original interface.
//
//   - Existing dns.servers without detour get detour=bypass-pin-dns, a direct
//     outbound bound to iface. Servers that already name a detour are left
//     untouched: a detour to a direct outbound is already bound by pinExits;
//     a detour to a proxy exit is intentional. Local transports (local, dhcp,
//     hosts, fakeip, resolved, ...) do not dial a remote server and are left
//     alone. Legacy address-format servers were removed in sing-box 1.14 and
//     are not generated here.
//   - Without a dns section sing-box uses the system resolver, which cannot
//     be pinned by config. Only when an outbound server is a domain name we
//     materialise the IPv4 nameservers from /etc/resolv.conf as pinned UDP
//     servers and point those outbounds at the first one via domain_resolver.
//     Loopback stubs (127.0.0.53) are skipped; if nothing usable remains the
//     config is left unchanged (documented limitation).
//
// Xray is not covered: its dns section has no interface/sockopt binding, and
// full-tunnel DNS pinning is a sing-box guarantee (see docs/progress/tun-readiness.md).
func pinSingBoxDNS(cfg map[string]any, iface string) error {
	if iface == "" {
		return errors.New("missing pinned DNS interface")
	}
	outbounds, err := singBoxOutboundMaps(cfg)
	if err != nil {
		return err
	}
	dns, _ := cfg["dns"].(map[string]any)
	servers := dnsServerMaps(dns)
	pinned := false
	for _, server := range servers {
		if !singBoxDNSServerNeedsPin(server) {
			continue
		}
		server["detour"] = pinnedDNSOutboundTag
		pinned = true
	}
	if len(servers) == 0 {
		targets := domainServerOutbounds(outbounds)
		if len(targets) > 0 {
			resolvers := parseResolvNameservers(readSystemResolvConf())
			if len(resolvers) > 0 {
				if dns == nil {
					dns = map[string]any{}
					cfg["dns"] = dns
				}
				list := make([]any, 0, len(resolvers))
				first := ""
				for i, resolver := range resolvers {
					tag := pinnedDNSOutboundTag + "-" + strconv.Itoa(i)
					if first == "" {
						first = tag
					}
					list = append(list, map[string]any{
						"type": "udp", "tag": tag, "server": resolver, "server_port": 53,
						"detour": pinnedDNSOutboundTag,
					})
				}
				dns["servers"] = list
				if _, ok := dns["final"]; !ok {
					dns["final"] = first
				}
				for _, out := range targets {
					out["domain_resolver"] = first
				}
				pinned = true
			}
		}
	}
	if pinned {
		return ensurePinnedDNSOutbound(cfg, iface)
	}
	return nil
}

func singBoxOutboundMaps(cfg map[string]any) ([]map[string]any, error) {
	switch items := cfg["outbounds"].(type) {
	case []map[string]any:
		return items, nil
	case []any:
		out := make([]map[string]any, 0, len(items))
		for i, item := range items {
			if raw, ok := item.(json.RawMessage); ok {
				var v map[string]any
				if err := json.Unmarshal(raw, &v); err != nil || v == nil {
					return nil, errors.New("invalid sing-box outbound")
				}
				items[i] = v
				item = v
			}
			m, ok := item.(map[string]any)
			if !ok {
				return nil, errors.New("unsupported sing-box outbound format")
			}
			out = append(out, m)
		}
		return out, nil
	default:
		return nil, nil
	}
}

func dnsServerMaps(dns map[string]any) []map[string]any {
	if dns == nil {
		return nil
	}
	switch servers := dns["servers"].(type) {
	case []any:
		out := make([]map[string]any, 0, len(servers))
		for _, server := range servers {
			if m, ok := server.(map[string]any); ok {
				out = append(out, m)
			}
		}
		return out
	case []map[string]any:
		return servers
	}
	return nil
}

func singBoxDNSServerNeedsPin(server map[string]any) bool {
	if detour, ok := server["detour"].(string); ok && detour != "" {
		return false
	}
	if server["detour"] != nil {
		return false
	}
	kind, _ := server["type"].(string)
	switch kind {
	case "udp", "tcp", "tls", "quic", "https", "h3":
		return true
	case "":
		// Legacy server formats are rejected by sing-box 1.14, but keep the
		// detour pin for configs that still carry them.
		_, hasAddress := server["address"].(string)
		return hasAddress
	default:
		return false
	}
}

func domainServerOutbounds(outbounds []map[string]any) []map[string]any {
	var out []map[string]any
	for _, item := range outbounds {
		if item["domain_resolver"] != nil {
			continue
		}
		server, ok := item["server"].(string)
		if !ok || server == "" || loopbackHost(server) || net.ParseIP(strings.Trim(server, "[]")) != nil {
			continue
		}
		out = append(out, item)
	}
	return out
}

func ensurePinnedDNSOutbound(cfg map[string]any, iface string) error {
	outbounds, err := singBoxOutboundMaps(cfg)
	if err != nil {
		return err
	}
	for _, out := range outbounds {
		if out["tag"] != pinnedDNSOutboundTag {
			continue
		}
		if out["type"] != "direct" {
			return errors.New("conflicting pinned DNS outbound tag")
		}
		if old := out["bind_interface"]; old != nil && old != iface {
			return errors.New("conflicting DNS outbound interface")
		}
		out["bind_interface"] = iface
		return nil
	}
	out := map[string]any{"type": "direct", "tag": pinnedDNSOutboundTag, "bind_interface": iface}
	switch items := cfg["outbounds"].(type) {
	case []map[string]any:
		cfg["outbounds"] = append(items, out)
	case []any:
		cfg["outbounds"] = append(items, out)
	default:
		return errors.New("unsupported sing-box outbounds format")
	}
	return nil
}

func readSystemResolvConf() string {
	raw, err := os.ReadFile(systemResolvConfPath)
	if err != nil {
		return ""
	}
	return string(raw)
}

func parseResolvNameservers(raw string) []string {
	var out []string
	seen := map[string]bool{}
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(line)
		if i := strings.IndexAny(line, "#;"); i >= 0 {
			line = strings.TrimSpace(line[:i])
		}
		fields := strings.Fields(line)
		if len(fields) < 2 || fields[0] != "nameserver" {
			continue
		}
		ip := net.ParseIP(fields[1])
		if ip == nil || ip.To4() == nil || ip.IsLoopback() || ip.IsUnspecified() {
			continue
		}
		canonical := ip.To4().String()
		if seen[canonical] {
			continue
		}
		seen[canonical] = true
		out = append(out, canonical)
	}
	return out
}
