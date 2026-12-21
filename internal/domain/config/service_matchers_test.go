package config

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func decodeXrayRules(t *testing.T, cfg map[string]any) []map[string]any {
	t.Helper()
	raw, err := json.Marshal(cfg["routing"].(map[string]any)["rules"])
	if err != nil {
		t.Fatal(err)
	}
	var rules []map[string]any
	if err := json.Unmarshal(raw, &rules); err != nil {
		t.Fatal(err)
	}
	return rules
}

func strList(v any) []string {
	switch x := v.(type) {
	case []string:
		return x
	case []any:
		out := make([]string, 0, len(x))
		for _, item := range x {
			if s, ok := item.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

func containsStr(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}

func TestBuildConfigServiceNonDomainMatchersXray(t *testing.T) {
	sr := ServiceRoute{
		ID:           "custom",
		Path:         "proxy",
		ExactDomains: []string{"exact.example"},
		Suffixes:     []string{"cdn.example"},
		IPs:          []string{"203.0.113.10"},
		CIDRs:        []string{"198.51.100.0/24"},
		Protocols:    []string{"tcp", "udp"},
		Ports:        []int{443},
		PortRanges:   []string{"1000-2000"},
		Processes:    []string{"arena.exe"},
		GamePorts:    []int{10830},
	}
	built, err := BuildConfig(Input{
		Server: testServer(), Port: 10810, RoutingMode: "blocked",
		ServiceRoutes: []ServiceRoute{sr},
	})
	if err != nil {
		t.Fatal(err)
	}
	rules := decodeXrayRules(t, built.Config)
	var domains, ips, ports, networks, processes []string
	var outbound string
	for _, r := range rules {
		if r["outboundTag"] != "proxy" {
			continue
		}
		if ds := strList(r["domain"]); len(ds) > 0 {
			domains = append(domains, ds...)
			outbound, _ = r["outboundTag"].(string)
		}
		if is := strList(r["ip"]); len(is) > 0 {
			ips = append(ips, is...)
		}
		if ps, ok := r["port"].(string); ok && ps != "" {
			ports = append(ports, strings.Split(ps, ",")...)
		}
		if ns, ok := r["network"].(string); ok && ns != "" {
			networks = append(networks, strings.Split(ns, ",")...)
		}
		if pn := strList(r["processName"]); len(pn) > 0 {
			processes = append(processes, pn...)
		}
	}
	if !containsStr(domains, "full:exact.example") || !containsStr(domains, "domain:cdn.example") {
		t.Errorf("domain rule = %v", domains)
	}
	if !containsStr(ips, "203.0.113.10/32") || !containsStr(ips, "198.51.100.0/24") {
		t.Errorf("ip rule = %v", ips)
	}
	for _, want := range []string{"443", "1000-2000", "10830"} {
		if !containsStr(ports, want) {
			t.Errorf("port rule = %v, нет %q", ports, want)
		}
	}
	if !containsStr(networks, "tcp") || !containsStr(networks, "udp") {
		t.Errorf("network = %v", networks)
	}
	if !containsStr(processes, "arena.exe") {
		t.Errorf("processName = %v", processes)
	}
	if outbound != "proxy" {
		t.Errorf("outbound = %q", outbound)
	}
	// Игровой порт без явных протоколов даёт udp (игровой трафик).
	gameOnly := ServiceRoute{ID: "game", Path: "direct", Ports: []int{9000}, GamePorts: []int{10830}}
	built, err = BuildConfig(Input{Server: testServer(), Port: 10810, ServiceRoutes: []ServiceRoute{gameOnly}})
	if err != nil {
		t.Fatal(err)
	}
	foundUDN := false
	for _, r := range decodeXrayRules(t, built.Config) {
		if r["outboundTag"] == "direct" && strings.Contains(asString(r["network"]), "udp") && strings.Contains(asString(r["port"]), "10830") {
			foundUDN = true
		}
	}
	if !foundUDN {
		t.Error("игровой порт не дал правило port+udp")
	}
	// Legacy ServiceRoute (только Domains) новых правил не порождает.
	if got := XrayServiceRules(ServiceRoute{ID: "legacy", Domains: []string{"x.example"}, Path: "proxy"}, "proxy"); got != nil {
		t.Errorf("legacy дал лишние правила: %v", got)
	}
}

func asString(v any) string {
	s, _ := v.(string)
	return s
}

func TestCompileSingServiceRules(t *testing.T) {
	sr := ServiceRoute{
		ID:           "custom",
		Path:         "proxy",
		ExactDomains: []string{"exact.example"},
		Suffixes:     []string{"cdn.example"},
		IPs:          []string{"203.0.113.10"},
		CIDRs:        []string{"198.51.100.0/24"},
		Protocols:    []string{"tcp", "udp"},
		Ports:        []int{443},
		PortRanges:   []string{"1000-2000"},
		Processes:    []string{"arena.exe"},
		GamePorts:    []int{10830},
	}
	rules := CompileSingServiceRules(sr, "proxy")
	if len(rules) != 4 {
		t.Fatalf("правил = %d, хотим 4 (domain/ip/port/process): %v", len(rules), rules)
	}
	if !reflect.DeepEqual(rules[0]["domain"], []string{"exact.example"}) ||
		!reflect.DeepEqual(rules[0]["domain_suffix"], []string{"cdn.example"}) {
		t.Errorf("domain rule = %v", rules[0])
	}
	if !reflect.DeepEqual(rules[1]["ip_cidr"], []string{"203.0.113.10/32", "198.51.100.0/24"}) {
		t.Errorf("ip rule = %v", rules[1])
	}
	if !reflect.DeepEqual(rules[2]["port"], []int{443, 10830}) ||
		!reflect.DeepEqual(rules[2]["port_range"], []string{"1000:2000"}) ||
		!reflect.DeepEqual(rules[2]["network"], []string{"tcp", "udp"}) {
		t.Errorf("port/network rule = %v", rules[2])
	}
	if !reflect.DeepEqual(rules[3]["process_name"], []string{"arena.exe"}) {
		t.Errorf("process rule = %v", rules[3])
	}
	for _, r := range rules {
		if r["action"] != "route" || r["outbound"] != "proxy" {
			t.Errorf("действие/outbound: %v", r)
		}
	}
	// block-путь → reject без outbound.
	block := CompileSingServiceRules(ServiceRoute{ID: "b", Processes: []string{"bad.exe"}}, "block")
	if len(block) != 1 || block[0]["action"] != "reject" || block[0]["outbound"] != nil {
		t.Errorf("block rule = %v", block)
	}
}

func TestStrictProfileRulePrecedesCatalogProcessPort(t *testing.T) {
	built, err := BuildConfig(Input{
		Server: testServer(), Port: 10810, RoutingMode: "blocked",
		ProfileRoutes: []ProfileRoute{
			{Process: "arena.exe", Path: "block"},
			{Target: "blocked.example", Path: "block"},
		},
		ServiceRoutes: []ServiceRoute{{
			ID: "custom", Path: "proxy",
			Processes: []string{"arena.exe"},
			Ports:     []int{443},
			Protocols: []string{"tcp"},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	rules := decodeXrayRules(t, built.Config)
	blockIdx, catalogIdx := -1, -1
	for i, r := range rules {
		if r["outboundTag"] == "block" {
			if pn := strList(r["process"]); containsStr(pn, "arena.exe") && blockIdx < 0 {
				blockIdx = i
			}
			if ds := strList(r["domain"]); containsStr(ds, "domain:blocked.example") && blockIdx < 0 {
				blockIdx = i
			}
		}
		if r["outboundTag"] == "proxy" {
			if pn := strList(r["processName"]); containsStr(pn, "arena.exe") && catalogIdx < 0 {
				catalogIdx = i
			}
		}
	}
	if blockIdx < 0 || catalogIdx < 0 {
		t.Fatalf("не найдены правила: block=%d catalog=%d rules=%v", blockIdx, catalogIdx, rules)
	}
	if blockIdx >= catalogIdx {
		t.Errorf("строгое block-правило (%d) стоит не раньше каталожного process/port (%d)", blockIdx, catalogIdx)
	}
}
