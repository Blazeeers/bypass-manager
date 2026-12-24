package daemon

import (
	"encoding/json"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/domain/config"
	domainreach "github.com/Blazeeers/bypass-manager/internal/domain/reachability"
	"github.com/Blazeeers/bypass-manager/internal/domain/routing"
	"github.com/Blazeeers/bypass-manager/internal/storage"
)

func TestPOL162MixedPolicyExplicitRawProxyRegression31(t *testing.T) {
	for _, mode := range []string{"off", "all_captured"} {
		t.Run(mode, func(t *testing.T) {
			s, err := NewServer(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			reach := map[string]any{"mode": "off"}
			if mode == "all_captured" {
				reach = map[string]any{"mode": "all_captured", "active_checks": "off", "persist": false}
			}
			if _, err := s.store.Save(func(st *storage.State) {
				st.Data["automation"] = degradeSwitchAuto(t).ToMap()
				st.Data["reachability"] = reach
				st.Data["xray_routes"] = map[string]any{"example.org": "proxy"}
				st.Data["routing_profiles"] = map[string]any{"p": map[string]any{
					"policy": map[string]any{"strategies": []any{"vpn", "direct"}},
					"rules":  []any{autoRule("bank.example.org")},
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
			var bank, rawParent *config.ProfileRoute
			for i := range in.ProfileRoutes {
				r := &in.ProfileRoutes[i]
				if r.Target == "bank.example.org" && !r.Raw {
					bank = r
				}
				if r.Target == "example.org" && r.Raw {
					rawParent = r
				}
			}
			if bank == nil || rawParent == nil {
				t.Fatalf("missing routes bank=%v raw=%v routes=%+v", bank, rawParent, in.ProfileRoutes)
			}
			if bank.Path != "proxy" || !bank.RequiresVPN || bank.FallbackDirect {
				t.Fatalf("mixed-policy child=%+v want proxy RequiresVPN without FallbackDirect", *bank)
			}
			if rawParent.FallbackDirect || rawParent.RequiresVPN {
				t.Fatalf("explicit parent inherited fallback/VPN widening=%+v", *rawParent)
			}
			if mode == "all_captured" {
				if got := firstRoutePath(in.ProfileRoutes, "bank.example.org"); got != "proxy" {
					t.Fatalf("mixed-policy expected child first route proxy, got %q routes=%+v", got, in.ProfileRoutes)
				}
				clk := newFakeQualityClock(time.Unix(degradeBaseUnix, 0).UTC())
				a := buildPolicySession(t, s, clk, nil)
				a.SetMainOutboundDirect(true)
				defer a.Retire()
				p, allowed, _ := a.PlanFlow(1, "bank.example.org:443", false)
				if p != "" || len(allowed) != 0 {
					t.Fatalf("mixed-policy direct-only PlanFlow=%q/%v want empty", p, allowed)
				}
				if a.UpstreamAuthorizedAttempt(1, "bank.example.org:443", "direct", false) {
					t.Fatal("mixed-policy direct-only authorized direct fallback")
				}
				if a.UpstreamAuthorizedAttempt(1, "bank.example.org:443", "proxy", false) {
					t.Fatal("mixed-policy direct-only authorized proxy fallback")
				}
				out, perr := s.dispatch("reachability.explain", map[string]any{
					"host": "bank.example.org", "port": json.Number("443"), "transport": "tcp",
				})
				if perr != nil {
					t.Fatal(perr)
				}
				if out["route"] == "direct" {
					t.Fatalf("mixed-policy direct-only explain selected direct: %v", out)
				}
				if got, _ := out["allowed"].([]string); len(got) != 0 {
					t.Fatalf("mixed-policy direct-only explain allowed=%v want empty", got)
				}
			}
		})
	}
}

func TestPOL164CatalogSyncPinRaceRegression31(t *testing.T) {
	clk := newFakeQualityClock(time.Unix(degradeBaseUnix, 0).UTC())
	s, a, _ := policySession(t, policyOpts{
		qualityClock: clk,
		reach:        map[string]any{"mode": "all_captured", "active_checks": "off", "persist": false},
		nodes: []any{
			map[string]any{"id": "A", "name": "A", "endpoint": "127.0.0.1:1"},
			map[string]any{"id": "B", "name": "B", "endpoint": "external:alias-b", "protocols": []any{"tcp", "udp"}, "udp": true},
		},
		profile: policyProfile(map[string]any{"strategies": []any{"node:B", "vpn"}}, autoRule("race.example")),
		exits:   []AlternateExit{{ID: "B", Alias: "alias-b", Tag: "alt-b", Protocols: []string{"tcp", "udp"}}},
	})
	nodes := []any{
		map[string]any{"id": "A", "name": "A", "endpoint": "127.0.0.1:1"},
		map[string]any{"id": "B", "name": "B", "endpoint": "external:alias-b", "protocols": []any{"tcp", "udp"}, "udp": true},
	}
	key, err := a.key("race.example:443", false)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 80; i++ {
			saved, err := s.store.Save(func(st *storage.State) {
				st.Data["catalog"] = map[string]any{"rev": i + 2, "nodes": nodes}
				if i%2 == 0 {
					st.Data["selection_mode"] = "manual"
					st.Data["active_node"] = "A"
				} else {
					st.Data["selection_mode"] = "auto"
					delete(st.Data, "active_node")
				}
			})
			if err != nil {
				break
			}
			a.syncCatalog(saved)
		}
		close(done)
	}()
	for {
		select {
		case <-done:
			wg.Wait()
			return
		default:
		}
		a.PlanFlow(1, "race.example:443", false)
		a.UpstreamAuthorized("alt-b", false)
		a.nodeAlternatesAllowed()
		a.mayCompare()
		_ = a.probePathAllowed(key, domainreach.PathProxy)
		_ = a.qualityBlockedBy(clk.now())
	}
}

func TestPOL164UninstalledCandidateNotDormantRegression31(t *testing.T) {
	clk := newFakeQualityClock(time.Unix(degradeBaseUnix, 0).UTC())
	s, a, _ := policySession(t, policyOpts{
		qualityClock: clk,
		reach:        map[string]any{"mode": "all_captured", "active_checks": "off", "persist": false},
		nodes: []any{
			map[string]any{"id": "A", "name": "A", "endpoint": "127.0.0.1:1"},
		},
		profile: policyProfile(map[string]any{"strategies": []any{"node:B", "vpn"}}, autoRule("dormant.example")),
	})
	patchCatalogNodesRegression30(t, s, []any{
		map[string]any{"id": "A", "name": "A", "endpoint": "127.0.0.1:1"},
		map[string]any{"id": "B", "name": "B", "endpoint": "external:alias-b", "protocols": []any{"tcp", "udp"}},
	})
	x, ok := alternateExitByIDRegression30(a, "B")
	if !ok || x.Tag != "" {
		t.Fatalf("uninstalled candidate=%+v ok=%v want empty tag", x, ok)
	}
	patchCatalogNodesRegression30(t, s, []any{
		map[string]any{"id": "A", "name": "A", "endpoint": "127.0.0.1:1"},
	})
	if _, ok := alternateExitByIDRegression30(a, "B"); ok {
		t.Fatal("removed uninstalled candidate remained active")
	}
	a.alt.mu.Lock()
	_, dormant := a.alt.dormant["B"]
	a.alt.mu.Unlock()
	if dormant {
		t.Fatal("empty-tag uninstalled candidate retained as dormant")
	}
}

func TestPOL165RoutingFingerprintTracksRawBlockedRegression31(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	auto := degradeSwitchAuto(t)
	if _, err := s.store.Save(func(st *storage.State) {
		st.Data["automation"] = auto.ToMap()
		st.Data["reachability"] = map[string]any{"mode": "all_captured", "active_checks": "off", "persist": false}
		st.Data["xray_routes"] = map[string]any{"child.example.org": "direct"}
		st.Data["routing_profiles"] = map[string]any{"p": map[string]any{
			"policy": map[string]any{"strategies": []any{"vpn", "direct"}},
			"rules": []any{map[string]any{
				"domains": []any{"example.org"}, "path": "auto",
				"policy": map[string]any{"strategies": []any{"vpn", "direct"}},
			}},
		}}
		st.Data["routing_active"] = "p"
	}); err != nil {
		t.Fatal(err)
	}
	st, _ := s.store.Load()
	keyBefore := s.routingSettingsKey(st)
	inBefore, err := s.buildRoutingInput(st, initialRouting(st))
	if err != nil {
		t.Fatal(err)
	}
	if got := firstRoutePath(inBefore.ProfileRoutes, "child.example.org"); got != "direct" {
		t.Fatalf("fallback-enabled child route=%q want direct routes=%+v", got, inBefore.ProfileRoutes)
	}
	if _, perr := patchSettings(t, s, "pol165-fallback-off", st.Revision, map[string]any{
		"automation": map[string]any{"overrides": map[string]any{"ask_before_switch": false, "fallback": false}},
	}); perr != nil {
		t.Fatal(perr)
	}
	stAfter, _ := s.store.Load()
	keyAfter := s.routingSettingsKey(stAfter)
	if keyAfter == keyBefore {
		t.Fatal("disabling fallback did not change routing fingerprint")
	}
	inAfter, err := s.buildRoutingInput(stAfter, initialRouting(stAfter))
	if err != nil {
		t.Fatal(err)
	}
	if got := firstRoutePath(inAfter.ProfileRoutes, "child.example.org"); got == "direct" {
		t.Fatalf("fallback-disabled child route kept direct: %+v", inAfter.ProfileRoutes)
	}
	blockedFound := false
	for _, r := range inAfter.ProfileRoutes {
		if r.Target == "child.example.org" && r.Raw && r.RawBlocked {
			blockedFound = true
		}
	}
	if !blockedFound {
		t.Fatalf("child raw route did not become RawBlocked: %+v", inAfter.ProfileRoutes)
	}
	clk := newFakeQualityClock(time.Unix(degradeBaseUnix, 0).UTC())
	a := buildPolicySession(t, s, clk, nil)
	defer a.Retire()
	if p, _, _ := a.PlanFlow(1, "child.example.org:443", false); p == "direct" {
		t.Fatal("live policy session kept selecting direct for RawBlocked child")
	}

	// An unrelated automation patch must leave the fingerprint stable.
	beforeNeutral := s.routingSettingsKey(stAfter)
	if _, perr := patchSettings(t, s, "pol165-neutral", stAfter.Revision, map[string]any{
		"automation": map[string]any{"pool": map[string]any{"allow": []any{"node-1"}, "max_ready": 3}},
	}); perr != nil {
		t.Fatal(perr)
	}
	stNeutral, _ := s.store.Load()
	if got := s.routingSettingsKey(stNeutral); got != beforeNeutral {
		t.Fatal("unrelated automation patch changed routing fingerprint")
	}
}

func TestPOL166NamedVPNHealthAndProbePermissionsRegression31(t *testing.T) {
	var youtubeDomains []any
	for _, d := range config.CatalogDomains("youtube") {
		d = strings.TrimPrefix(d, "domain:")
		if strings.Contains(d, ":") {
			continue
		}
		youtubeDomains = append(youtubeDomains, d)
	}
	for _, raw := range []bool{false, true} {
		for _, bDirect := range []bool{false, true} {
			name := "fixed-rule"
			if raw {
				name = "raw-route"
			}
			if bDirect {
				name += "/B-direct"
			} else {
				name += "/B-vpn"
			}
			t.Run(name, func(t *testing.T) {
				s, err := NewServer(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				profileRules := []any{}
				xrayRoutes := map[string]any{}
				if raw {
					xrayRoutes["youtube.com"] = map[string]any{"route": "proxy", "server": "B"}
				} else {
					profileRules = append(profileRules, map[string]any{
						"domains": youtubeDomains, "path": "vpn", "server": "B",
					})
				}
				if _, err := s.store.Save(func(st *storage.State) {
					st.Data["automation"] = degradeSwitchAuto(t).ToMap()
					st.Data["reachability"] = map[string]any{"mode": "all_captured", "active_checks": "off", "persist": false}
					st.Data["routing_profiles"] = map[string]any{"p": map[string]any{"rules": profileRules}}
					st.Data["routing_active"] = "p"
					if len(xrayRoutes) > 0 {
						st.Data["xray_routes"] = xrayRoutes
					}
				}); err != nil {
					t.Fatal(err)
				}
				st, _ := s.store.Load()
				s.publishExecutorOutboundCapabilities(true, map[string]bool{"B": bDirect})
				in, err := s.buildRoutingInput(st, initialRouting(st))
				if err != nil {
					t.Fatal(err)
				}
				a := s.newAdaptive(st, "A", in)
				if a == nil {
					t.Fatal("adaptive session not created")
				}
				defer a.Retire()
				a.Ready()
				hp := s.newHealthProbePolicy(st, routing.SettingsFrom(st.Data), false)
				wantProxy := !bDirect
				if got := hp.routeAllowed("youtube.com", true); got != wantProxy {
					t.Fatalf("health routeAllowed proxy=%v want %v", got, wantProxy)
				}
				if got := hp.routeAllowedMainOnly("youtube.com", true); got {
					t.Fatal("main-only audit permission allowed named VPN on direct-only main")
				}
				if !raw {
					env := s.healthEnvForState(st)
					if got := env.ProbeProxyAllowed["youtube"]; got != wantProxy {
						t.Fatalf("health env youtube ProxyAllowed=%v want %v", got, wantProxy)
					}
				}
				key, kerr := a.key("youtube.com:443", false)
				if kerr != nil {
					t.Fatal(kerr)
				}
				if got := a.probePathAllowed(key, domainreach.PathProxy); got != wantProxy {
					t.Fatalf("adaptive probePathAllowed proxy=%v want %v", got, wantProxy)
				}
				if a.probeAddrsAllowed("youtube.com", []netip.Addr{netip.MustParseAddr("203.0.114.10")}, domainreach.PathProxy) {
					t.Fatal("private adaptive CheckPinned allowed proxy on direct-only main")
				}
				out, perr := s.dispatch("reachability.explain", map[string]any{
					"host": "youtube.com", "port": json.Number("443"), "transport": "tcp",
				})
				if perr != nil {
					t.Fatal(perr)
				}
				if wantProxy && out["route"] != "proxy" {
					t.Fatalf("explain real named VPN route=%v want proxy out=%v", out["route"], out)
				}
				if !wantProxy && out["route"] == "proxy" {
					t.Fatalf("explain direct-only named VPN kept proxy out=%v", out)
				}
			})
		}
	}
}
