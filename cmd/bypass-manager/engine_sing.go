package main

import (
	"encoding/json"
	"fmt"
	"net/netip"

	"github.com/Blazeeers/bypass-manager/internal/component"
	"github.com/Blazeeers/bypass-manager/internal/domain/config"
	"github.com/Blazeeers/bypass-manager/internal/domain/routes"
)

// Preserve explicit node policy, then apply the same profile matchers as Xray.
func singConfig(dir string, node component.Node, alias string, port int, in *config.Input) (any, error) {
	in = prepareEngineRoutingInput(dir, alias, node, port, in)
	raw, err := node.Compile(port)
	if err != nil {
		return nil, err
	}
	cfg := raw.(map[string]any)
	if inbounds, ok := cfg["inbounds"].([]any); ok && len(inbounds) > 0 {
		if main, ok := inbounds[0].(map[string]any); ok {
			main["tag"] = singMainInboundTag
		}
	}
	entries := append([]config.ProfileRoute{}, in.ProfileRoutes...)
	needOrder := !in.ProfilePreserveOrder && (in.ProfileOrdered || config.ProfileNeedsOrder(entries))
	var rawEntries []config.ProfileRoute
	for _, rule := range routes.NormaliseRoutes(in.UserRoutes) {
		if in.TunEnabled && rule.Route == "direct" {
			continue
		}
		duplicate := false
		for _, entry := range entries {
			if entry.Raw && entry.Target == rule.Domain && entry.Path == rule.Route {
				duplicate = true
				break
			}
		}
		if duplicate {
			continue
		}
		rawEntries = append(rawEntries, config.ProfileRoute{Target: rule.Domain, Path: rule.Route, Server: rule.Server, Raw: true})
	}
	// Raw user routes keep longest-suffix precedence only in dynamic or
	// policy/canonical ordered compilation; legacy static sing-box preserves
	// its previous emission order like Xray.
	if config.RawRouteSuffixOrder(*in) {
		config.OrderProfile(rawEntries)
	}
	entries = append(entries, rawEntries...)
	if needOrder {
		config.OrderProfile(entries)
	}
	var serviceRules []map[string]any
	if !in.FinalBlock {
		// Under full-tunnel policy exhaustion Xray's terminal block precedes
		// generated service routes; do not let sing-box catalog routes override
		// the final block.
		for _, sr := range in.ServiceRoutes {
			if sr.Path != "proxy" && sr.Path != "direct" {
				continue
			}
			if len(config.CompileSingServiceRules(sr, sr.Path)) == 0 {
				for _, domain := range sr.Domains {
					entries = append(entries, config.ProfileRoute{Target: domain, Path: sr.Path})
				}
			}
			serviceRules = append(serviceRules, config.CompileSingServiceRules(sr, sr.Path)...)
		}
	}
	if len(entries) == 0 && len(serviceRules) == 0 && !in.AdaptiveAll && !in.FinalBlock && !in.UnknownPolicyEligible {
		return cfg, nil
	}
	var proxy map[string]any
	if err := json.Unmarshal(node.Outbound, &proxy); err != nil || len(proxy) == 0 {
		return nil, fmt.Errorf("invalid sing-box outbound")
	}
	proxy["tag"] = "proxy"
	out := []any{proxy, map[string]any{"type": "direct", "tag": "direct"}}
	finalTag := "proxy"
	if in.FinalBlock {
		out = append(out, map[string]any{"type": "block", "tag": "block"})
		finalTag = "block"
	}
	listeners := cfg["inbounds"].([]any)
	section, _ := cfg["route"].(map[string]any)
	nativeRules, _ := section["rules"].([]map[string]any)
	if in.UnknownPolicyEligible {
		nativeRules = filterNativeDirectRules(nativeRules, "sing-box")
	}
	generated := make([]map[string]any, 0, len(entries)+len(serviceRules))
	fallbackFlags := make([]bool, 0, len(entries)+len(serviceRules))
	tags := map[string]string{alias: "proxy", "": "proxy"}
	for _, entry := range entries {
		rule := map[string]any{"action": "route", "outbound": entry.Path}
		if entry.Path == "block" {
			rule = map[string]any{"action": "reject"}
		}
		if entry.Server != "" {
			tag, ok := tags[entry.Server]
			if !ok {
				other, err := component.Load(dir, entry.Server)
				if err != nil || other.Engine != "sing-box" {
					return nil, fmt.Errorf("invalid sing-box route server")
				}
				var ob map[string]any
				if err := json.Unmarshal(other.Outbound, &ob); err != nil || len(ob) == 0 {
					return nil, fmt.Errorf("invalid route outbound")
				}
				tag = fmt.Sprintf("route-%d", len(out))
				ob["tag"] = tag
				tags[entry.Server] = tag
				out = append(out, ob)
			}
			rule["outbound"] = tag
		}
		switch {
		case entry.GamePort != 0:
			if entry.GamePort == port {
				return nil, fmt.Errorf("game port conflicts with proxy")
			}
			tag := fmt.Sprintf("game-%d", entry.GamePort)
			listeners = append(listeners, map[string]any{"type": "socks", "tag": tag, "listen": "127.0.0.1", "listen_port": entry.GamePort})
			rule["inbound"] = []string{tag}
		case entry.Process != "":
			rule["process_name"] = []string{entry.Process}
		default:
			if ip, err := netip.ParseAddr(entry.Target); err == nil {
				rule["ip_cidr"] = []string{netip.PrefixFrom(ip, ip.BitLen()).String()}
			} else if _, err := netip.ParsePrefix(entry.Target); err == nil {
				rule["ip_cidr"] = []string{entry.Target}
			} else {
				rule["domain"] = []string{entry.Target}
				rule["domain_suffix"] = []string{"." + entry.Target}
			}
		}
		generated = append(generated, rule)
		fallbackFlags = append(fallbackFlags, entry.Path == "direct" && entry.PolicyVPNFallback && entry.Target != "")
	}
	generated = append(generated, serviceRules...)
	for range serviceRules {
		fallbackFlags = append(fallbackFlags, false)
	}
	generated = applyNativeIntersections(generated, nativeRules, "sing-box", nativeIntersectionOptions{fallbackFlags: fallbackFlags})
	probeRules, err := singProbeRules(node)
	if err != nil {
		return nil, err
	}
	endpoints, eerr := nodeProbeEndpoints(node)
	if eerr != nil {
		return nil, eerr
	}
	forcedForbidden := make([]bool, len(endpoints))
	for i, ep := range endpoints {
		forcedForbidden[i] = explicitReadinessBlocked(in, ep.host)
		if !forcedForbidden[i] && nativeBlockedReadiness(nativeRules, "sing-box", ep) {
			forcedForbidden[i] = true
		}
	}
	if nodeOutboundDirectOnly(node) {
		scan := append([]map[string]any{}, generated...)
		if !in.FinalBlock {
			scan = append(scan, nativeRules...)
		}
		probeRules = filterReadinessProbeRules(probeRules, endpoints, scan, "sing-box", true, forcedForbidden)
	} else {
		probeRules = filterReadinessProbeRules(probeRules, endpoints, nil, "sing-box", false, forcedForbidden)
	}
	auditRules := applyNativeIntersections(singAuditProbeRules(in, nodeOutboundDirectOnly(node)), nativeRules, "sing-box")
	rules := make([]map[string]any, 0, len(probeRules)+len(auditRules)+len(generated)+len(nativeRules))
	rules = append(rules, probeRules...)
	rules = append(rules, auditRules...)
	rules = append(rules, generated...)
	if !in.FinalBlock {
		rules = append(rules, nativeRules...)
	}
	cfg["inbounds"] = listeners
	cfg["outbounds"] = out
	cfg["route"] = map[string]any{"final": finalTag, "rules": rules}
	return cfg, nil
}
