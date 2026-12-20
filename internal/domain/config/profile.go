package config

import (
	"fmt"
	"net/netip"

	"github.com/Blazeeers/bypass-manager/internal/domain/routes"
)

type ProfileRoute struct {
	Process  string
	Target   string
	Path     string
	Server   string
	GamePort int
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
	var games, domains []map[string]any
	for i, r := range in.ProfileRoutes {
		tag := r.Path
		if r.Server != "" {
			if named := targets.tags[fmt.Sprintf("@profile:%d", i)]; named != "" {
				tag = named
			}
		}
		if r.Process != "" {
			games = append(games, map[string]any{"type": "field", "process": []string{r.Process}, "outboundTag": tag})
			continue
		}
		if r.GamePort != 0 {
			if used[r.GamePort] {
				return fmt.Errorf("game port %d already used", r.GamePort)
			}
			used[r.GamePort] = true
			name := fmt.Sprintf("game-%d", r.GamePort)
			inbound = append(inbound, map[string]any{"tag": name, "listen": "127.0.0.1", "port": r.GamePort, "protocol": "socks", "settings": map[string]any{"auth": "noauth", "udp": true}})
			games = append(games, map[string]any{"type": "field", "inboundTag": []string{name}, "outboundTag": tag})
			continue
		}
		rule := map[string]any{"type": "field", "outboundTag": tag}
		_, ip := netip.ParseAddr(r.Target)
		_, cidr := netip.ParsePrefix(r.Target)
		if ip == nil || cidr == nil {
			rule["ip"] = []string{r.Target}
		} else {
			rule["domain"] = []string{"domain:" + r.Target}
		}
		domains = append(domains, rule)
	}
	start := 1
	if in.TunEnabled {
		start++
	}
	merged := append([]map[string]any{}, rules[:start]...)
	merged = append(merged, games...)
	merged = append(merged, domains...)
	section["rules"] = append(merged, rules[start:]...)
	cfg["inbounds"] = inbound
	return nil
}
