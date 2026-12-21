package main

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/Blazeeers/bypass-manager/internal/domain/config"
)

func serviceMatcherRoute() config.ServiceRoute {
	return config.ServiceRoute{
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
}

func TestEngineServiceMatchersBothEngines(t *testing.T) {
	in := &config.Input{
		RoutingMode:   "blocked",
		DiscordVia:    "zapret",
		DroutePort:    config.DefaultDroutePort,
		XrayStatsPort: config.DefaultXrayStatsPort,
		ServiceRoutes: []config.ServiceRoute{serviceMatcherRoute()},
	}
	for _, engine := range []string{"xray", "sing-box"} {
		t.Run(engine, func(t *testing.T) {
			node := testNode()
			node.Engine = engine
			if engine == "sing-box" {
				node.Outbound = json.RawMessage(`{"type":"direct"}`)
			}
			cfg, err := engineConfig(node, "A", 10810, in)
			if err != nil {
				t.Fatal(err)
			}
			raw, err := json.Marshal(cfg)
			if err != nil {
				t.Fatal(err)
			}
			text := string(raw)
			common := []string{
				"exact.example", "203.0.113.10/32", "198.51.100.0/24",
				"443", "10830", "arena.exe", "tcp", "udp",
			}
			if engine == "xray" {
				common = append(common, "domain:cdn.example", "1000-2000", "processName")
			} else {
				common = append(common, "domain_suffix", "cdn.example", "1000:2000", "process_name", "ip_cidr", "port_range")
			}
			for _, want := range common {
				if !strings.Contains(text, want) {
					t.Errorf("%s: в конфиге нет %q\n%s", engine, want, text)
				}
			}
		})
	}
}

func TestEngineStrictRulePrecedesCatalogProcessPort(t *testing.T) {
	in := &config.Input{
		RoutingMode: "blocked",
		DiscordVia:  "zapret",
		UserRoutes:  map[string]any{"strict.example": "proxy"},
		ProfileRoutes: []config.ProfileRoute{
			{Process: "arena.exe", Path: "block"},
			{Target: "blocked.example", Path: "block"},
		},
		ServiceRoutes: []config.ServiceRoute{{
			ID: "custom", Path: "proxy",
			Processes: []string{"arena.exe"},
			Ports:     []int{443},
			Protocols: []string{"tcp"},
		}},
	}
	for _, engine := range []string{"xray", "sing-box"} {
		t.Run(engine, func(t *testing.T) {
			node := testNode()
			node.Engine = engine
			if engine == "sing-box" {
				node.Outbound = json.RawMessage(`{"type":"direct"}`)
			}
			cfg, err := engineConfig(node, "A", 10810, in)
			if err != nil {
				t.Fatal(err)
			}
			var rules []map[string]any
			if engine == "xray" {
				section := cfg.(map[string]any)["routing"].(map[string]any)
				b, _ := json.Marshal(section["rules"])
				if err := json.Unmarshal(b, &rules); err != nil {
					t.Fatal(err)
				}
			} else {
				section := cfg.(map[string]any)["route"].(map[string]any)
				b, _ := json.Marshal(section["rules"])
				if err := json.Unmarshal(b, &rules); err != nil {
					t.Fatal(err)
				}
			}
			blockIdx, catalogIdx, strictIdx := -1, -1, -1
			for i, r := range rules {
				if engine == "xray" {
					if r["outboundTag"] == "block" && strings.Contains(stringOf(r["process"]), "arena.exe") && blockIdx < 0 {
						blockIdx = i
					}
					if r["outboundTag"] == "block" && strings.Contains(stringOf(r["domain"]), "blocked.example") && strictIdx < 0 {
						strictIdx = i
					}
					if r["outboundTag"] == "proxy" && strings.Contains(stringOf(r["processName"]), "arena.exe") && catalogIdx < 0 {
						catalogIdx = i
					}
				} else {
					if r["action"] == "reject" && strings.Contains(stringOf(r["process_name"]), "arena.exe") && blockIdx < 0 {
						blockIdx = i
					}
					if r["action"] == "reject" && strings.Contains(stringOf(r["domain"]), "blocked.example") && strictIdx < 0 {
						strictIdx = i
					}
					if r["action"] == "route" && r["outbound"] == "proxy" && strings.Contains(stringOf(r["process_name"]), "arena.exe") && catalogIdx < 0 {
						catalogIdx = i
					}
				}
			}
			if blockIdx < 0 || strictIdx < 0 || catalogIdx < 0 {
				t.Fatalf("не найдены правила: block=%d strict=%d catalog=%d rules=%v", blockIdx, strictIdx, catalogIdx, rules)
			}
			if blockIdx >= catalogIdx || strictIdx >= catalogIdx {
				t.Errorf("строгие правила (%d/%d) не раньше каталожного process/port (%d)", blockIdx, strictIdx, catalogIdx)
			}
		})
	}
}

func stringOf(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}
