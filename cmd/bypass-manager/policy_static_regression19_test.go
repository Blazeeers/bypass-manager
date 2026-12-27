package main

import (
	"encoding/json"
	"fmt"
	"slices"
	"testing"

	"github.com/Blazeeers/bypass-manager/internal/domain/config"
)

func singRequestOutboundOnInbound(rules []map[string]any, final any, host, source, inbound string, port int) string {
	for _, rule := range rules {
		if tags, ok := rule["inbound"].([]string); ok && len(tags) > 0 && !slices.Contains(tags, inbound) {
			continue
		}
		if sources, ok := rule["source_ip_cidr"].([]string); ok {
			if !slices.Contains(sources, source) {
				continue
			}
		}
		if ports, ok := rule["port"].([]int); ok && len(ports) > 0 && !slices.Contains(ports, port) {
			continue
		}
		matched, hasDomain := ruleMatchesDomainList(rule, host)
		if hasDomain && !matched {
			continue
		}
		if _, hasIP := rule["ip_cidr"].([]string); hasIP && !hasDomain {
			continue
		}
		if _, hasProcess := rule["process_name"]; hasProcess {
			continue
		}
		if nativeRouteName(rule["action"]) == "reject" {
			return "block"
		}
		if out, ok := rule["outbound"]; ok {
			return fmt.Sprint(out)
		}
	}
	return fmt.Sprint(final)
}

func TestPOL173SingProbeAuditScopedToMainInboundRegression34(t *testing.T) {
	node := testNode()
	node.Engine = "sing-box"
	node.Outbound = json.RawMessage(`{"type":"vless","server":"a.invalid","server_port":443}`)
	node.Probe = "https://readiness.example/health"
	in := &config.Input{
		ProfileRoutes:  []config.ProfileRoute{{GamePort: 24900, Path: "block"}},
		ProfileOrdered: true,
		AuditTargets:   []string{"audit.example"},
		RoutingMode:    "blocked", DiscordVia: "zapret",
		DroutePort: config.DefaultDroutePort, XrayStatsPort: config.DefaultXrayStatsPort,
	}
	raw, err := engineConfigFromDir(t.TempDir(), node, "A", 10810, in)
	if err != nil {
		t.Fatal(err)
	}
	cfg := raw.(map[string]any)
	inbounds := cfg["inbounds"].([]any)
	mainTagged, gameTagged := false, false
	for _, rawInbound := range inbounds {
		ib, _ := rawInbound.(map[string]any)
		switch ib["tag"] {
		case singMainInboundTag:
			mainTagged = true
		case "game-24900":
			gameTagged = true
		}
	}
	if !mainTagged || !gameTagged {
		t.Fatalf("inbounds main=%v game=%v tags missing in=%+v", mainTagged, gameTagged, inbounds)
	}
	route := cfg["route"].(map[string]any)
	rules := route["rules"].([]map[string]any)
	for _, rule := range rules {
		sources, _ := rule["source_ip_cidr"].([]string)
		if slices.Contains(sources, "127.0.0.2/32") {
			inbound, _ := rule["inbound"].([]string)
			if len(inbound) != 1 || inbound[0] != singMainInboundTag {
				t.Fatalf("probe/audit rule not scoped to main inbound: %+v", rule)
			}
		}
	}
	final := route["final"]
	for _, tc := range []struct {
		name    string
		host    string
		source  string
		inbound string
		want    string
	}{
		{"readiness-main", "readiness.example", "127.0.0.2/32", singMainInboundTag, "proxy"},
		{"readiness-game-probe-source", "readiness.example", "127.0.0.2/32", "game-24900", "block"},
		{"readiness-game-client", "readiness.example", "127.0.0.1", "game-24900", "block"},
		{"audit-main", "audit.example", "127.0.0.2/32", singMainInboundTag, "proxy"},
		{"audit-game-probe-source", "audit.example", "127.0.0.2/32", "game-24900", "block"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := singRequestOutboundOnInbound(rules, final, tc.host, tc.source, tc.inbound, 443); got != tc.want {
				t.Fatalf("host=%s source=%s inbound=%s outbound=%q want %s rules=%+v", tc.host, tc.source, tc.inbound, got, tc.want, rules)
			}
		})
	}

	// Final block audit reject must also retain the main-inbound scope.
	nodeFinal := node
	nodeFinal.Probe = ""
	inFinal := *in
	inFinal.FinalBlock = true
	inFinal.AuditTargets = nil
	rawFinal, err := engineConfigFromDir(t.TempDir(), nodeFinal, "A", 10810, &inFinal)
	if err != nil {
		t.Fatal(err)
	}
	rulesFinal := rawFinal.(map[string]any)["route"].(map[string]any)["rules"].([]map[string]any)
	for _, rule := range rulesFinal {
		if nativeRouteName(rule["action"]) == "reject" {
			inbound, _ := rule["inbound"].([]string)
			if len(inbound) == 1 && inbound[0] == singMainInboundTag {
				return
			}
		}
	}
	t.Fatalf("sing final-block audit reject missing main inbound scope: %+v", rulesFinal)
}
