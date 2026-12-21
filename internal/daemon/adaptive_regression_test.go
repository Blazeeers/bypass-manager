package daemon

import (
	"github.com/Blazeeers/bypass-manager/internal/domain/routing"
	"testing"
	"time"
)

func TestDSAutomatic(t *testing.T) {
	s, e := NewServer(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	if _, err := patchSettings(t, s, "auto", 0, map[string]any{"automation": map[string]any{"preset": "automatic"}}); err != nil {
		t.Fatal(err)
	}
	st, _ := s.store.Load()
	in, err := s.buildRoutingInput(st, initialRouting(st))
	if err != nil {
		t.Fatal(err)
	}
	if a := s.newAdaptive(st, "A", in); a == nil || !in.AdaptiveAll {
		t.Errorf("automatic accepted but reachability=%v AdaptiveAll=%v session=%v", routing.SettingsFrom(st.Data).Reachability.Mode, in.AdaptiveAll, a != nil)
	}
}
func TestDSIsolation(t *testing.T) {
	clk := newFakeQualityClock(time.Unix(degradeBaseUnix, 0).UTC())
	_, a := dsSession(t, clk)
	p, _, _ := a.Plan("match.example:27015", true)
	warmAndDegradeDirect(t, clk, a, directQualityKey(t, a, "cdn.example:443"))
	q, _, r := a.Plan("match.example:27015", true)
	if p != "direct" || p != q {
		t.Errorf("unrelated UDP %s -> %s (%s)", p, q, r)
	}
}
func TestRankIsolation(t *testing.T) {
	_, a, clk, _ := newRouterSession(t, routerOpts{auto: degradeSwitchAuto(t), reach: routerReachNoPrefer(), catalog: routerCatalog("A", "B"), engine: "A"})
	feedPathRates(t, clk, a, clk.now(), routerSlowRate, routerFastRate)
	for i := 0; i < 3; i++ {
		a.Plan("unknown.example:443", false)
	}
	for _, x := range []struct {
		dst  string
		udp  bool
		want string
	}{{"unknown.example:443", false, "proxy"}, {"other.example:443", false, "direct"}, {"unknown.example:80", false, "direct"}, {"unknown.example:443", true, "direct"}} {
		if got, _, _ := a.Plan(x.dst, x.udp); got != x.want {
			t.Errorf("%v got %s", x, got)
		}
	}
}
func TestDSForced(t *testing.T) {
	clk := newFakeQualityClock(time.Unix(degradeBaseUnix, 0).UTC())
	_, a := dsSession(t, clk)
	for h, w := range map[string]string{"blocked.example": "", "forced.example": "proxy"} {
		p, allowed, r := a.Plan(h+":443", false)
		if p != w || (w == "" && len(allowed) != 0) || (w != "" && (len(allowed) != 1 || allowed[0] != w)) {
			t.Errorf("%s matched %q got %q allowed=%v reason=%s", h, a.match(h, "", 0), p, allowed, r)
		}
	}
}
func TestDSLivePatch(t *testing.T) {
	clk := newFakeQualityClock(time.Unix(degradeBaseUnix, 0).UTC())
	s, a := dsSession(t, clk)
	st, _ := s.store.Load()

	if _, err := patchSettings(t, s, "off", st.Revision, map[string]any{"automation": map[string]any{"preset": "automatic", "overrides": map[string]any{"fallback": false}}}); err != nil {
		t.Fatal(err)
	}

	_, allowed, _ := a.Plan("foo.example:443", false)
	if len(allowed) != 1 || allowed[0] != "direct" {
		t.Errorf("fallback disabled but allowed=%v", allowed)
	}
}
func dsSession(t *testing.T, clk *fakeQualityClock) (*Server, *AdaptiveSession) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	_, e := patchSettings(t, s, "init", 0, map[string]any{"automation": map[string]any{"preset": "automatic", "overrides": map[string]any{"ask_before_switch": false}}, "reachability": map[string]any{"mode": "all_captured", "persist": false, "active_checks": "off"}, "routing_profiles": map[string]any{"p": map[string]any{"rules": adaptivePlanRules}}, "routing_active": "p"})
	if e != nil {
		t.Fatal(e)
	}
	st, _ := s.store.Load()
	in, err := s.buildRoutingInput(st, initialRouting(st))
	if err != nil {
		t.Fatal(err)
	}
	a := s.newAdaptive(st, "A", in)
	if a == nil {
		t.Fatal("nil")
	}
	a.clock = clk.now
	a.qualityNoLoop = true
	a.Ready()
	t.Cleanup(a.Retire)
	return s, a
}
