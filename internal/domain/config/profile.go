package config

import (
	"fmt"
	"net/netip"
	"sort"
	"strings"

	"github.com/Blazeeers/bypass-manager/internal/domain/routes"
)

type ProfileRoute struct {
	Process  string
	Target   string
	Path     string
	Server   string
	GamePort int
	// Auto preserves selector origin (automatic rule) independently of the
	// resolved outbound path for ordering through later sorts.
	Auto bool
	// Raw marks explicit raw xray_routes entries: strict profile selectors
	// precede them, while automatic selectors remain below them.
	Raw bool
	// RawBlocked marks a raw route whose explicit path is forbidden by an
	// overlapping rule-level policy. It stays below the policy exception tier
	// so incompatible raw routes cannot widen a rule policy.
	RawBlocked bool
	// Policy marks rule-level policy-bearing auto/tgws routes: explicit
	// rule exceptions precede raw routes, which remain above normal automatic
	// selectors.
	Policy bool
	// Forced marks synthetic legacy forced-VPN entries: explicit fixed rules
	// outrank them, while they stay above automatic selectors.
	Forced bool
	// RequiresVPN marks compiled profile routes that depend on a real main VPN
	// outbound and must fail closed when the proxy tag is physically direct.
	RequiresVPN bool
	// FallbackDirect marks a policy route whose primary VPN step may fall back
	// to the direct transport when a direct-capable main outbound is required.
	FallbackDirect bool
	// PolicyVPNFallback marks an eligible automatic policy direct/zapret route
	// that may use its listed VPN step when a native mandatory proxy restriction
	// forbids direct on the selected transport. It is internal compilation
	// metadata and is never serialized into engine JSON.
	PolicyVPNFallback bool `json:"-"`
}

// ProfileNeedsOrder reports whether entries contain precedence-sensitive
// selectors (raw, forced or rule-level policy) requiring canonical ordering.
func ProfileNeedsOrder(entries []ProfileRoute) bool {
	for _, r := range entries {
		if r.Raw || r.Policy || r.Forced {
			return true
		}
	}
	return false
}

func profileEntries(list []ProfileRoute) []routes.RouteEntry {
	var entries []routes.RouteEntry
	for i, r := range list {
		if r.Server != "" {
			entries = append(entries, routes.RouteEntry{Domain: fmt.Sprintf("@profile:%d", i), Route: "proxy", Server: r.Server})
		}
	}
	return entries
}

// Dedicated loopback SOCKS inbounds select a game independently from DRoute.
func addProfileRoutes(in Input, cfg map[string]any, targets proxyTargetsResult) error {
	if len(in.ProfileRoutes) == 0 {
		return nil
	}
	inbound := cfg["inbounds"].([]map[string]any)
	used := map[int]bool{}
	for _, ib := range inbound {
		used[ib["port"].(int)] = true
	}
	section := cfg["routing"].(map[string]any)
	rules := section["rules"].([]map[string]any)
	type profileRule struct {
		route ProfileRoute
		rule  map[string]any
	}
	var regular, sensitiveRaw []profileRule
	for i, r := range in.ProfileRoutes {
		tag := r.Path
		if r.Server != "" {
			if named := targets.tags[fmt.Sprintf("@profile:%d", i)]; named != "" {
				tag = named
			}
		}
		var rule map[string]any
		if r.Process != "" {
			rule = map[string]any{"type": "field", "process": []string{r.Process}, "outboundTag": tag}
		} else if r.GamePort != 0 {
			if used[r.GamePort] {
				return fmt.Errorf("game port %d already used", r.GamePort)
			}
			used[r.GamePort] = true
			name := fmt.Sprintf("game-%d", r.GamePort)
			inbound = append(inbound, map[string]any{"tag": name, "listen": "127.0.0.1", "port": r.GamePort, "protocol": "socks", "settings": map[string]any{"auth": "noauth", "udp": true, "ip": "127.0.0.1"}})
			rule = map[string]any{"type": "field", "inboundTag": []string{name}, "outboundTag": tag}
		} else {
			rule = map[string]any{"type": "field", "outboundTag": tag}
			_, ip := netip.ParseAddr(r.Target)
			_, cidr := netip.ParsePrefix(r.Target)
			if ip == nil || cidr == nil {
				rule["ip"] = []string{r.Target}
			} else {
				rule["domain"] = []string{"domain:" + r.Target}
			}
		}
		item := profileRule{route: r, rule: rule}
		if r.Raw && r.Path == "direct" && profileRouteMatchesProtected(r) {
			// A raw direct override must stay below protected built-ins; a
			// compatible raw proxy keeps its resolved precedence ahead of a
			// parent direct rule (e.g. speed.cloudflare.com proxy).
			sensitiveRaw = append(sensitiveRaw, item)
		} else {
			regular = append(regular, item)
		}
	}
	// Internal API/DNS rules stay first. Profile rules keep their resolved order.
	// Protected DRoute/verify/Telegram rules are inserted separately: after
	// non-raw profile selectors (so explicit policy/DRoute constraints win),
	// before raw overrides for protected hostnames.
	internalEnd := 0
	for internalEnd < len(rules) {
		rule := rules[internalEnd]
		inboundTag, _ := rule["inboundTag"].([]string)
		if len(inboundTag) == 1 && inboundTag[0] == "api" {
			internalEnd++
			continue
		}
		if rule["port"] == "53" && tagString(rule["outboundTag"]) == "dns" {
			internalEnd++
			continue
		}
		break
	}
	protectedEnd := internalEnd
	var drouteRule, verifyRule, telegramRule map[string]any
	for protectedEnd < len(rules) {
		rule := rules[protectedEnd]
		inboundTag, _ := rule["inboundTag"].([]string)
		domains, _ := rule["domain"].([]string)
		switch {
		case len(inboundTag) == 1 && inboundTag[0] == "droute":
			drouteRule = rule
		case tagString(rule["outboundTag"]) == "proxy" && len(domains) == 1 && domains[0] == "domain:"+VerifyHost:
			verifyRule = rule
		case tagString(rule["outboundTag"]) == "proxy" && len(domains) == 1 && domains[0] == "domain:api.telegram.org":
			telegramRule = rule
		default:
			goto protectedDone
		}
		protectedEnd++
	}
protectedDone:
	if internalEnd > len(rules) {
		internalEnd = len(rules)
	}
	if protectedEnd > len(rules) {
		protectedEnd = len(rules)
	}
	protectedInsert := 0
	drouteInsert := 0
	for i, item := range regular {
		if !item.route.Raw {
			drouteInsert = i + 1
			if profileRouteMatchesProtected(item.route) {
				protectedInsert = i + 1
			}
		}
	}
	ordered := make([]map[string]any, 0, len(regular)+len(sensitiveRaw)+3)
	checked := func(pos int) {
		if drouteRule != nil && drouteInsert == pos {
			ordered = append(ordered, drouteRule)
			drouteRule = nil
		}
		if verifyRule != nil && protectedInsert == pos {
			ordered = append(ordered, verifyRule)
			verifyRule = nil
		}
		if telegramRule != nil && protectedInsert == pos {
			ordered = append(ordered, telegramRule)
			telegramRule = nil
		}
	}
	for i, item := range regular {
		checked(i)
		ordered = append(ordered, item.rule)
	}
	checked(len(regular))
	for _, item := range sensitiveRaw {
		ordered = append(ordered, item.rule)
	}
	merged := append([]map[string]any{}, rules[:internalEnd]...)
	merged = append(merged, ordered...)
	section["rules"] = append(merged, rules[protectedEnd:]...)
	cfg["inbounds"] = inbound
	return nil
}

func profileRouteMatchesProtected(r ProfileRoute) bool {
	if r.Process != "" || r.GamePort != 0 {
		return true
	}
	return profileTargetProtected(r.Target)
}

func profileTargetProtected(target string) bool {
	t := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(target), "."))
	if t == "" {
		return false
	}
	for _, host := range []string{"api.telegram.org", VerifyHost} {
		if t == host || strings.HasSuffix(host, "."+t) || strings.HasSuffix(t, "."+host) {
			return true
		}
	}
	return false
}

func tagString(v any) string {
	s, _ := v.(string)
	return s
}

func profileMatchAddr(raw string) (netip.Addr, bool) {
	s := strings.TrimSpace(raw)
	if len(s) >= 2 && s[0] == '[' && s[len(s)-1] == ']' {
		s = s[1 : len(s)-1]
	}
	addr, err := netip.ParseAddr(s)
	if err != nil {
		return netip.Addr{}, false
	}
	return addr.Unmap().WithZone(""), true
}

func profileMatchPrefix(raw string) (netip.Prefix, bool) {
	prefix, err := netip.ParsePrefix(strings.TrimSpace(raw))
	if err != nil {
		return netip.Prefix{}, false
	}
	if prefix.Addr().Is4In6() && prefix.Bits() >= 96 {
		prefix = netip.PrefixFrom(prefix.Addr().Unmap(), prefix.Bits()-96)
	}
	return prefix.Masked(), true
}

// OrderProfile is shared by the Xray and sing-box generators.
func OrderProfile(entries []ProfileRoute) {
	rank := func(r ProfileRoute) (int, int) {
		priority := 1
		switch {
		case !r.Auto && !r.Forced && r.Path == "block":
			priority = 0
		case r.Forced:
			priority = 2
		case r.Policy:
			priority = 3
		case r.Raw && !r.RawBlocked:
			priority = 3
		case r.Raw:
			priority = 4
		case r.Auto || r.Path == "adaptive":
			priority = 5
		}
		if r.Process != "" {
			if r.Policy {
				return priority, 1 << 30
			}
			return priority, -2
		}
		if r.GamePort != 0 {
			if r.Policy {
				return priority, 1<<30 - 1
			}
			return priority, -1
		}
		if p, ok := profileMatchPrefix(r.Target); ok {
			return priority, p.Bits()
		}
		if _, ok := profileMatchAddr(r.Target); ok {
			return priority, 129
		}
		return priority, len(strings.ToLower(strings.TrimSuffix(r.Target, ".")))
	}
	sort.SliceStable(entries, func(i, j int) bool {
		a, x := rank(entries[i])
		b, y := rank(entries[j])
		return a < b || a == b && x > y
	})
}
