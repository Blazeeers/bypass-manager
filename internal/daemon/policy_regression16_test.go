package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/domain/automation"
	"github.com/Blazeeers/bypass-manager/internal/domain/config"
	"github.com/Blazeeers/bypass-manager/internal/storage"
)

func TestPOL116CompatibleRawProxyProtectedChildrenRegression16(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.store.Save(func(st *storage.State) {
		st.Data["automation"] = degradeSwitchAuto(t).ToMap()
		st.Data["reachability"] = map[string]any{"mode": "off"}
		st.Data["routing_mode"] = "blocked"
		st.Data["xray_routes"] = map[string]any{
			"speed.cloudflare.com": "proxy",
			"api.telegram.org":     "proxy",
		}
		st.Data["routing_profiles"] = map[string]any{"p": map[string]any{
			"policy": map[string]any{"strategies": []any{"direct", "vpn"}},
			"rules":  []any{autoRule("cloudflare.com", "telegram.org")},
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
	in.Port = 10810
	in.Server = config.Server{Name: "test", Outbound: map[string]any{"protocol": "vless"}}
	built, err := config.BuildConfig(*in)
	if err != nil {
		t.Fatal(err)
	}
	for _, host := range []string{"speed.cloudflare.com", "api.telegram.org"} {
		if got := builtFirstRuleOutbound(t, built.Config, host); got != "proxy" {
			t.Fatalf("engine %s first outbound=%q want proxy rules=%+v", host, got, built.Config["routing"])
		}
		out, perr := s.dispatch("reachability.explain", map[string]any{"host": host, "port": json.Number("443"), "transport": "tcp"})
		if perr != nil {
			t.Fatal(perr)
		}
		if out["route"] != "proxy" {
			t.Fatalf("explain %s route=%v want proxy out=%v", host, out["route"], out)
		}
	}
	for _, host := range []string{"mail.cloudflare.com", "sibling.telegram.org"} {
		if got := builtFirstRuleOutbound(t, built.Config, host); got != "direct" {
			t.Fatalf("engine sibling %s first outbound=%q want direct", host, got)
		}
	}
}

func TestPOL120RelayRevokesFallbackAndNodeGateRegression16(t *testing.T) {
	t.Run("fallback-false", func(t *testing.T) {
		clk := newFakeQualityClock(time.Unix(degradeBaseUnix, 0).UTC())
		_, a, _ := policySession(t, policyOpts{
			qualityClock: clk,
			reach:        map[string]any{"mode": "all_captured", "active_checks": "off", "persist": false},
			profile: policyProfile(map[string]any{"strategies": []any{"vpn", "direct"}},
				autoRule("fallback-revoke.example")),
		})
		started := make(chan struct{})
		release := make(chan struct{})
		var once sync.Once
		var directDials atomic.Int64
		dial := func(ctx context.Context, network, addr string) (net.Conn, error) {
			switch addr {
			case "proxy-upstream":
				once.Do(func() { close(started) })
				select {
				case <-release:
				case <-ctx.Done():
					return nil, ctx.Err()
				}
				return nil, errors.New("proxy handshake failed")
			case "direct-upstream":
				directDials.Add(1)
				return nil, errors.New("fallback direct must not dial")
			default:
				return nil, errors.New("unexpected upstream")
			}
		}
		_, addr := newPolicyRelay(t, a, dial)
		done := make(chan error, 1)
		go func() {
			_, err := dialPolicySOCKSServer(t, addr, "fallback-revoke.example:443")
			done <- err
		}()
		select {
		case <-started:
		case <-time.After(3 * time.Second):
			t.Fatal("proxy handshake did not start")
		}
		st, _ := a.owner.store.Load()
		if _, perr := patchSettings(t, a.owner, "pol120-fallback-off", st.Revision, map[string]any{
			"automation": map[string]any{"overrides": map[string]any{"ask_before_switch": false, "fallback": false}},
		}); perr != nil {
			t.Fatal(perr)
		}
		close(release)
		select {
		case err := <-done:
			if err == nil {
				t.Fatal("expected failure when fallback revoked")
			}
		case <-time.After(4 * time.Second):
			t.Fatal("relay did not finish")
		}
		if directDials.Load() != 0 {
			t.Fatalf("revoked fallback direct dialed %d times", directDials.Load())
		}
	})

	t.Run("ask-before-switch-revokes-node", func(t *testing.T) {
		clk := newFakeQualityClock(time.Unix(degradeBaseUnix, 0).UTC())
		_, a, _ := policySession(t, policyOpts{
			qualityClock: clk,
			reach:        map[string]any{"mode": "all_captured", "active_checks": "off", "persist": false},
			profile: policyProfile(map[string]any{"strategies": []any{"vpn", "node:backup"}},
				autoRule("node-revoke.example")),
			exits: []AlternateExit{{ID: "backup", Tag: "alt-b", Protocols: []string{"tcp"}}},
		})
		started := make(chan struct{})
		release := make(chan struct{})
		var once sync.Once
		var altDials atomic.Int64
		dial := func(ctx context.Context, network, addr string) (net.Conn, error) {
			switch addr {
			case "proxy-upstream":
				once.Do(func() { close(started) })
				select {
				case <-release:
				case <-ctx.Done():
					return nil, ctx.Err()
				}
				return nil, errors.New("proxy handshake failed")
			case "alt-upstream":
				altDials.Add(1)
				return nil, errors.New("node backup must not dial")
			default:
				return nil, errors.New("unexpected upstream")
			}
		}
		_, addr := newPolicyRelay(t, a, dial)
		done := make(chan error, 1)
		go func() {
			_, err := dialPolicySOCKSServer(t, addr, "node-revoke.example:443")
			done <- err
		}()
		select {
		case <-started:
		case <-time.After(3 * time.Second):
			t.Fatal("proxy handshake did not start")
		}
		st, _ := a.owner.store.Load()
		if _, perr := patchSettings(t, a.owner, "pol120-ask-on", st.Revision, map[string]any{
			"automation": map[string]any{"overrides": map[string]any{"ask_before_switch": true}},
		}); perr != nil {
			t.Fatal(perr)
		}
		close(release)
		select {
		case err := <-done:
			if err == nil {
				t.Fatal("expected failure when node revoked")
			}
		case <-time.After(4 * time.Second):
			t.Fatal("relay did not finish")
		}
		if altDials.Load() != 0 {
			t.Fatalf("revoked node backup dialed %d times", altDials.Load())
		}
	})
}

func TestPOL121AuthorizationSkipDoesNotRecordFailureAndRestoresRegression16(t *testing.T) {
	clk := newFakeQualityClock(time.Unix(degradeBaseUnix, 0).UTC())
	_, a, _ := policySession(t, policyOpts{
		qualityClock: clk,
		reach:        map[string]any{"mode": "all_captured", "active_checks": "off", "persist": false},
		profile: policyProfile(map[string]any{
			"strategies": []any{"vpn", "node:backup"}, "failure_threshold": 1,
			"return": false,
		}, autoRule("skip-evidence.example")),
		exits: []AlternateExit{{ID: "backup", Tag: "alt-b", Protocols: []string{"tcp"}}},
	})
	started := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	var altDials atomic.Int64
	dial := func(ctx context.Context, network, addr string) (net.Conn, error) {
		switch addr {
		case "proxy-upstream":
			once.Do(func() { close(started) })
			select {
			case <-release:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			return nil, errors.New("proxy handshake failed")
		case "alt-upstream":
			altDials.Add(1)
			return (&net.Dialer{}).DialContext(ctx, network, addr)
		default:
			return nil, errors.New("unexpected upstream")
		}
	}
	srv, addr := newPolicyRelay(t, a, dial)
	_ = srv
	done := make(chan error, 1)
	go func() {
		_, err := dialPolicySOCKSServer(t, addr, "skip-evidence.example:443")
		done <- err
	}()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("proxy handshake did not start")
	}
	st, _ := a.owner.store.Load()
	if _, perr := patchSettings(t, a.owner, "pol121-remove-backup", st.Revision, map[string]any{
		"automation": map[string]any{"pool": map[string]any{"allow": []any{"A"}, "max_ready": 2},
			"overrides": map[string]any{"ask_before_switch": false}},
	}); perr != nil {
		t.Fatal(perr)
	}
	close(release)
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("expected failure on revoked attempt")
		}
	case <-time.After(4 * time.Second):
		t.Fatal("relay did not finish")
	}
	if altDials.Load() != 0 {
		t.Fatalf("revoked backup dialed %d times", altDials.Load())
	}
	a.policyMemo.mu.Lock()
	for _, stC := range a.policyMemo.entries {
		for tag, c := range stC.Candidates {
			if tag == "alt-b" && (c.Failures != 0 || c.Down) {
				a.policyMemo.mu.Unlock()
				t.Fatalf("authorization skip recorded failure evidence for backup: %+v", stC.Candidates)
			}
		}
	}
	a.policyMemo.mu.Unlock()
	st, _ = a.owner.store.Load()
	if _, perr := patchSettings(t, a.owner, "pol121-restore-backup", st.Revision, map[string]any{
		"automation": map[string]any{"pool": map[string]any{"allow": []any{}, "max_ready": 2},
			"overrides": map[string]any{"ask_before_switch": false}},
	}); perr != nil {
		t.Fatal(perr)
	}
	if p, allowed, _ := a.PlanFlow(10, "skip-evidence.example:443", false); p != "alt-b" || len(allowed) == 0 || allowed[0] != "alt-b" {
		t.Fatalf("restored backup not immediately eligible: %q %v", p, allowed)
	}
}

func TestPOL122ExplainSelectPathOffMatchesPlanDefaultPathRegression16(t *testing.T) {
	for _, tc := range []struct {
		path       automation.Path
		wantRoute  string
		wantReason string
	}{
		{automation.PathBlock, "", "blocked"},
		{automation.PathProxy, "proxy", reasonDefaultPath},
		{automation.PathDirect, "direct", reasonDefaultPath},
	} {
		t.Run(string(tc.path), func(t *testing.T) {
			auto, err := degradeSwitchAuto(t).ApplyPatch(map[string]any{
				"default_path": string(tc.path),
				"overrides": map[string]any{
					"ask_before_switch": false,
					"select_path":       false,
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			s, err := NewServer(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.store.Save(func(st *storage.State) {
				st.Data["automation"] = auto.ToMap()
				st.Data["reachability"] = map[string]any{"mode": "all_captured", "active_checks": "off", "persist": false}
				st.Data["routing_profiles"] = map[string]any{"p": map[string]any{
					"policy": map[string]any{"strategies": []any{"vpn"}},
					"rules":  []any{autoRule("select-off.example")},
				}}
				st.Data["routing_active"] = "p"
			}); err != nil {
				t.Fatal(err)
			}
			clk := newFakeQualityClock(time.Unix(degradeBaseUnix, 0).UTC())
			a := buildPolicySession(t, s, clk, nil)
			defer a.Retire()
			p, allowed, reason := a.PlanFlow(1, "select-off.example:443", false)
			if p != tc.wantRoute || reason != tc.wantReason {
				t.Fatalf("PlanFlow=%q/%v/%q want %q/%q", p, allowed, reason, tc.wantRoute, tc.wantReason)
			}
			out, perr := s.dispatch("reachability.explain", map[string]any{"host": "select-off.example", "port": json.Number("443"), "transport": "tcp"})
			if perr != nil {
				t.Fatal(perr)
			}
			if out["route"] != tc.wantRoute || out["reason"] != tc.wantReason {
				t.Fatalf("explain=%v/%v want %q/%q out=%v", out["route"], out["reason"], tc.wantRoute, tc.wantReason, out)
			}
			if out["effective_policy"] != nil || out["decision_source"] != "automation" {
				t.Fatalf("inactive policy reported effective: %v", out)
			}
			if tc.wantRoute == "direct" && len(allowed) == 0 {
				t.Fatalf("PlanFlow direct allowed empty")
			}
		})
	}
}
