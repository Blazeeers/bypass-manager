package main

import (
	"encoding/json"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"strconv"
	"strings"

	"github.com/Blazeeers/bypass-manager/internal/component"
	"github.com/Blazeeers/bypass-manager/internal/daemon"
	"github.com/Blazeeers/bypass-manager/internal/domain/config"
	"github.com/Blazeeers/bypass-manager/internal/domain/policy"
	"github.com/Blazeeers/bypass-manager/internal/domain/routes"
	"github.com/Blazeeers/bypass-manager/internal/domain/routing"
	"github.com/Blazeeers/bypass-manager/internal/probe"
)

// probeEndpoint is one configured engine readiness target.
type probeEndpoint struct {
	host string
	port int
	ip   bool
}

func nodeProbeEndpoints(node component.Node) ([]probeEndpoint, error) {
	var out []probeEndpoint
	for _, raw := range []string{node.Probe, node.Probe2, node.DataProbe} {
		if raw == "" {
			continue
		}
		u, err := url.Parse(raw)
		if err != nil || u.Hostname() == "" {
			return nil, fmt.Errorf("invalid engine probe")
		}
		port := 80
		if u.Scheme == "https" {
			port = 443
		}
		if rawPort := u.Port(); rawPort != "" {
			n, err := strconv.Atoi(rawPort)
			if err != nil || n < 1 || n > 65535 {
				return nil, fmt.Errorf("invalid engine probe")
			}
			port = n
		}
		host := u.Hostname()
		out = append(out, probeEndpoint{host: host, port: port, ip: net.ParseIP(host) != nil})
	}
	return out, nil
}

func xrayProbeRules(node component.Node) ([]map[string]any, error) {
	endpoints, err := nodeProbeEndpoints(node)
	if err != nil {
		return nil, err
	}
	rules := make([]map[string]any, 0, len(endpoints))
	for _, ep := range endpoints {
		rule := map[string]any{
			"type": "field", "outboundTag": "proxy",
			"inboundTag": []string{"in"}, "sourceIP": []string{"127.0.0.2/32"},
			"port": strconv.Itoa(ep.port),
		}
		if ep.ip {
			rule["ip"] = []string{ep.host}
		} else {
			rule["domain"] = []string{"full:" + ep.host}
		}
		rules = append(rules, rule)
	}
	return rules, nil
}

const singMainInboundTag = "in"

func singProbeRules(node component.Node) ([]map[string]any, error) {
	endpoints, err := nodeProbeEndpoints(node)
	if err != nil {
		return nil, err
	}
	rules := make([]map[string]any, 0, len(endpoints))
	for _, ep := range endpoints {
		rule := map[string]any{
			"action": "route", "outbound": "proxy",
			"inbound":        []string{singMainInboundTag},
			"source_ip_cidr": []string{"127.0.0.2/32"},
			"port":           []int{ep.port},
		}
		if ep.ip {
			addr := net.ParseIP(ep.host)
			if addr4 := addr.To4(); addr4 != nil {
				rule["ip_cidr"] = []string{netip.PrefixFrom(netip.MustParseAddr(addr4.String()), 32).String()}
			} else if addr != nil {
				rule["ip_cidr"] = []string{netip.PrefixFrom(netip.MustParseAddr(addr.String()), 128).String()}
			}
		} else {
			rule["domain"] = []string{ep.host}
		}
		rules = append(rules, rule)
	}
	return rules, nil
}

func probeEndpointHostMatch(host string, m ruleMatcher) bool {
	host = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
	if addr, err := netip.ParseAddr(host); err == nil {
		addr = addr.Unmap()
		for _, prefix := range m.prefixes {
			if prefix.Contains(addr) {
				return true
			}
		}
		return false
	}
	for _, d := range m.domains {
		if d.suffix {
			if host == d.host || strings.HasSuffix(host, "."+d.host) {
				return true
			}
		} else if host == d.host {
			return true
		}
	}
	return false
}

func probeRulePortMatches(rule map[string]any, engine string, port int) bool {
	switch engine {
	case "sing-box":
		if values, ok := rule["port"].([]int); ok && len(values) > 0 {
			for _, p := range values {
				if p == port {
					return true
				}
			}
			return false
		}
		if ranges, ok := rule["port_range"].([]string); ok && len(ranges) > 0 {
			for _, raw := range ranges {
				from, to, ok := strings.Cut(strings.TrimSpace(raw), ":")
				if !ok {
					continue
				}
				lo, e1 := strconv.Atoi(from)
				hi, e2 := strconv.Atoi(to)
				if e1 == nil && e2 == nil && port >= lo && port <= hi {
					return true
				}
			}
			return false
		}
	default:
		if raw, ok := rule["port"]; ok && raw != nil {
			want := strconv.Itoa(port)
			switch v := raw.(type) {
			case string:
				if v != "" && v != want {
					return false
				}
			case []string:
				found := false
				for _, p := range v {
					if p == want {
						found = true
						break
					}
				}
				if len(v) > 0 && !found {
					return false
				}
			}
		}
	}
	return true
}

func readinessRuleMatches(rule map[string]any, engine string, ep probeEndpoint) bool {
	if !probeRulePortMatches(rule, engine, ep.port) {
		return false
	}
	m := ruleMatcherOf(rule, engine)
	if m.opaque {
		return false
	}
	if len(m.domains) == 0 && len(m.prefixes) == 0 {
		return false
	}
	return probeEndpointHostMatch(ep.host, m)
}

func explicitReadinessBlocked(in *config.Input, host string) bool {
	if in == nil {
		return false
	}
	for _, r := range in.ProfileRoutes {
		if r.Path != "block" || r.Auto || r.Policy || r.Process != "" || r.GamePort != 0 || r.Target == "" {
			continue
		}
		if matched, _ := routing.MatchRuleDomain(r.Target, host); matched {
			return true
		}
	}
	return false
}

func nativeBlockedReadiness(rules []map[string]any, engine string, ep probeEndpoint) bool {
	for _, rule := range rules {
		if nativeRulePath(rule, engine) != "block" {
			continue
		}
		if readinessRuleMatches(rule, engine, ep) {
			return true
		}
	}
	return false
}

func filterReadinessProbeRules(rules []map[string]any, endpoints []probeEndpoint, scan []map[string]any, engine string, directOnly bool, forced ...[]bool) []map[string]any {
	if len(rules) == 0 {
		return rules
	}
	var forcedForbidden []bool
	if len(forced) > 0 {
		forcedForbidden = forced[0]
	}
	out := make([]map[string]any, 0, len(rules))
	for i, rule := range rules {
		forbid := i < len(forcedForbidden) && forcedForbidden[i]
		if !forbid && directOnly && i < len(endpoints) {
			for _, effective := range scan {
				if !readinessRuleMatches(effective, engine, endpoints[i]) {
					continue
				}
				forbid = nativeRulePath(effective, engine) != "proxy"
				break
			}
		}
		if !forbid {
			out = append(out, rule)
		}
	}
	return out
}

func filterNativeDirectRules(rules []map[string]any, engine string) []map[string]any {
	out := make([]map[string]any, 0, len(rules))
	for _, rule := range rules {
		if nativeRulePath(rule, engine) == "direct" {
			continue
		}
		out = append(out, rule)
	}
	return out
}

func nativeRulePath(rule map[string]any, engine string) string {
	if engine == "sing-box" {
		action := nativeRouteName(rule["action"])
		if action == "reject" {
			return "block"
		}
		if action == "route" {
			return nativeRouteName(rule["outbound"])
		}
		return ""
	}
	return nativeRouteName(rule["outboundTag"])
}

type domainMatcher struct {
	host   string
	suffix bool
}

type ruleMatcher struct {
	domains  []domainMatcher
	prefixes []netip.Prefix
	opaque   bool
}

func parseRulePrefix(raw string) (netip.Prefix, bool) {
	raw = strings.TrimSpace(raw)
	if prefix, err := netip.ParsePrefix(raw); err == nil {
		return prefix.Masked(), true
	}
	if addr, err := netip.ParseAddr(raw); err == nil {
		addr = addr.Unmap()
		return netip.PrefixFrom(addr, addr.BitLen()), true
	}
	return netip.Prefix{}, false
}

func ruleMatcherOf(rule map[string]any, engine string) ruleMatcher {
	var out ruleMatcher
	addDomain := func(raw string, suffix bool) {
		raw = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(raw), "."))
		if strings.HasPrefix(raw, "geosite:") || strings.HasPrefix(raw, "geoip:") {
			out.opaque = true
			return
		}
		if raw == "" {
			return
		}
		if strings.HasPrefix(raw, "full:") {
			raw, suffix = raw[len("full:"):], false
		} else if strings.HasPrefix(raw, "domain:") {
			raw, suffix = raw[len("domain:"):], true
		}
		raw = strings.TrimPrefix(raw, ".")
		if raw != "" {
			out.domains = append(out.domains, domainMatcher{host: raw, suffix: suffix})
		}
	}
	if values, ok := rule["domain"].([]string); ok {
		for _, raw := range values {
			if engine == "sing-box" {
				addDomain(raw, false)
			} else {
				addDomain(raw, true)
			}
		}
	}
	if values, ok := rule["domain_suffix"].([]string); ok {
		for _, raw := range values {
			addDomain(raw, true)
		}
	}
	ipKeys := []string{"ip"}
	if engine == "sing-box" {
		ipKeys = []string{"ip_cidr", "ip"}
	}
	for _, key := range ipKeys {
		if values, ok := rule[key].([]string); ok {
			for _, raw := range values {
				trimmed := strings.ToLower(strings.TrimSpace(raw))
				if strings.HasPrefix(trimmed, "geoip:") || strings.HasPrefix(trimmed, "geosite:") {
					out.opaque = true
					continue
				}
				if prefix, ok := parseRulePrefix(raw); ok {
					out.prefixes = append(out.prefixes, prefix)
				}
			}
		}
	}
	return out
}

func domainsOverlap(a, b domainMatcher) bool {
	switch {
	case a.suffix && b.suffix:
		return a.host == b.host || strings.HasSuffix(a.host, "."+b.host) || strings.HasSuffix(b.host, "."+a.host)
	case a.suffix:
		return b.host == a.host || strings.HasSuffix(b.host, "."+a.host)
	case b.suffix:
		return a.host == b.host || strings.HasSuffix(a.host, "."+b.host)
	default:
		return a.host == b.host
	}
}

func cloneRule(rule map[string]any) map[string]any {
	out := make(map[string]any, len(rule))
	for k, v := range rule {
		out[k] = v
	}
	return out
}

func domainIntersection(a, b domainMatcher) (domainMatcher, bool) {
	if !domainsOverlap(a, b) {
		return domainMatcher{}, false
	}
	switch {
	case !a.suffix && !b.suffix:
		return domainMatcher{host: a.host}, true
	case !a.suffix:
		return domainMatcher{host: a.host}, true
	case !b.suffix:
		return domainMatcher{host: b.host}, true
	case a.host == b.host:
		return domainMatcher{host: a.host, suffix: true}, true
	case strings.HasSuffix(a.host, "."+b.host):
		return domainMatcher{host: a.host, suffix: true}, true
	default:
		return domainMatcher{host: b.host, suffix: true}, true
	}
}

func prefixIntersection(a, b netip.Prefix) (netip.Prefix, bool) {
	if !a.Overlaps(b) {
		return netip.Prefix{}, false
	}
	if a.Bits() >= b.Bits() {
		return a.Masked(), true
	}
	return b.Masked(), true
}

func matcherIntersections(generated, native ruleMatcher) []ruleMatcher {
	if native.opaque || generated.opaque && len(generated.domains) == 0 && len(generated.prefixes) == 0 {
		return nil
	}
	if len(generated.domains) == 0 && len(generated.prefixes) == 0 {
		if len(native.domains) == 0 && len(native.prefixes) == 0 {
			return []ruleMatcher{{}}
		}
		return []ruleMatcher{native}
	}
	if len(native.domains) == 0 && len(native.prefixes) == 0 {
		return []ruleMatcher{generated}
	}
	var out []ruleMatcher
	if len(generated.domains) > 0 && len(native.domains) > 0 {
		seen := map[string]bool{}
		for _, gd := range generated.domains {
			for _, nd := range native.domains {
				if inter, ok := domainIntersection(gd, nd); ok {
					key := fmt.Sprintf("%t:%s", inter.suffix, inter.host)
					if !seen[key] {
						seen[key] = true
						out = append(out, ruleMatcher{domains: []domainMatcher{inter}})
					}
				}
			}
		}
		return out
	}
	if len(generated.prefixes) > 0 && len(native.prefixes) > 0 {
		seen := map[string]bool{}
		for _, gp := range generated.prefixes {
			for _, np := range native.prefixes {
				if inter, ok := prefixIntersection(gp, np); ok {
					key := inter.String()
					if !seen[key] {
						seen[key] = true
						out = append(out, ruleMatcher{prefixes: []netip.Prefix{inter}})
					}
				}
			}
		}
	}
	return out
}

func setRuleMatcher(rule map[string]any, engine string, m ruleMatcher) bool {
	if engine == "sing-box" {
		delete(rule, "domain")
		delete(rule, "domain_suffix")
		delete(rule, "ip_cidr")
		delete(rule, "ip")
		var exact, suffix []string
		for _, d := range m.domains {
			if d.suffix {
				suffix = append(suffix, "."+d.host)
			} else {
				exact = append(exact, d.host)
			}
		}
		if len(exact) > 0 {
			rule["domain"] = exact
		}
		if len(suffix) > 0 {
			rule["domain_suffix"] = suffix
		}
		if len(m.prefixes) > 0 {
			values := make([]string, 0, len(m.prefixes))
			for _, p := range m.prefixes {
				values = append(values, p.String())
			}
			rule["ip_cidr"] = values
		}
		return len(m.domains) > 0 || len(m.prefixes) > 0
	}
	delete(rule, "domain")
	delete(rule, "ip")
	if _, ok := rule["type"]; !ok {
		rule["type"] = "field"
	}
	var domains, ips []string
	for _, d := range m.domains {
		if d.suffix {
			domains = append(domains, "domain:"+d.host)
		} else {
			domains = append(domains, "full:"+d.host)
		}
	}
	if len(domains) > 0 {
		rule["domain"] = domains
	}
	if len(m.prefixes) > 0 {
		for _, p := range m.prefixes {
			ips = append(ips, p.String())
		}
		rule["ip"] = ips
	}
	return len(m.domains) > 0 || len(m.prefixes) > 0
}

func setRuleAction(rule map[string]any, engine, action string) {
	if engine == "sing-box" {
		if action == "block" {
			rule["action"] = "reject"
			delete(rule, "outbound")
			return
		}
		rule["action"] = "route"
		rule["outbound"] = action
		return
	}
	rule["outboundTag"] = action
}

func profileRouteRuleMatcher(target, engine string) (ruleMatcher, bool) {
	raw := strings.TrimSpace(target)
	if raw == "" {
		return ruleMatcher{}, false
	}
	if prefix, ok := parseRulePrefix(raw); ok {
		return ruleMatcher{prefixes: []netip.Prefix{prefix}}, true
	}
	host := strings.ToLower(strings.TrimSuffix(strings.TrimPrefix(raw, "."), "."))
	if host == "" {
		return ruleMatcher{}, false
	}
	if engine == "sing-box" {
		return ruleMatcher{domains: []domainMatcher{{host: host}, {host: host, suffix: true}}}, true
	}
	return ruleMatcher{domains: []domainMatcher{{host: host, suffix: true}}}, true
}

func ruleMatcherKey(m ruleMatcher) string {
	var b strings.Builder
	for _, d := range m.domains {
		fmt.Fprintf(&b, "d:%t:%s;", d.suffix, d.host)
	}
	for _, p := range m.prefixes {
		fmt.Fprintf(&b, "p:%s;", p.Masked())
	}
	return b.String()
}

func profileFallbackMatcherKeys(dir string, node component.Node, in *config.Input, engine string) map[string]bool {
	if in == nil {
		return nil
	}
	out := map[string]bool{}
	for _, r := range in.ProfileRoutes {
		if r.Path != "direct" || !r.PolicyVPNFallback || r.Target == "" {
			continue
		}
		selectedDirect := nodeOutboundDirectOnly(node)
		if r.Server != "" {
			if other, err := component.Load(dir, r.Server); err == nil && other.Engine == node.Engine {
				selectedDirect = nodeOutboundDirectOnly(other)
			} else {
				// Prepared input already carries the selected-transport decision
				// when the server cannot be loaded from the runtime directory.
				selectedDirect = false
			}
		}
		if selectedDirect {
			continue
		}
		if m, ok := profileRouteRuleMatcher(r.Target, engine); ok {
			out[ruleMatcherKey(m)] = true
		}
	}
	return out
}

type nativeIntersectionOptions struct {
	fallbackFlags    []bool
	fallbackMatchers map[string]bool
}

// applyNativeIntersections injects narrowed native restrictions immediately
// before generated rules they intersect. Native rule priority order is kept:
// a higher-priority native direct exception is projected before a lower native
// proxy/block intersection, and only the actual overlap is blocked/restricted.
func isDRouteGeneratedRule(rule map[string]any, engine string) bool {
	if engine == "sing-box" {
		if tags, ok := rule["inbound"].([]string); ok {
			for _, tag := range tags {
				if tag == "droute" {
					return true
				}
			}
		}
		return false
	}
	if tags, ok := rule["inboundTag"].([]string); ok {
		for _, tag := range tags {
			if tag == "droute" {
				return true
			}
		}
	}
	return false
}

func applyNativeIntersections(generated, native []map[string]any, engine string, options ...nativeIntersectionOptions) []map[string]any {
	if len(generated) == 0 || len(native) == 0 {
		return generated
	}
	var opt nativeIntersectionOptions
	if len(options) > 0 {
		opt = options[0]
	}
	out := make([]map[string]any, 0, len(generated)+len(native))
	for i, rule := range generated {
		path := nativeRulePath(rule, engine)
		if path != "" && path != "block" {
			gm := ruleMatcherOf(rule, engine)
			droute := isDRouteGeneratedRule(rule, engine)
			fallbackEligible := false
			if path == "direct" && !droute {
				if i < len(opt.fallbackFlags) && opt.fallbackFlags[i] {
					fallbackEligible = true
				} else if len(opt.fallbackMatchers) > 0 {
					fallbackEligible = opt.fallbackMatchers[ruleMatcherKey(gm)]
				}
			}
			for _, nativeRule := range native {
				nPath := nativeRulePath(nativeRule, engine)
				action := ""
				switch {
				case droute:
					if nPath == "direct" || nPath == "proxy" || nPath == "block" {
						action = nPath
					}
				case path == "direct":
					switch nPath {
					case "direct":
						action = "direct"
					case "proxy":
						if fallbackEligible {
							action = "proxy"
						} else {
							action = "block"
						}
					case "block":
						action = "block"
					}
				default:
					// Generated proxy/adaptive/named outbounds.
					switch nPath {
					case "block":
						action = "block"
					case "direct", "proxy":
						// Higher-priority native exceptions permit the
						// generated preference; keep it ahead of lower blocks.
						action = path
					}
				}
				if action == "" {
					continue
				}
				for _, inter := range matcherIntersections(gm, ruleMatcherOf(nativeRule, engine)) {
					projected := cloneRule(rule)
					if !setRuleMatcher(projected, engine, inter) {
						continue
					}
					setRuleAction(projected, engine, action)
					out = append(out, projected)
				}
			}
		}
		out = append(out, rule)
	}
	return out
}
func nativePolicyRulesFromConfig(cfg map[string]any, engine string) []daemon.NativePolicyRule {
	var rules []map[string]any
	configEngine := "xray"
	sectionKey := "routing"
	if engine == "sing-box" {
		configEngine = "sing-box"
		sectionKey = "route"
	}
	if section, ok := cfg[sectionKey].(map[string]any); ok {
		rules, _ = section["rules"].([]map[string]any)
	}
	if engine == "sing-box" {
		// Native policy rules are appended as the final suffix of the compiled
		// sing-box rule list; generated projected rejects precede that suffix.
		start := len(rules)
		for start > 0 && isNativeSingConfigRule(rules[start-1]) {
			start--
		}
		rules = rules[start:]
	}
	out := make([]daemon.NativePolicyRule, 0, len(rules))
	for _, rule := range rules {
		action := ""
		if engine == "sing-box" {
			if nativeRouteName(rule["action"]) == "reject" {
				action = "block"
			} else if outbound, native := rule["outbound"].(routes.Route); native {
				action = string(outbound)
			} else {
				continue
			}
		} else {
			outbound, native := rule["outboundTag"].(routes.Route)
			if !native {
				continue
			}
			action = string(outbound)
		}
		if action != "proxy" && action != "direct" && action != "block" {
			continue
		}
		m := ruleMatcherOf(rule, configEngine)
		native := daemon.NativePolicyRule{Action: action, Prefixes: append(m.prefixes[:0:0], m.prefixes...)}
		for _, d := range m.domains {
			if d.suffix {
				native.SuffixDomains = append(native.SuffixDomains, d.host)
			} else {
				native.ExactDomains = append(native.ExactDomains, d.host)
			}
		}
		out = append(out, native)
	}
	return out
}
func nativePolicyRulesFromNode(node component.Node, port int) ([]daemon.NativePolicyRule, error) {
	if node.Policy == nil {
		return nil, nil
	}
	compiled, err := node.Compile(port)
	if err != nil {
		return nil, err
	}
	cfg, ok := compiled.(map[string]any)
	if !ok {
		return nil, nil
	}
	sectionKey := "routing"
	configEngine := "xray"
	if node.Engine == "sing-box" {
		sectionKey = "route"
		configEngine = "sing-box"
	}
	section, _ := cfg[sectionKey].(map[string]any)
	rules, _ := section["rules"].([]map[string]any)
	out := make([]daemon.NativePolicyRule, 0, len(rules))
	for _, rule := range rules {
		action := nativeRulePath(rule, configEngine)
		if action != "direct" && action != "proxy" && action != "block" {
			continue
		}
		m := ruleMatcherOf(rule, configEngine)
		native := daemon.NativePolicyRule{Action: action, Prefixes: append(m.prefixes[:0:0], m.prefixes...)}
		for _, d := range m.domains {
			if d.suffix {
				native.SuffixDomains = append(native.SuffixDomains, d.host)
			} else {
				native.ExactDomains = append(native.ExactDomains, d.host)
			}
		}
		out = append(out, native)
	}
	return out, nil
}

func isNativeXrayConfigRule(rule map[string]any) bool {
	_, ok := rule["outboundTag"].(routes.Route)
	return ok
}

func isNativeSingConfigRule(rule map[string]any) bool {
	if _, ok := rule["outbound"].(routes.Route); ok {
		return true
	}
	return nativeRouteName(rule["action"]) == "reject"
}

func mainOutboundDirectOnly(cfg map[string]any, engine string) bool {
	if engine == "sing-box" {
		outbounds, _ := cfg["outbounds"].([]any)
		for _, raw := range outbounds {
			ob, _ := raw.(map[string]any)
			if ob == nil || ob["tag"] != "proxy" {
				continue
			}
			kind, _ := ob["type"].(string)
			return strings.EqualFold(strings.TrimSpace(kind), "direct")
		}
		return false
	}
	outbounds, _ := cfg["outbounds"].([]map[string]any)
	for _, ob := range outbounds {
		if ob["tag"] != "proxy" {
			continue
		}
		protocol, _ := ob["protocol"].(string)
		return strings.EqualFold(strings.TrimSpace(protocol), "freedom")
	}
	return false
}

func outboundJSONDirectOnly(engine string, raw json.RawMessage) bool {
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil || len(out) == 0 {
		return false
	}
	if engine == "sing-box" {
		kind, _ := out["type"].(string)
		return strings.EqualFold(strings.TrimSpace(kind), "direct")
	}
	protocol, _ := out["protocol"].(string)
	return strings.EqualFold(strings.TrimSpace(protocol), "freedom")
}

func nodeOutboundDirectOnly(node component.Node) bool {
	return outboundJSONDirectOnly(node.Engine, node.Outbound)
}

func outboundCapabilities(dir, alias string, node component.Node, routing *config.Input) map[string]bool {
	out := map[string]bool{alias: nodeOutboundDirectOnly(node)}
	if routing == nil {
		return out
	}
	names := map[string]bool{}
	for _, r := range routing.ProfileRoutes {
		if r.Server != "" && r.Server != alias {
			names[r.Server] = true
		}
	}
	for _, entry := range routes.NormaliseRoutes(routing.UserRoutes) {
		if entry.Server != "" && entry.Server != alias {
			names[entry.Server] = true
		}
	}
	for name := range names {
		other, err := component.Load(dir, name)
		if err != nil || other.Engine != node.Engine {
			continue
		}
		out[name] = nodeOutboundDirectOnly(other)
	}
	return out
}

func engineAuditTargets(in *config.Input) []string {
	if in == nil {
		return nil
	}
	seen := map[string]bool{}
	var out []string
	add := func(domain string) {
		domain = strings.ToLower(strings.TrimPrefix(strings.TrimSuffix(strings.TrimSpace(domain), "."), "."))
		if domain == "" || seen[domain] {
			return
		}
		if _, err := netip.ParseAddr(domain); err == nil {
			return
		}
		if strings.Contains(domain, "/") {
			return
		}
		for _, route := range in.ProfileRoutes {
			if route.Path != "block" || route.Target == "" {
				continue
			}
			host := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(route.Target), "."))
			if host == domain || strings.HasSuffix(domain, "."+host) {
				return
			}
		}
		seen[domain] = true
		out = append(out, domain)
	}
	for _, domain := range in.AuditTargets {
		add(domain)
	}
	for _, domain := range routing.DefaultAuditDomains() {
		add(domain)
	}
	for _, id := range policy.HealthBuiltinProbes {
		for _, domain := range probe.TargetDomains(id) {
			add(domain)
		}
	}
	for _, id := range []string{"youtube", "discord", "telegram"} {
		for _, domain := range config.CatalogDomains(id) {
			add(domain)
		}
	}
	for _, route := range in.ProfileRoutes {
		if route.Process != "" || route.GamePort != 0 {
			continue
		}
		if route.Auto || route.Path == "zapret" {
			add(route.Target)
		}
	}
	return out
}

func xrayAuditProbeRules(in *config.Input, directOnly bool) []map[string]any {
	if in == nil {
		return nil
	}
	if in.FinalBlock || directOnly {
		return []map[string]any{{
			"type": "field", "outboundTag": "block",
			"inboundTag": []string{"in"}, "sourceIP": []string{"127.0.0.2/32"},
		}}
	}
	targets := engineAuditTargets(in)
	rules := make([]map[string]any, 0, len(targets))
	for _, host := range targets {
		rules = append(rules, map[string]any{
			"type": "field", "outboundTag": "proxy",
			"inboundTag": []string{"in"}, "sourceIP": []string{"127.0.0.2/32"},
			"domain": []string{"full:" + host}, "port": "443",
		})
	}
	return rules
}

func singAuditProbeRules(in *config.Input, directOnly bool) []map[string]any {
	if in == nil {
		return nil
	}
	if in.FinalBlock || directOnly {
		return []map[string]any{{
			"action":         "reject",
			"inbound":        []string{singMainInboundTag},
			"source_ip_cidr": []string{"127.0.0.2/32"},
		}}
	}
	targets := engineAuditTargets(in)
	rules := make([]map[string]any, 0, len(targets))
	for _, host := range targets {
		rules = append(rules, map[string]any{
			"action": "route", "outbound": "proxy",
			"inbound":        []string{singMainInboundTag},
			"source_ip_cidr": []string{"127.0.0.2/32"},
			"domain":         []string{host},
			"port":           []int{443},
		})
	}
	return rules
}
