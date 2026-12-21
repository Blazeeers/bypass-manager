package routing

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/netip"
	"sort"
	"strings"

	"github.com/Blazeeers/bypass-manager/internal/domain/config"
	"github.com/Blazeeers/bypass-manager/internal/domain/servicecatalog"
)

type ProfileRule struct {
	Process  string   `json:"process,omitempty"`
	Service  string   `json:"service,omitempty"`
	Domains  []string `json:"domains,omitempty"`
	Path     string   `json:"path"`
	Server   string   `json:"server,omitempty"`
	GamePort int      `json:"game_port,omitempty"`
}
type RouteProfile struct {
	Name  string        `json:"name,omitempty"`
	Rules []ProfileRule `json:"rules"`
}
type Selection struct {
	ID    string
	Rules []ProfileRule
}

func decodeField(data map[string]any, key string, dst any) error {
	value, ok := data[key]
	if !ok {
		return nil
	}
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	if len(raw) > 256*1024 || string(raw) == "null" {
		return fmt.Errorf("invalid %s", key)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	return dec.Decode(dst)
}
func validTarget(domain string) bool {
	if _, err := netip.ParsePrefix(domain); err == nil {
		return true
	}
	if _, err := netip.ParseAddr(domain); err == nil {
		return true
	}
	if !asciiName(domain) || len(domain) > 253 || !strings.Contains(domain, ".") {
		return false
	}
	for _, part := range strings.Split(domain, ".") {
		if len(part) == 0 || len(part) > 63 || part[0] == '-' || part[len(part)-1] == '-' {
			return false
		}
	}
	return true
}
func validID(s string) bool { return len(s) <= 64 && asciiName(s) }

// ResolveProfiles validates the whole candidate, including inactive profiles,
// before settings.patch commits a catalog or selection change.
func ResolveProfiles(data map[string]any) (Selection, error) {
	var empty Selection
	rc, _ := NormaliseReachability(data["reachability"])
	adaptive := data["reachability"] != nil && rc.Mode != "" && rc.Mode != "off"
	var active string
	catalog := map[string][]string{}
	profiles := map[string]RouteProfile{}
	if err := decodeField(data, "routing_catalog", &catalog); err != nil {
		return empty, err
	}
	if err := decodeField(data, "routing_profiles", &profiles); err != nil {
		return empty, err
	}
	if err := decodeField(data, "routing_active", &active); err != nil {
		return empty, err
	}
	if len(profiles) > 64 || len(catalog) > 256 {
		return empty, fmt.Errorf("routing limits exceeded")
	}
	effectiveCatalog, err := servicecatalog.Compile(data["service_catalog"])
	if err != nil {
		return empty, err
	}
	for id, domains := range catalog {
		if len(ServiceDomains(id)) > 0 || effectiveCatalog.HasGroup(id) {
			return empty, fmt.Errorf("reserved service %q", id)
		}
		if !validID(id) || len(domains) == 0 || len(domains) > 256 {
			return empty, fmt.Errorf("invalid catalog service %q", id)
		}
		for _, domain := range domains {
			if !validTarget(domain) {
				return empty, fmt.Errorf("invalid target %q", domain)
			}
		}
	}
	for id, profile := range profiles {
		if !validID(id) || len(profile.Name) > 128 || len(profile.Rules) > 256 {
			return empty, fmt.Errorf("invalid profile %q", id)
		}
		used := map[string]bool{}
		ports := map[int]bool{DefaultXrayStatsPort: true, DefaultDRouteSocksPort: true, DefaultTgwsPort: true}
		for _, key := range []string{"xray_stats_port", "droute_socks_port", "tgws_port", "xray_port"} {
			if n, ok := toInt(data[key]); ok {
				ports[n] = true
			}
		}
		for i := range profile.Rules {
			r := &profile.Rules[i]
			if r.Service != "" {
				if !validID(r.Service) {
					return empty, fmt.Errorf("invalid service")
				}
				targets, ok := catalog[r.Service]
				if !ok {
					targets = effectiveCatalog.Targets(r.Service)
				}
				if len(targets) == 0 {
					targets = ServiceDomains(r.Service)
				}
				if len(targets) == 0 {
					return empty, fmt.Errorf("unknown service %q", r.Service)
				}
				r.Domains = append(r.Domains, targets...)
			}
			if r.Process != "" {
				if len(r.Process) > 128 || strings.TrimSpace(r.Process) != r.Process || strings.ContainsAny(r.Process, "/\\:*?<>|\x00\r\n") || used["process:"+strings.ToLower(r.Process)] {
					return empty, fmt.Errorf("invalid or duplicate process name")
				}
				used["process:"+strings.ToLower(r.Process)] = true
			}
			if len(r.Domains) == 0 && r.GamePort == 0 && r.Process == "" {
				return empty, fmt.Errorf("empty rule")
			}
			if r.GamePort != 0 {
				if r.GamePort < 1024 || r.GamePort > 65535 || ports[r.GamePort] || len(ports) > 40 {
					return empty, fmt.Errorf("invalid or duplicate game port")
				}
				ports[r.GamePort] = true
			}
			switch r.Path {
			case "direct", "vpn", "block":
			case "auto", "zapret":
				hasDomain := false
				for _, domain := range r.Domains {
					if _, err := netip.ParseAddr(domain); err != nil && !strings.Contains(domain, "/") {
						hasDomain = true
					}
				}
				if !hasDomain && !(adaptive && r.Path == "auto" && (r.Process != "" || r.GamePort != 0)) {
					return empty, fmt.Errorf("automatic path requires targets")
				}
			case "tgws":
				g, ok := effectiveCatalog.Group(r.Service)
				if !ok || !g.UsesMechanism("tgws") || r.Process != "" || r.GamePort != 0 || len(r.Domains) != len(effectiveCatalog.Targets(g.ID)) {
					return empty, fmt.Errorf("TGWS requires a tgws group")
				}
			default:
				return empty, fmt.Errorf("unknown route path")
			}
			if r.Server != "" && (r.Path != "vpn" || strings.TrimSpace(r.Server) != r.Server || len(r.Server) > 128 || strings.ContainsAny(r.Server, "\r\n\x00")) {
				return empty, fmt.Errorf("invalid VPN server")
			}
			if id == active && data["tun_enabled"] == true && (r.Path == "direct" || r.Path == "zapret") {
				return empty, fmt.Errorf("direct routing conflicts with full TUN")
			}
			for _, target := range r.Domains {
				if !validTarget(target) || used[target] || len(used) >= 2048 {
					return empty, fmt.Errorf("invalid or repeated target %q", target)
				}
				used[target] = true
			}
		}
	}
	if active == "" {
		return empty, nil
	}
	selected, ok := profiles[active]
	if !ok {
		return empty, fmt.Errorf("unknown routing profile %q", active)
	}
	return Selection{ID: active, Rules: selected.Rules}, nil
}

func (s Selection) AuditTargets(dynamic ...bool) []string {
	var out []string
	for _, r := range s.Rules {
		if len(dynamic) > 0 && dynamic[0] && r.Path == "auto" {
			continue
		}
		if r.Path == "auto" || r.Path == "zapret" {
			for _, target := range r.Domains {
				if _, err := netip.ParseAddr(target); err == nil || strings.Contains(target, "/") {
					continue
				}
				out = append(out, target)
			}
		}
	}
	sort.Strings(out)
	return out
}

// Compile resolves the chosen profile into ordered rules. Automatic choices
// are per destination, not shared between applications.
func (s Selection) Compile(layers Layers, zapret, full bool, dynamic ...bool) []config.ProfileRoute {
	effective := layers.Effective()
	var out []config.ProfileRoute
	for _, r := range s.Rules {
		resolve := func(target string) string {
			if len(dynamic) > 0 && dynamic[0] && !full && r.Path == "auto" {
				return "adaptive"
			}
			switch r.Path {
			case "vpn", "tgws":
				return "proxy"
			case "auto", "zapret":
				if full || r.Path == "zapret" && !zapret || effective[target] == PathProxy {
					return "proxy"
				}
				return "direct"
			default:
				return r.Path
			}
		}
		for _, target := range r.Domains {
			out = append(out, config.ProfileRoute{Target: target, Path: resolve(target), Server: r.Server})
		}
		if r.GamePort != 0 || r.Process != "" {
			path := resolve("")
			if r.Path == "auto" || r.Path == "zapret" {
				for _, target := range r.Domains {
					if resolve(target) == "proxy" {
						path = "proxy"
						break
					}
				}
			}
			if r.GamePort != 0 {
				out = append(out, config.ProfileRoute{GamePort: r.GamePort, Path: path, Server: r.Server})
			}
			if r.Process != "" {
				out = append(out, config.ProfileRoute{Process: r.Process, Path: path, Server: r.Server})
			}
		}
	}
	return out
}
