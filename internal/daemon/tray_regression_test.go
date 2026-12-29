package daemon

import (
	"context"
	"encoding/json"
	krouting "github.com/Blazeeers/bypass-manager/internal/kernel/routing"
	"github.com/Blazeeers/bypass-manager/internal/storage"
	"testing"
)

func TestTraySessionDefaults(t *testing.T) {
	data := map[string]any{"catalog": map[string]any{"nodes": []any{map[string]any{"id": "a"}}}, "active_node": "a"}
	ensureConnectionDefaults(data)
	if missing := missingSessionConfig(&storage.State{Data: data}); len(missing) > 0 {
		t.Fatal(missing)
	}
	data["active_profile"] = "custom"
	data["mode"] = "all"
	ensureConnectionDefaults(data)
	if data["active_profile"] != "custom" || data["mode"] != "all" {
		t.Fatal(data)
	}
}
func TestTraySettings(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	out, e := s.handleConnectionsList(nil)
	if e != nil || out["tracking_available"] != false {
		t.Fatal(out, e)
	}
	for _, params := range []map[string]any{nil, {"keys": []any{"capture_mode", "routing_mode"}}} {
		out, e = s.handleSettingsGet(params)
		if e != nil {
			t.Fatal(e)
		}
		cfg := out["settings"].(map[string]any)
		if cfg["capture_mode"] != "existing_proxy" || cfg["routing_mode"] != "blocked" {
			t.Fatal(cfg)
		}
	}
	patch := map[string]any{"mode": "all", "xray_port": json.Number("21345")}
	args := map[string]any{"operation_id": "tray-mode", "expected_config_rev": json.Number("0"), "patch": patch}
	for i := 0; i < 2; i++ {
		if _, e := s.handleSettingsPatch(args); e != nil {
			t.Fatal(e)
		}
	}
	st, err := s.store.Load()
	if err != nil {
		t.Fatal(err)
	}
	in, err := s.buildRoutingInput(st, initialRouting(st))
	if err != nil || in.RoutingMode != "all" || in.PreferredProxyPort != 21345 {
		t.Fatal(in, err)
	}
	if publicSnapshot(st.Data)["capture_mode"] != "existing_proxy" {
		t.Fatal("capture mode missing")
	}
}
func TestTrayReportGeneration(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s.SetHealthProber(&fakeHealthProber{})
	set := func(g int) {
		_, err := s.store.Save(func(st *storage.State) {
			connMap(st)["generation"] = g
			st.Data["zapret_user_off"] = true
			st.Data["tgws_manual_off"] = true
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	set(3)
	for _, id := range []string{"zapret", "tgwsproxy"} {
		if item := s.healthServiceItem(context.Background(), id); item["detail"] != "off_config" {
			t.Fatal(item)
		}
	}
	s.runHealthCycle(context.Background(), nil)
	out, e := s.handleHealthGet(nil)
	if e != nil || out["fresh"] != true || out["report"].(map[string]any)["generation"] != float64(3) {
		t.Fatal(out, e)
	}
	set(4)
	out, e = s.handleHealthGet(nil)
	if e != nil || out["fresh"] != false {
		t.Fatal(out, e)
	}
}
func TestTrayProcessOnlyRelay(t *testing.T) {
	_, a, _ := policySession(t, policyOpts{reach: map[string]any{"mode": "all_captured", "active_checks": "off", "persist": false}, profile: policyProfile(map[string]any{"strategies": []any{"vpn", "direct"}}, map[string]any{"process": "pwsh.exe", "path": "auto"})})
	a.Mode = "profiles"
	view := a.relayPolicyStatus("example.org:443", "example.org", false)
	if view["reason"] != "no_matching_target_rule" || view["process_available"] != false {
		t.Fatal(view)
	}
}

func TestTrayNoZapretHealWithoutModule(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s.wireRoutingModules(nil)
	st, err := s.store.Load()
	if err != nil {
		t.Fatal(err)
	}
	s.applyRoutingDecision(st, &krouting.Decision{Actions: []krouting.Action{{Kind: krouting.ActServiceStart, Target: "zapret", Reason: "zapret_heal"}}}, nil)
	if s.loadPlanBudget().LastZapretHealMS != 0 {
		t.Fatal("attempted to heal absent module")
	}
}
