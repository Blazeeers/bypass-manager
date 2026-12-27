package main

import (
	"encoding/json"
	"github.com/Blazeeers/bypass-manager/internal/daemon"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/Blazeeers/bypass-manager/internal/component"
	"github.com/Blazeeers/bypass-manager/internal/domain/config"
)

func testNode() component.Node {
	return component.Node{
		Engine:   "xray",
		Outbound: json.RawMessage(`{"protocol":"vless","settings":{"vnext":[]}}`),
		Probe:    "https://example.invalid/probe",
	}
}

// TestEngineConfigNilRouting — routing == nil: старое поведение (компиляция
// узла без маршрутизации).
func TestEngineConfigNilRouting(t *testing.T) {
	node := testNode()
	got, err := engineConfig(node, "alias", 10810, nil)
	if err != nil {
		t.Fatal(err)
	}
	want, err := node.Compile(10810)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("routing=nil: конфиг расходится с node.Compile")
	}
}

// TestEngineConfigRouting — routing != nil: BuildConfig(Input) — три
// инбаунда (api 10085, mixed на порту, droute 10819), outbounds
// direct/proxy/block, валидный JSON.
func TestEngineConfigRouting(t *testing.T) {
	node := testNode()
	in := &config.Input{
		RoutingMode:   "blocked",
		DiscordVia:    "zapret",
		DroutePort:    config.DefaultDroutePort,
		XrayStatsPort: config.DefaultXrayStatsPort,
	}
	got, err := engineConfig(node, "test", 10810, in)
	if err != nil {
		t.Fatal(err)
	}
	cfg, ok := got.(map[string]any)
	if !ok {
		t.Fatalf("конфиг: %T", got)
	}
	// Валидный JSON (round-trip).
	raw, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	var round map[string]any
	if err := json.Unmarshal(raw, &round); err != nil {
		t.Fatalf("невалидный JSON: %v", err)
	}
	// Инбаунды: api 10085, mixed на 10810, droute 10819.
	inbounds, _ := cfg["inbounds"].([]map[string]any)
	if len(inbounds) != 3 {
		t.Fatalf("inbounds = %d, хотим 3", len(inbounds))
	}
	ports := map[string]int{}
	for _, ib := range inbounds {
		tag, _ := ib["tag"].(string)
		port, _ := ib["port"].(int)
		ports[tag] = port
		if tag == "in" && ib["protocol"] != "mixed" {
			t.Errorf("inbound in: protocol = %v, хотим mixed", ib["protocol"])
		}
	}
	if ports["api"] != 10085 || ports["in"] != 10810 || ports["droute"] != 10819 {
		t.Errorf("порты инбаундов: %v", ports)
	}
	// Outbounds: direct первым (blocked), outbound узла, block.
	outbounds, _ := cfg["outbounds"].([]map[string]any)
	if len(outbounds) != 3 {
		t.Fatalf("outbounds = %d, хотим 3", len(outbounds))
	}
	if outbounds[0]["tag"] != "direct" || outbounds[2]["tag"] != "block" {
		t.Errorf("outbounds[0]/[2]: %v / %v", outbounds[0], outbounds[2])
	}
	if outbounds[1]["protocol"] != "vless" {
		t.Errorf("outbounds[1]: %v, хотим outbound узла", outbounds[1])
	}
}

// TestEngineConfigServerTag — тег дополнительного outbound
// «proxy-имя-хеш» (сверка формата serverTag): маршрут с сервером из
// списка даёт additional outbound с тегом proxy-….
func TestEngineConfigServerTag(t *testing.T) {
	current := config.Server{Name: "test", Host: "example.invalid", Port: 443,
		Outbound: map[string]any{"protocol": "vless", "settings": map[string]any{"vnext": []any{}}}}
	other := config.Server{Name: "other", Host: "other.invalid", Port: 443,
		Outbound: map[string]any{"protocol": "vless", "settings": map[string]any{"vnext": []any{}}}}
	in := config.Input{
		Server: current, Servers: []config.Server{current, other}, CurrentServer: &current,
		Port: 10810, RoutingMode: "blocked", DiscordVia: "zapret",
		DroutePort:    config.DefaultDroutePort,
		XrayStatsPort: config.DefaultXrayStatsPort,
		UserRoutes:    map[string]any{"example.com": map[string]any{"route": "proxy", "server": "other"}},
	}
	built, err := config.BuildConfig(in)
	if err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, ob := range built.Config["outbounds"].([]map[string]any) {
		tag, _ := ob["tag"].(string)
		if strings.HasPrefix(tag, "proxy-other-") {
			found = true
		}
	}
	if !found {
		t.Errorf("нет outbound с тегом proxy-other-…: %v", built.Config["outbounds"])
	}
}

func TestEngineConfigNamedServer(t *testing.T) {
	dir := t.TempDir()
	in := &config.Input{UserRoutes: map[string]any{"example.org": map[string]any{"route": "proxy", "server": "B"}}}
	if _, err := engineConfigFromDir(dir, testNode(), "A", 10810, in); err == nil {
		t.Fatal("missing node silently replaced")
	}
	b := testNode()
	b.Outbound = json.RawMessage(`{"protocol":"socks","settings":{"servers":[{"address":"example.invalid","port":9999}]}}`)
	raw, err := json.Marshal(map[string]component.Node{"B": b})
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(dir, "nodes.json"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	got, err := engineConfigFromDir(dir, testNode(), "A", 10810, in)
	if err != nil {
		t.Fatal(err)
	}
	cfg := got.(map[string]any)
	tag := ""
	for _, ob := range cfg["outbounds"].([]map[string]any) {
		if ob["protocol"] == "socks" {
			tag = ob["tag"].(string)
		}
	}
	if tag == "" || tag == "proxy" {
		t.Fatal(tag)
	}
	for _, rule := range cfg["routing"].(map[string]any)["rules"].([]map[string]any) {
		ds, _ := rule["domain"].([]string)
		for _, d := range ds {
			if d == "domain:example.org" && rule["outboundTag"] == tag {
				return
			}
		}
	}
	t.Fatal("missing named outbound rule")
}

func TestEngineRuntimeWithoutGeodata(t *testing.T) {
	node := testNode()
	node.Probe = "http://192.0.2.1:18080/probe"
	raw, err := engineConfig(node, "A", 10810, &config.Input{})
	if err != nil {
		t.Fatal(err)
	}
	cfg := raw.(map[string]any)
	if err := prepareXrayRuntime(cfg, t.TempDir(), node, 10810); err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	for _, prefix := range []string{"geoip:", "geosite:"} {
		if strings.Contains(string(encoded), prefix) {
			t.Fatal(prefix)
		}
	}
	if cfg["outbounds"].([]map[string]any)[1]["tag"] != "proxy" {
		t.Fatal("missing proxy tag")
	}
	rules := cfg["routing"].(map[string]any)["rules"].([]map[string]any)
	probeFound := false
	for _, rule := range rules {
		ips, _ := rule["ip"].([]string)
		if len(ips) == 1 && ips[0] == "192.0.2.1" && rule["outboundTag"] == "proxy" {
			source, _ := rule["sourceIP"].([]string)
			if len(source) != 1 || source[0] != "127.0.0.2/32" {
				t.Fatalf("probe rule not scoped to dedicated source: %v", rule)
			}
			probeFound = true
		}
	}
	if !probeFound {
		t.Fatal("missing scoped probe rule", rules)
	}
	for _, r := range rules {
		if len(r) <= 2 {
			t.Fatal("empty rule", r)
		}
	}
}

func TestEngineGameProfile(t *testing.T) {
	for _, engine := range []string{"xray", "sing-box"} {
		node := testNode()
		node.Engine = engine
		if engine == "sing-box" {
			node.Outbound = json.RawMessage(`{"type":"direct"}`)
		}
		in := &config.Input{ProfileRoutes: []config.ProfileRoute{{GamePort: 10830, Path: "direct"}, {Target: "203.0.113.0/24", Path: "proxy"}, {Process: "arena.exe", Path: "proxy"}, {Target: "game.example", Path: "block"}}}
		cfg, err := engineConfig(node, "A", 10810, in)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal(cfg)
		if err != nil {
			t.Fatal(err)
		}
		for _, key := range []string{"game-10830", "203.0.113.0/24", "arena.exe", "game.example"} {
			if !strings.Contains(string(raw), key) {
				t.Errorf("%s missing %s", engine, key)
			}
		}
	}
}

func TestAdaptivePrivateExits(t *testing.T) {
	for _, engine := range []string{"xray", "sing-box"} {
		t.Run(engine, func(t *testing.T) {
			n := testNode()
			n.Engine = engine
			if engine == "sing-box" {
				n.Outbound = json.RawMessage(`{"type":"direct"}`)
			}
			for _, all := range []bool{false, true} {
				in := &config.Input{AdaptiveAll: all}
				mode := "all_captured"
				if !all {
					mode = "profiles"
					in.ProfileRoutes = []config.ProfileRoute{{Path: "adaptive", GamePort: 10830}}
				}
				value, err := engineConfig(n, "A", 10810, in)
				if err != nil {
					t.Fatal(err)
				}
				cfg := value.(map[string]any)
				a := &daemon.AdaptiveSession{Mode: mode}
				closeRelay, err := installAdaptive(cfg, engine, 10810, a, "", "")
				if err != nil {
					t.Fatal(err)
				}
				raw, err := json.Marshal(cfg)
				closeRelay()
				if err != nil {
					t.Fatal(err)
				}
				for _, k := range []string{"private-direct", "private-proxy", "adaptive", "127.0.0.1"} {
					if !strings.Contains(string(raw), k) {
						t.Fatalf("missing %s", k)
					}
				}
			}
		})
	}
}
