package component

import (
	"encoding/json"
	"errors"
	"net/netip"
	"sort"
	"strings"

	"github.com/Blazeeers/bypass-manager/internal/domain/routes"
)

// Policy applies only to traffic received by the local SOCKS endpoint.
type Policy struct {
	Rules []TrafficRule `json:"rules"`
}
type TrafficRule struct {
	Match    string       `json:"match"`
	Value    string       `json:"value"`
	Route    routes.Route `json:"route"`
	Priority int          `json:"priority"`
}

func validDomain(s string) bool {
	if s == "" || len(s) > 253 {
		return false
	}
	if _, err := netip.ParseAddr(s); err == nil {
		return false
	}
	for _, part := range strings.Split(s, ".") {
		if part == "" || len(part) > 63 || part[0] == '-' || part[len(part)-1] == '-' {
			return false
		}
		for _, r := range part {
			if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-') {
				return false
			}
		}
	}
	return true
}
func (p Policy) ordered() ([]TrafficRule, error) {
	bad := errors.New("invalid or unsupported traffic rule")
	if len(p.Rules) == 0 || len(p.Rules) > 512 {
		return nil, bad
	}
	rules := append([]TrafficRule(nil), p.Rules...)
	for i := range rules {
		r := &rules[i]
		if !r.Route.Valid() || r.Priority < 0 {
			return nil, bad
		}
		switch r.Match {
		case "exact", "suffix":
			r.Value = strings.ToLower(strings.TrimSuffix(r.Value, "."))
			if !validDomain(r.Value) {
				return nil, bad
			}
		case "ip":
			a, err := netip.ParseAddr(r.Value)
			if err != nil || a.Zone() != "" || a.Is4In6() {
				return nil, bad
			}
			r.Value = netip.PrefixFrom(a, a.BitLen()).String()
			r.Match = "cidr"
		case "cidr":
			prefix, err := netip.ParsePrefix(r.Value)
			if err != nil || prefix != prefix.Masked() || prefix.Addr().Is4In6() {
				return nil, bad
			}
		default:
			return nil, bad
		}
	}
	sort.SliceStable(rules, func(i, j int) bool {
		a, b := rules[i], rules[j]
		if a.Priority != b.Priority {
			return a.Priority > b.Priority
		}
		return a.Route == routes.RouteDirect && b.Route != routes.RouteDirect
	})
	return rules, nil
}

// Compile rejects unsupported combinations before starting an engine.
func (n Node) Compile(port int) (any, error) {
	cfg := n.Config(port).(map[string]any)
	if n.Policy == nil {
		return cfg, nil
	}
	if n.TUN || n.Engine != "xray" && n.Engine != "sing-box" {
		return nil, errors.New("unsupported policy target")
	}
	rules, err := n.Policy.ordered()
	if err != nil {
		return nil, err
	}
	var proxy map[string]any
	if json.Unmarshal(n.Outbound, &proxy) != nil || len(proxy) == 0 {
		return nil, errors.New("invalid outbound")
	}
	proxy["tag"] = "proxy"
	var compiled []map[string]any
	for _, r := range rules {
		item := map[string]any{}
		if n.Engine == "xray" {
			item["type"] = "field"
			item["outboundTag"] = r.Route
			switch r.Match {
			case "exact":
				item["domain"] = []string{"full:" + r.Value}
			case "suffix":
				item["domain"] = []string{"domain:" + r.Value}
			case "cidr":
				item["ip"] = []string{r.Value}
			}
		} else {
			if r.Route == routes.RouteBlock {
				item["action"] = "reject"
			} else {
				item["action"] = "route"
				item["outbound"] = r.Route
			}
			switch r.Match {
			case "exact":
				item["domain"] = []string{r.Value}
			case "suffix":
				item["domain"] = []string{r.Value}
				item["domain_suffix"] = []string{"." + r.Value}
			case "cidr":
				item["ip_cidr"] = []string{r.Value}
			}
		}
		compiled = append(compiled, item)
	}
	if n.Engine == "xray" {
		cfg["routing"] = map[string]any{"domainStrategy": "AsIs", "rules": compiled}
		cfg["outbounds"] = []any{proxy, map[string]string{"protocol": "freedom", "tag": "direct"}, map[string]string{"protocol": "blackhole", "tag": "block"}}
	} else {
		cfg["route"] = map[string]any{"final": "proxy", "rules": compiled}
		cfg["outbounds"] = []any{proxy, map[string]string{"type": "direct", "tag": "direct"}}
	}
	return cfg, nil
}
