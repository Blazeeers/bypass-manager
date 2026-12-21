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
	raw, err := node.Compile(port)
	if err != nil {
		return nil, err
	}
	cfg := raw.(map[string]any)
	entries := append([]config.ProfileRoute{}, in.ProfileRoutes...)
	for _, rule := range routes.NormaliseRoutes(in.UserRoutes) {
		if in.TunEnabled && rule.Route == "direct" {
			continue
		}
		entries = append(entries, config.ProfileRoute{Target: rule.Domain, Path: rule.Route, Server: rule.Server})
	}
	var serviceRules []map[string]any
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
	if len(entries) == 0 && len(serviceRules) == 0 && !in.AdaptiveAll {
		return cfg, nil
	}
	var proxy map[string]any
	if err := json.Unmarshal(node.Outbound, &proxy); err != nil || len(proxy) == 0 {
		return nil, fmt.Errorf("invalid sing-box outbound")
	}
	proxy["tag"] = "proxy"
	out := []any{proxy, map[string]any{"type": "direct", "tag": "direct"}}
	listeners := cfg["inbounds"].([]any)
	section, _ := cfg["route"].(map[string]any)
	rules, _ := section["rules"].([]map[string]any)
	rules = append(rules, map[string]any{"action": "route", "source_ip_cidr": []string{"127.0.0.2/32"}, "outbound": "proxy"})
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
		rules = append(rules, rule)
	}
	rules = append(rules, serviceRules...)
	cfg["inbounds"] = listeners
	cfg["outbounds"] = out
	cfg["route"] = map[string]any{"final": "proxy", "rules": rules}
	return cfg, nil
}
