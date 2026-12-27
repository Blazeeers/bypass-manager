package daemon

import (
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/domain/config"
	"github.com/Blazeeers/bypass-manager/internal/domain/routing"
	"github.com/Blazeeers/bypass-manager/internal/modulehost"
	"github.com/Blazeeers/bypass-manager/internal/service/tgwsproxy"
	"github.com/Blazeeers/bypass-manager/internal/storage"
)

func TestPOL88RulePolicyWinsOverRawInProfileResolution(t *testing.T) {
	for _, reach := range []map[string]any{
		{"mode": "off"},
		{"mode": "all_captured", "active_checks": "off", "persist": false},
	} {
		s, err := NewServer(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.store.Save(func(st *storage.State) {
			st.Data["automation"] = degradeSwitchAuto(t).ToMap()
			st.Data["reachability"] = reach
			st.Data["xray_routes"] = map[string]any{"rule.example": "direct"}
			st.Data["routing_profiles"] = map[string]any{"p": map[string]any{"rules": []any{
				map[string]any{
					"domains": []any{"rule.example"}, "path": "auto",
					"policy": map[string]any{"strategies": []any{"vpn"}},
				},
			}}}
			st.Data["routing_active"] = "p"
		}); err != nil {
			t.Fatal(err)
		}
		st, _ := s.store.Load()
		in, err := s.buildRoutingInput(st, initialRouting(st))
		if err != nil {
			t.Fatal(err)
		}
		got := firstRoutePath(in.ProfileRoutes, "rule.example")
		if got == "direct" || got == "" {
			t.Fatalf("reach=%v first route=%q routes=%+v", reach, got, in.ProfileRoutes)
		}
		if reach["mode"] == "off" && got != "proxy" {
			t.Fatalf("static first route=%q want proxy", got)
		}
		if reach["mode"] == "all_captured" && got != "adaptive" {
			t.Fatalf("captured first route=%q want adaptive", got)
		}
	}
}

func TestPOL89SelectPathFalseIgnoresRulePolicyForRawPreference(t *testing.T) {
	auto, err := degradeSwitchAuto(t).ApplyPatch(map[string]any{
		"default_path": "direct",
		"overrides":    map[string]any{"select_path": false, "ask_before_switch": false},
	})
	if err != nil {
		t.Fatal(err)
	}
	run := func(withRulePolicy bool) (string, string, string, bool, bool) {
		s, err := NewServer(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		rule := map[string]any{"domains": []any{"api.deepseek.com"}, "path": "auto"}
		if withRulePolicy {
			rule["policy"] = map[string]any{"strategies": []any{"direct"}}
		}
		if _, err := s.store.Save(func(st *storage.State) {
			st.Data["automation"] = auto.ToMap()
			st.Data["reachability"] = map[string]any{"mode": "all_captured", "active_checks": "off", "persist": false}
			st.Data["xray_routes"] = map[string]any{"api.deepseek.com": "proxy"}
			st.Data["routing_profiles"] = map[string]any{"p": map[string]any{"rules": []any{rule}}}
			st.Data["routing_active"] = "p"
		}); err != nil {
			t.Fatal(err)
		}
		st, _ := s.store.Load()
		in, err := s.buildRoutingInput(st, initialRouting(st))
		if err != nil {
			t.Fatal(err)
		}
		enginePath := firstRoutePath(in.ProfileRoutes, "api.deepseek.com")
		in.Port = 10810
		in.Server = config.Server{Name: "test", Outbound: map[string]any{"protocol": "vless"}}
		built, err := config.BuildConfig(*in)
		if err != nil {
			t.Fatal(err)
		}
		rules := built.Config["routing"].(map[string]any)["rules"].([]map[string]any)
		engineRule := ""
		for _, r := range rules {
			raw, _ := json.Marshal(r)
			if bytes := string(raw); len(bytes) > 0 && (containsString(bytes, "api.deepseek.com")) {
				engineRule, _ = r["outboundTag"].(string)
				break
			}
		}
		clk := newFakeQualityClock(time.Unix(degradeBaseUnix, 0).UTC())
		a := buildPolicySession(t, s, clk, nil)
		defer a.Retire()
		planPath, _, _ := a.PlanFlow(1, "api.deepseek.com:443", false)
		out, perr := s.dispatch("reachability.explain", map[string]any{"host": "api.deepseek.com", "port": json.Number("443"), "transport": "tcp"})
		if perr != nil {
			t.Fatal(perr)
		}
		explainPath, _ := out["route"].(string)
		env := s.healthEnv()
		return enginePath, engineRule, planPath + "|" + explainPath, env.ProbeDirectAllowed["deepseek"], env.ProbeProxyAllowed["deepseek"]
	}
	b0, b1, b2, b3, b4 := run(false)
	a0, a1, a2, a3, a4 := run(true)
	if b0 != a0 || b1 != a1 || b2 != a2 || b3 != a3 || b4 != a4 {
		t.Fatalf("rule policy changed select_path=false behavior: before=%q/%q/%s/%v/%v after=%q/%q/%s/%v/%v",
			b0, b1, b2, b3, b4, a0, a1, a2, a3, a4)
	}
	if b0 != "proxy" || b1 != "proxy" || b2 != "proxy|proxy" || b3 || !b4 {
		t.Fatalf("select_path=false raw proxy not preserved: %q/%q/%s/%v/%v", b0, b1, b2, b3, b4)
	}
}

func containsString(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}

func TestPOL90ParentProxyPreservedForSiblings(t *testing.T) {
	for _, order := range []string{"parent-first", "child-first"} {
		for _, dynamic := range []bool{false, true} {
			name := order + "/static"
			reach := map[string]any{"mode": "off"}
			if dynamic {
				name = order + "/captured"
				reach = map[string]any{"mode": "all_captured", "active_checks": "off", "persist": false}
			}
			t.Run(name, func(t *testing.T) {
				parent := map[string]any{"domains": []any{"corp.example"}, "path": "auto"}
				child := map[string]any{
					"domains": []any{"chat.corp.example"}, "path": "auto",
					"policy": map[string]any{"strategies": []any{"direct"}},
				}
				rules := []any{parent, child}
				if order == "child-first" {
					rules = []any{child, parent}
				}
				s, err := NewServer(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				if _, err := s.store.Save(func(st *storage.State) {
					st.Data["automation"] = degradeSwitchAuto(t).ToMap()
					st.Data["reachability"] = reach
					st.Data["xray_routes"] = map[string]any{"corp.example": "proxy"}
					st.Data["routing_profiles"] = map[string]any{"p": map[string]any{
						"policy": map[string]any{"strategies": []any{"direct"}},
						"rules":  rules,
					}}
					st.Data["routing_active"] = "p"
				}); err != nil {
					t.Fatal(err)
				}
				st, _ := s.store.Load()
				in, err := s.buildRoutingInput(st, initialRouting(st))
				if err != nil {
					t.Fatal(err)
				}
				chatEngine := firstRoutePath(in.ProfileRoutes, "chat.corp.example")
				mailEngine := firstRoutePath(in.ProfileRoutes, "mail.corp.example")
				if dynamic {
					if chatEngine == "proxy" || mailEngine != "proxy" {
						t.Fatalf("engine routes chat=%q mail=%q routes=%+v", chatEngine, mailEngine, in.ProfileRoutes)
					}
					clk := newFakeQualityClock(time.Unix(degradeBaseUnix, 0).UTC())
					a := buildPolicySession(t, s, clk, nil)
					defer a.Retire()
					if p, _, _ := a.PlanFlow(1, "chat.corp.example:443", false); p != "direct" {
						t.Fatalf("PlanFlow chat=%q want direct", p)
					}
					if p, _, reason := a.PlanFlow(2, "mail.corp.example:443", false); p != "proxy" || reason != "policy_forced" {
						t.Fatalf("PlanFlow mail=%q/%q want proxy policy_forced", p, reason)
					}
					for _, tc := range []struct{ host, want string }{
						{"chat.corp.example", "direct"},
						{"mail.corp.example", "proxy"},
					} {
						out, perr := s.dispatch("reachability.explain", map[string]any{"host": tc.host, "port": json.Number("443"), "transport": "tcp"})
						if perr != nil {
							t.Fatal(perr)
						}
						if out["route"] != tc.want {
							t.Fatalf("explain %s route=%v want %s", tc.host, out["route"], tc.want)
						}
					}
				} else {
					if chatEngine != "direct" || mailEngine != "proxy" {
						t.Fatalf("static engine routes chat=%q mail=%q routes=%+v", chatEngine, mailEngine, in.ProfileRoutes)
					}
				}
				settings := routing.SettingsFrom(st.Data)
				hp := s.newHealthProbePolicy(st, settings, false)
				if hp.routeAllowed("chat.corp.example", false) != true || hp.routeAllowed("chat.corp.example", true) != false {
					t.Fatalf("chat probe permissions direct=%v proxy=%v", hp.routeAllowed("chat.corp.example", false), hp.routeAllowed("chat.corp.example", true))
				}
				if hp.routeAllowed("mail.corp.example", false) != false || hp.routeAllowed("mail.corp.example", true) != true {
					t.Fatalf("mail probe permissions direct=%v proxy=%v", hp.routeAllowed("mail.corp.example", false), hp.routeAllowed("mail.corp.example", true))
				}
			})
		}
	}
}

func TestPOL91StaticLegacyDeclarationOrderPreserved(t *testing.T) {
	for _, order := range []string{"vpn-first", "direct-first"} {
		s, err := NewServer(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		vpnRule := map[string]any{"domains": []any{"example.org"}, "path": "vpn"}
		directRule := map[string]any{"domains": []any{"public.example.org"}, "path": "direct"}
		rules := []any{vpnRule, directRule}
		want := "proxy"
		if order == "direct-first" {
			rules = []any{directRule, vpnRule}
			want = "direct"
		}
		if _, err := s.store.Save(func(st *storage.State) {
			st.Data["automation"] = degradeSwitchAuto(t).ToMap()
			st.Data["reachability"] = map[string]any{"mode": "off"}
			st.Data["routing_mode"] = "blocked"
			st.Data["xray_routes"] = map[string]any{"other.example": "direct"}
			st.Data["routing_profiles"] = map[string]any{"p": map[string]any{"rules": rules}}
			st.Data["routing_active"] = "p"
		}); err != nil {
			t.Fatal(err)
		}
		st, _ := s.store.Load()
		in, err := s.buildRoutingInput(st, initialRouting(st))
		if err != nil {
			t.Fatal(err)
		}
		if in.ProfileOrdered {
			t.Fatalf("%s policy-free static profile was forced ordered", order)
		}
		if got := firstRoutePath(in.ProfileRoutes, "public.example.org"); got != want {
			t.Fatalf("%s buildRoutingInput first=%q want %s routes=%+v", order, got, want, in.ProfileRoutes)
		}
		in.Port = 10810
		in.Server = config.Server{Name: "test", Outbound: map[string]any{"protocol": "vless"}}
		built, err := config.BuildConfig(*in)
		if err != nil {
			t.Fatal(err)
		}
		gotEngine := ""
		for _, r := range built.Config["routing"].(map[string]any)["rules"].([]map[string]any) {
			raw, _ := json.Marshal(r)
			if containsString(string(raw), "public.example.org") || containsString(string(raw), "domain:example.org") || containsString(string(raw), `"example.org"`) {
				gotEngine, _ = r["outboundTag"].(string)
				if containsString(string(raw), "domain:example.org") || containsString(string(raw), "public.example.org") {
					break
				}
			}
		}
		if gotEngine != want {
			t.Fatalf("%s engine first matching=%q want %s", order, gotEngine, want)
		}
	}
}

func TestPOL92ExplainReportsFallbackDisabledSkip(t *testing.T) {
	auto, err := degradeSwitchAuto(t).ApplyPatch(map[string]any{"overrides": map[string]any{"fallback": false}})
	if err != nil {
		t.Fatal(err)
	}
	s, a, _ := policySession(t, policyOpts{
		auto:  auto,
		reach: map[string]any{"mode": "all_captured", "active_checks": "off", "persist": false},
		profile: policyProfile(nil, map[string]any{
			"domains": []any{"fallback.example"}, "path": "auto",
			"policy": map[string]any{"strategies": []any{"zapret", "vpn"}},
		}),
	})
	_ = a
	out, perr := s.dispatch("reachability.explain", map[string]any{"host": "fallback.example", "port": json.Number("443"), "transport": "tcp"})
	if perr != nil {
		t.Fatal(perr)
	}
	view, _ := out["effective_policy"].(map[string]any)
	if skippedReason(view, "vpn") != "fallback_disabled" {
		t.Fatalf("explain missing fallback_disabled skip: %v", out)
	}
	if out["route"] != "" || out["reason"] != "policy_exhausted" {
		t.Fatalf("fallback=false explain decision = %v", out)
	}
}

func TestPOL93ExternalZapretFallbackHonoredByPolicy(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ext := &fakeDPI{observed: "running"}
	s.wireRoutingModules(ext)
	if _, err := s.store.Save(func(st *storage.State) {
		st.Data["automation"] = degradeSwitchAuto(t).ToMap()
		st.Data["reachability"] = map[string]any{"mode": "all_captured", "active_checks": "off", "persist": false}
		st.Data["routing_profiles"] = map[string]any{"p": map[string]any{"rules": []any{
			map[string]any{
				"domains": []any{"zap.example"}, "path": "auto",
				"policy": map[string]any{"strategies": []any{"zapret", "vpn"}},
			},
		}}}
		st.Data["routing_active"] = "p"
	}); err != nil {
		t.Fatal(err)
	}
	if !s.servicesForPlan().Zapret {
		t.Fatal("external real zapret not reported ready")
	}
	clk := newFakeQualityClock(time.Unix(degradeBaseUnix, 0).UTC())
	a := buildPolicySession(t, s, clk, nil)
	defer a.Retire()
	if p, _, _ := a.PlanFlow(1, "zap.example:443", false); p != "direct" {
		t.Fatalf("zapret+vpn policy did not choose direct with external zapret: %q", p)
	}
	ext.mu.Lock()
	ext.observed = "stopped"
	ext.mu.Unlock()
	if s.servicesForPlan().Zapret {
		t.Fatal("stopped external zapret reported ready")
	}
	if p, _, _ := a.PlanFlow(2, "zap.example:443", false); p != "proxy" {
		t.Fatalf("stopped external zapret did not fall back to vpn: %q", p)
	}
	out, perr := s.dispatch("reachability.explain", map[string]any{"host": "zap.example", "port": json.Number("443"), "transport": "tcp"})
	if perr != nil {
		t.Fatal(perr)
	}
	view, _ := out["effective_policy"].(map[string]any)
	if skippedReason(view, "zapret") != "module_unavailable" {
		t.Fatalf("stopped external zapret skip reason missing: %v", out)
	}
}

func TestPOL94ManagedTGWSReadinessReflectedInExplain(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s.wireRoutingModules(nil)
	ad := tgwsproxy.New(nil, nil)
	ad.SetDetectOverride("managed")
	work := t.TempDir()
	ad.SetWorkDir(work)
	var dials atomic.Int64
	ad.SetDialSeam(func(network, addr string) (net.Conn, error) {
		dials.Add(1)
		return nil, errors.New("no readiness socket expected")
	})
	s.moduleRT.Register(ad)
	stRun := s.moduleRT.state(tgwsproxy.ID)
	stRun.observed = ModRTRunning
	stRun.proc = &modulehost.Process{}
	stRun.workDir = work
	if _, err := s.store.Save(func(st *storage.State) {
		st.Data["automation"] = degradeSwitchAuto(t).ToMap()
		st.Data["reachability"] = map[string]any{"mode": "all_captured", "active_checks": "off", "persist": false}
		st.Data["routing_profiles"] = map[string]any{"p": map[string]any{"rules": []any{
			map[string]any{
				"service": "telegram", "path": "tgws",
				"policy": map[string]any{"strategies": []any{"tgws", "vpn"}},
			},
		}}}
		st.Data["routing_active"] = "p"
	}); err != nil {
		t.Fatal(err)
	}
	clk := newFakeQualityClock(time.Unix(degradeBaseUnix, 0).UTC())
	a := buildPolicySession(t, s, clk, nil)
	defer a.Retire()
	_ = a
	checkReason := func(want string) {
		t.Helper()
		out, perr := s.dispatch("reachability.explain", map[string]any{"host": "telegram.org", "port": json.Number("443"), "transport": "tcp"})
		if perr != nil {
			t.Fatal(perr)
		}
		view, _ := out["effective_policy"].(map[string]any)
		if got := skippedReason(view, "tgws"); got != want {
			t.Fatalf("tgws skip reason=%q want %q out=%v", got, want, out)
		}
	}
	checkReason("tgws_module_unavailable") // no ready file
	if dials.Load() != 0 {
		t.Fatalf("policy explain opened TGWS socket: %d", dials.Load())
	}
	if err := os.WriteFile(filepath.Join(work, "ready"), []byte("ok\n"), 0600); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	port := ln.Addr().(*net.TCPAddr).Port
	ad.SetSettings(map[string]any{"host": "127.0.0.1", "port": port})
	checkReason("tgws_module_unavailable") // endpoint mismatch
	if _, err := s.store.Save(func(state *storage.State) { state.Data["tgws_port"] = port }); err != nil {
		t.Fatal(err)
	}
	checkReason("tgws_client_scoped") // ready + endpoint matched
	if dials.Load() != 0 {
		t.Fatalf("policy explain opened TGWS readiness socket: %d", dials.Load())
	}
}
