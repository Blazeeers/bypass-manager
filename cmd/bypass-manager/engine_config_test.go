package main

import (
	"encoding/json"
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
		RoutingMode:    "blocked",
		DiscordVia:     "zapret",
		StreamFallback: true,
		DroutePort:     config.DefaultDroutePort,
		XrayStatsPort:  config.DefaultXrayStatsPort,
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
		Port: 10810, RoutingMode: "blocked", DiscordVia: "zapret", StreamFallback: false,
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
