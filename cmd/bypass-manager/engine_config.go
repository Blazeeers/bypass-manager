package main

import (
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/Blazeeers/bypass-manager/internal/component"
	"github.com/Blazeeers/bypass-manager/internal/domain/config"
	"github.com/Blazeeers/bypass-manager/internal/domain/routes"
)

// engineConfig — конфигурация Xray для внешнего исполнителя (P0.3.2):
// routing != nil — полная сборка BuildConfig(Input) (маршрутизация ядра);
// routing == nil — старое поведение (компиляция узла, совместимость с
// тестами и откат). Порт и сервер заполняются здесь: узел даёт outbound,
// alias — имя сервера в конфиге.
func engineConfig(node component.Node, alias string, port int, routing *config.Input) (any, error) {
	return engineConfigFromDir("", node, alias, port, routing)
}

func engineConfigFromDir(dir string, node component.Node, alias string, port int, routing *config.Input) (any, error) {
	if routing != nil && !node.TUN && node.Engine == "sing-box" {
		return singConfig(dir, node, alias, port, routing)
	}
	if node.TUN && routing != nil && len(routing.ProfileRoutes) > 0 {
		return nil, fmt.Errorf("host-route TUN cannot apply a routing profile")
	}
	if routing == nil || node.Engine != "xray" || node.TUN {
		return node.Compile(port)
	}
	var out map[string]any
	if err := json.Unmarshal(node.Outbound, &out); err != nil {
		return nil, err
	}
	out["tag"] = "proxy"
	in := *routing
	in.Port = port
	srv := config.Server{Name: alias, Link: "node:" + alias, Outbound: out}
	in.Server, in.Servers, in.CurrentServer = srv, []config.Server{srv}, &srv
	seen := map[string]bool{alias: true}
	entries := routes.NormaliseRoutes(in.UserRoutes)
	for _, r := range in.ProfileRoutes {
		if r.Server != "" {
			entries = append(entries, routes.RouteEntry{Server: r.Server, Domain: r.Target})
		}
	}
	for _, rule := range entries {
		name := rule.Server
		if name == "" || seen[name] {
			continue
		}
		other, err := component.Load(dir, name)
		if err != nil || other.Engine != "xray" {
			return nil, fmt.Errorf("недоступен узел Xray для %s", rule.Domain)
		}
		var outbound map[string]any
		if err := json.Unmarshal(other.Outbound, &outbound); err != nil || len(outbound) == 0 {
			return nil, fmt.Errorf("некорректный outbound для %s", rule.Domain)
		}
		in.Servers = append(in.Servers, config.Server{Name: name, Link: "node:" + name, Outbound: outbound})
		seen[name] = true
	}
	built, err := config.BuildConfig(in)
	if err != nil {
		return nil, err
	}
	return built.Config, nil
}

// Runtime distributions may contain only the executable. Retain explicit
// domains, and never turn an empty geodata match into a catch-all rule.
func prepareXrayRuntime(cfg map[string]any, dir string, node component.Node, port int) error {
	available := map[string]bool{}
	for _, name := range []string{"geoip", "geosite"} {
		info, err := os.Stat(filepath.Join(dir, name+".dat"))
		available[name] = err == nil && info.Mode().IsRegular()
	}
	filter := func(row map[string]any, key string) bool {
		values, ok := row[key].([]string)
		if !ok {
			return true
		}
		kept := make([]string, 0, len(values))
		for _, value := range values {
			prefix, _, _ := strings.Cut(value, ":")
			if present, known := available[prefix]; known && !present {
				continue
			}
			kept = append(kept, value)
		}
		if len(kept) == 0 {
			delete(row, key)
			return false
		}
		row[key] = kept
		return true
	}
	for _, server := range cfg["dns"].(map[string]any)["servers"].([]map[string]any) {
		filter(server, "domains")
	}
	routing := cfg["routing"].(map[string]any)
	rules := routing["rules"].([]map[string]any)
	// Keep API traffic internal. Explicit node policy precedes generated routes.
	result := []map[string]any{rules[0]}
	if node.Policy != nil {
		native, err := node.Compile(port)
		if err != nil {
			return err
		}
		policy := native.(map[string]any)["routing"].(map[string]any)["rules"].([]map[string]any)
		result = append(result, policy...)
	}
	// An engine readiness check must exercise the selected outbound.
	for _, raw := range []string{node.Probe, node.Probe2, node.DataProbe} {
		if raw == "" {
			continue
		}
		u, err := url.Parse(raw)
		if err != nil || u.Hostname() == "" {
			return fmt.Errorf("invalid engine probe")
		}
		host := u.Hostname()
		rule := map[string]any{"type": "field", "outboundTag": "proxy", "inboundTag": []string{"in"}}
		if net.ParseIP(host) != nil {
			rule["ip"] = []string{host}
		} else {
			rule["domain"] = []string{"full:" + host}
		}
		if port := u.Port(); port != "" {
			rule["port"] = port
		} else if u.Scheme == "https" {
			rule["port"] = "443"
		} else {
			rule["port"] = "80"
		}
		result = append(result, rule)
	}
	result = append(result, map[string]any{"type": "field", "inboundTag": []string{"in"}, "sourceIP": []string{"127.0.0.2/32"}, "outboundTag": "proxy"})
	for _, rule := range rules[1:] {
		if filter(rule, "domain") && filter(rule, "ip") {
			result = append(result, rule)
		}
	}
	routing["rules"] = result
	return nil
}
