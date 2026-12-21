package daemon

import (
	"reflect"
	"testing"

	"github.com/Blazeeers/bypass-manager/internal/domain/automation"
	domainreach "github.com/Blazeeers/bypass-manager/internal/domain/reachability"
	"github.com/Blazeeers/bypass-manager/internal/storage"
)

// adaptivePlanRules — профиль с явными правилами всех исходов и adaptive-
// правилом, чтобы сессия создавалась в режиме profiles.
var adaptivePlanRules = []any{
	map[string]any{"path": "auto", "game_port": 10830},
	map[string]any{"path": "vpn", "domains": []any{"forced.example"}},
	map[string]any{"path": "block", "domains": []any{"blocked.example"}},
	map[string]any{"path": "direct", "domains": []any{"linedirect.example"}},
}

func adaptivePlanReachability() map[string]any {
	return map[string]any{"mode": "profiles", "active_checks": "off", "persist": false}
}

// adaptivePlanAuto — automatic с overrides; passive=false нужен, чтобы явные
// правила профиля побеждали в Route (иначе решает координатор).
func adaptivePlanAuto(t *testing.T, overrides map[string]any) automation.Settings {
	t.Helper()
	auto, err := automation.Defaults().ApplyPatch(map[string]any{"overrides": overrides})
	if err != nil {
		t.Fatal(err)
	}
	return auto
}

// TestAdaptivePlanNotReady — до Ready/Arm (relay ещё не смонтирован) Plan
// отклоняет назначение с reason=not_ready, пустым primary и пустым allowed.
func TestAdaptivePlanNotReady(t *testing.T) {
	var nilSession *AdaptiveSession
	if primary, allowed, reason := nilSession.Plan("unknown.example:443", false); primary != "" || len(allowed) != 0 || reason != "not_ready" {
		t.Fatalf("nil-сессия: primary=%q allowed=%v reason=%q, хотим not_ready", primary, allowed, reason)
	}
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	st, err := s.store.Save(func(st *storage.State) {
		st.Data["reachability"] = map[string]any{"mode": "all_captured", "active_checks": "off", "persist": false}
	})
	if err != nil {
		t.Fatal(err)
	}
	in, err := s.buildRoutingInput(st, initialRouting(st))
	if err != nil {
		t.Fatal(err)
	}
	a := s.newAdaptive(st, "A", in)
	if a == nil {
		t.Fatal("сессия не создана")
	}
	if primary, allowed, reason := a.Plan("unknown.example:443", false); primary != "" || len(allowed) != 0 || reason != "not_ready" {
		t.Fatalf("до Ready: primary=%q allowed=%v reason=%q, хотим not_ready", primary, allowed, reason)
	}
	a.Ready()
	if primary, _, reason := a.Plan("unknown.example:443", false); primary == "" || reason == "not_ready" {
		t.Fatalf("после Ready: primary=%q reason=%q, хотим маршрут", primary, reason)
	}
	a.Retire()
	if primary, allowed, reason := a.Plan("unknown.example:443", false); primary != "" || len(allowed) != 0 || reason != "not_ready" {
		t.Fatalf("после Retire: primary=%q allowed=%v reason=%q, хотим not_ready", primary, allowed, reason)
	}
}

// TestAdaptivePlanFallbackOn — automatic (effective fallback=true): при
// primary=direct allowed=[direct proxy]; при primary=proxy резерва direct
// нет (только [proxy]); block отклоняется.
func TestAdaptivePlanFallbackOn(t *testing.T) {
	auto := automation.Defaults()
	_, a := adaptiveServer(t, auto.ToMap(), adaptivePlanReachability(), adaptivePlanRules)
	if !effectiveBool(a.effective, automation.SwitchFallback) {
		t.Fatalf("effective fallback = %v, хотим true", a.effective[automation.SwitchFallback])
	}
	primary, allowed, reason := a.Plan("unknown.example:443", false)
	if primary != "direct" || !reflect.DeepEqual(allowed, []string{"direct", "proxy"}) {
		t.Fatalf("fallback on: primary=%q allowed=%v reason=%q, хотим direct [direct proxy]", primary, allowed, reason)
	}
	if reason != domainreach.ReasonInsufficientEvidence {
		t.Errorf("reason = %q, хотим %q из Decide", reason, domainreach.ReasonInsufficientEvidence)
	}

	// Явные правила профиля (passive=false): proxy получает только [proxy]
	// несмотря на fallback=true; block отклоняется; правило direct — резерв.
	forced := adaptivePlanAuto(t, map[string]any{"passive": false})
	if !effectiveBool(forced.Effective(), automation.SwitchFallback) {
		t.Fatal("fallback должен остаться true")
	}
	_, b := adaptiveServer(t, forced.ToMap(), adaptivePlanReachability(), adaptivePlanRules)
	primary, allowed, reason = b.Plan("forced.example:443", false)
	if primary != "proxy" || !reflect.DeepEqual(allowed, []string{"proxy"}) {
		t.Fatalf("правило proxy: primary=%q allowed=%v reason=%q, хотим proxy [proxy]", primary, allowed, reason)
	}
	if reason != domainreach.ReasonPolicyForced {
		t.Errorf("reason правила = %q, хотим %q", reason, domainreach.ReasonPolicyForced)
	}
	primary, allowed, reason = b.Plan("blocked.example:443", false)
	if primary != "" || len(allowed) != 0 || reason != "blocked" {
		t.Fatalf("block: primary=%q allowed=%v reason=%q, хотим отказ blocked", primary, allowed, reason)
	}
	primary, allowed, reason = b.Plan("linedirect.example:443", false)
	if primary != "direct" || !reflect.DeepEqual(allowed, []string{"direct", "proxy"}) {
		t.Fatalf("правило direct: primary=%q allowed=%v reason=%q, хотим direct [direct proxy]", primary, allowed, reason)
	}
	if reason != domainreach.ReasonPolicyForced {
		t.Errorf("reason правила direct = %q, хотим %q", reason, domainreach.ReasonPolicyForced)
	}
}

// TestAdaptivePlanFallbackOff — fallback выключен (override или preset
// manual): allowed для direct — только [direct], proxy не резервируется.
func TestAdaptivePlanFallbackOff(t *testing.T) {
	base := automation.Defaults()
	auto, err := base.ApplyPatch(map[string]any{"overrides": map[string]any{"fallback": false}})
	if err != nil {
		t.Fatal(err)
	}
	_, a := adaptiveServer(t, auto.ToMap(), adaptivePlanReachability(), adaptivePlanRules)
	if effectiveBool(a.effective, automation.SwitchFallback) {
		t.Fatalf("effective fallback = %v, хотим false", a.effective[automation.SwitchFallback])
	}
	primary, allowed, _ := a.Plan("unknown.example:443", false)
	if primary != "direct" || !reflect.DeepEqual(allowed, []string{"direct"}) {
		t.Fatalf("fallback off: primary=%q allowed=%v, хотим direct [direct]", primary, allowed)
	}

	manual := automation.Defaults()
	manual.Preset = automation.PresetManual
	if err := manual.Validate(); err != nil {
		t.Fatal(err)
	}
	_, b := adaptiveServer(t, manual.ToMap(), adaptivePlanReachability(), adaptivePlanRules)
	if effectiveBool(b.effective, automation.SwitchFallback) {
		t.Fatalf("manual: effective fallback = %v, хотим false", b.effective[automation.SwitchFallback])
	}
	primary, allowed, reason := b.Plan("unknown.example:443", false)
	if primary != "direct" || !reflect.DeepEqual(allowed, []string{"direct"}) {
		t.Fatalf("manual default_path: primary=%q allowed=%v reason=%q, хотим direct [direct]", primary, allowed, reason)
	}
	if reason != reasonDefaultPath {
		t.Errorf("reason default_path = %q, хотим %q", reason, reasonDefaultPath)
	}
}

// TestAdaptivePlanVPNOnlyNoDirect — политика запрещает direct (VPN-only:
// settings.Mode=="all" || TunEnabled): явное правило direct отклоняется как
// direct_forbidden, авто-выбор уходит в proxy, direct не попадает в allowed.
func TestAdaptivePlanVPNOnlyNoDirect(t *testing.T) {
	// Явное правило direct (passive=false) не пробивает запрет direct.
	forced := adaptivePlanAuto(t, map[string]any{"passive": false})
	_, a := adaptiveServer(t, forced.ToMap(), adaptivePlanReachability(), adaptivePlanRules)
	a.policy.DirectAllowed = false
	primary, allowed, reason := a.Plan("linedirect.example:443", false)
	if primary != "" || len(allowed) != 0 || reason != "direct_forbidden" {
		t.Fatalf("правило direct при VPN-only: primary=%q allowed=%v reason=%q, хотим отказ direct_forbidden", primary, allowed, reason)
	}
	primary, allowed, _ = a.Plan("forced.example:443", false)
	if primary != "proxy" || !reflect.DeepEqual(allowed, []string{"proxy"}) {
		t.Fatalf("правило proxy при VPN-only: primary=%q allowed=%v, хотим proxy [proxy]", primary, allowed)
	}

	// automatic (passive=true, unknown=auto) при VPN-only: Decide уходит в
	// proxy, direct не попадает в allowed даже при fallback=true.
	auto := automation.Defaults()
	_, b := adaptiveServer(t, auto.ToMap(), adaptivePlanReachability(), adaptivePlanRules)
	b.policy.DirectAllowed = false
	primary, allowed, _ = b.Plan("unknown.example:443", false)
	if primary != "proxy" || !reflect.DeepEqual(allowed, []string{"proxy"}) {
		t.Fatalf("auto при VPN-only: primary=%q allowed=%v, хотим proxy [proxy]", primary, allowed)
	}
	for _, p := range allowed {
		if p == "direct" {
			t.Fatalf("direct попал в allowed при VPN-only: %v", allowed)
		}
	}
}

// TestAdaptivePlanNoSessionVPNOnly — при VPN-only (routing_mode=all или
// tun_enabled) newAdaptive сессию не создаёт: Plan до неё не доходит.
func TestAdaptivePlanNoSessionVPNOnly(t *testing.T) {
	for name, data := range map[string]map[string]any{
		"mode=all": {"routing_mode": "all"},
		"tun":      {"tun_enabled": true},
	} {
		t.Run(name, func(t *testing.T) {
			s, err := NewServer(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			st, err := s.store.Save(func(st *storage.State) {
				for k, v := range data {
					st.Data[k] = v
				}
				st.Data["reachability"] = map[string]any{"mode": "all_captured", "active_checks": "off", "persist": false}
			})
			if err != nil {
				t.Fatal(err)
			}
			in, err := s.buildRoutingInput(st, initialRouting(st))
			if err != nil {
				t.Fatal(err)
			}
			if a := s.newAdaptive(st, "A", in); a != nil {
				t.Fatalf("VPN-only сессия создана: %+v", a)
			}
		})
	}
}

// TestAdaptivePlanReservedPort — зарезервированные порты (основной вход,
// приватные выходы, сам relay) отклоняются как reserved_port.
func TestAdaptivePlanReservedPort(t *testing.T) {
	auto := automation.Defaults()
	_, a := adaptiveServer(t, auto.ToMap(), adaptivePlanReachability(), adaptivePlanRules)
	a.Arm(map[int]bool{10810: true, 10811: true, 10812: true, 40001: true})
	for _, target := range []string{"127.0.0.1:10810", "example.com:10811", "example.com:40001"} {
		primary, allowed, reason := a.Plan(target, false)
		if primary != "" || len(allowed) != 0 || reason != "reserved_port" {
			t.Fatalf("%s: primary=%q allowed=%v reason=%q, хотим reserved_port", target, primary, allowed, reason)
		}
	}
	if primary, allowed, _ := a.Plan("unknown.example:443", false); primary != "direct" || !reflect.DeepEqual(allowed, []string{"direct", "proxy"}) {
		t.Fatalf("обычный порт: primary=%q allowed=%v", primary, allowed)
	}
}
