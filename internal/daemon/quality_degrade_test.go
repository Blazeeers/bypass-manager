package daemon

import (
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/domain/automation"
	"github.com/Blazeeers/bypass-manager/internal/domain/quality"
	"github.com/Blazeeers/bypass-manager/internal/kernel"
	"github.com/Blazeeers/bypass-manager/internal/storage"
)

// fakeQualityClock — подменяемые часы для детерминированных сценариев
// деградации; тесты не спят.
type fakeQualityClock struct {
	mu sync.Mutex
	t  time.Time
}

func newFakeQualityClock(t time.Time) *fakeQualityClock { return &fakeQualityClock{t: t} }
func (c *fakeQualityClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}
func (c *fakeQualityClock) set(t time.Time) {
	c.mu.Lock()
	c.t = t
	c.mu.Unlock()
}

// degradeSession — сессия с подменой часов и ручной оценкой (qualityNoLoop):
// фоновый тикер в тестах не нужен, такт двигает evaluateQuality(fake now).
func degradeSession(t *testing.T, auto automation.Settings, clk func() time.Time, loop bool) (*Server, *AdaptiveSession) {
	t.Helper()
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	st, err := s.store.Save(func(st *storage.State) {
		st.Data["automation"] = auto.ToMap()
		st.Data["reachability"] = adaptivePlanReachability()
		st.Data["routing_profiles"] = map[string]any{"p": map[string]any{"rules": adaptivePlanRules}}
		st.Data["routing_active"] = "p"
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
	a.clock = clk
	a.qualityNoLoop = !loop
	a.Ready()
	t.Cleanup(a.Retire)
	return s, a
}

func degradeAuto(t *testing.T, overrides map[string]any) automation.Settings {
	t.Helper()
	base := automation.Defaults()
	if overrides == nil {
		return base
	}
	out, err := base.ApplyPatch(map[string]any{"overrides": overrides})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// degradeSwitchAuto — automatic с явным снятием ask_before_switch: по
// умолчанию ask_before_switch=true (безопасный дефолт), и тогда переключение
// пути требует подтверждения пользователя и не делается автоматически.
func degradeSwitchAuto(t *testing.T) automation.Settings {
	t.Helper()
	return degradeAuto(t, map[string]any{"ask_before_switch": false})
}

const (
	degradeGoodRate = 64 * 1024 // хороший старт (выше ClassMinGoodput general 16 КиБ/с)
	degradeSlowRate = 1024      // падение до ~1 КиБ/с
	// 1700000000 кратно 5 — окна классификатора выровнены по сетке 5 с.
	degradeBaseUnix = 1700000000
)

// feedDownload подаёт в трекер секунды направления download: спрос и
// приращение полезных байт в каждую секунду. Возвращает конец интервала.
func feedDownload(t *testing.T, clk *fakeQualityClock, tr *quality.Tracker, key quality.Key, start time.Time, seconds int, rate int64, demand bool) time.Time {
	t.Helper()
	for i := 0; i < seconds; i++ {
		ts := start.Add(time.Duration(i) * time.Second)
		clk.set(ts)
		tr.OnDemand(key, quality.DirDownload, demand)
		if rate > 0 {
			tr.OnBytes(key, quality.DirDownload, rate, ts)
		}
	}
	end := start.Add(time.Duration(seconds) * time.Second)
	clk.set(end)
	tr.Tick(end)
	return end
}

func directQualityKey(t *testing.T, a *AdaptiveSession, target string) quality.Key {
	t.Helper()
	k, ok := a.qualityKey(target, "direct", false)
	if !ok {
		t.Fatalf("не удалось построить ключ %s", target)
	}
	return k
}

// warmAndDegradeDirect — хороший старт 35 с (7 полных 5-с окон, база 64 КиБ/с,
// состояние healthy) затем 15 с по 1024 Б/с при подтверждённом спросе
// (3 последовательных медленных окна) → degraded.
func warmAndDegradeDirect(t *testing.T, clk *fakeQualityClock, a *AdaptiveSession, key quality.Key) time.Time {
	t.Helper()
	tr := a.qualityTracker()
	start := clk.now()
	t1 := feedDownload(t, clk, tr, key, start, 35, degradeGoodRate, true)
	a.evaluateQuality(t1)
	t2 := feedDownload(t, clk, tr, key, t1, 15, degradeSlowRate, true)
	a.evaluateQuality(t2)
	return t2
}

func busEvents(sub *kernel.Subscription) []kernel.Event {
	var out []kernel.Event
	for {
		select {
		case ev := <-sub.Events():
			out = append(out, ev)
		default:
			return out
		}
	}
}

func eventsOfType(evs []kernel.Event, typ string) []map[string]any {
	var out []map[string]any
	for _, ev := range evs {
		if ev.Type != typ {
			continue
		}
		if m, ok := ev.Data.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

func eventString(t *testing.T, m map[string]any, field string) string {
	t.Helper()
	s, ok := m[field].(string)
	if !ok {
		t.Fatalf("поле %s события = %#v, хотим строку (%v)", field, m[field], m)
	}
	return s
}

// TestQualityDegradeSwitchNewFlowsToProxy (a) — хороший старт → падение до
// 1024 Б/с при спросе → Degraded классификатора → Plan нового потока отдаёт
// proxy [proxy] с reason=quality_degraded, события quality.degraded
// опубликованы; уже открытый поток (Flows) и epoch не меняются.
func TestQualityDegradeSwitchNewFlowsToProxy(t *testing.T) {
	base := time.Unix(degradeBaseUnix, 0).UTC()
	clk := newFakeQualityClock(base)
	s, a := degradeSession(t, degradeSwitchAuto(t), clk.now, false)
	sub, err := s.bus.Subscribe(s.bus.LatestSeq(), 128)
	if err != nil {
		t.Fatal(err)
	}
	defer s.bus.Unsubscribe(sub)

	key := directQualityKey(t, a, "www.example.com:443")

	// Открытый поток остаётся как есть: Plan меняет только решения новых.
	a.Flows = func() []ConnectionInfo {
		return []ConnectionInfo{{FlowID: 7, Epoch: a.Epoch(), Target: "www.example.com:443", Upstream: "direct", StartedAt: base.UnixNano()}}
	}
	epoch := a.Epoch()
	beforeFlows := a.Flows()

	prePrimary, preAllowed, preReason := a.Plan("www.example.com:443", false)
	if prePrimary != "direct" || !reflect.DeepEqual(preAllowed, []string{"direct", "proxy"}) {
		t.Fatalf("до деградации: primary=%q allowed=%v reason=%q, хотим direct [direct proxy]", prePrimary, preAllowed, preReason)
	}

	end := warmAndDegradeDirect(t, clk, a, key)
	if end.Sub(base) != 50*time.Second {
		t.Fatalf("конец сценария = %v, хотим 50 с", end.Sub(base))
	}

	primary, allowed, reason := a.Plan("www.example.com:443", false)
	if primary != "proxy" || !reflect.DeepEqual(allowed, []string{"proxy"}) || reason != reasonQualityDegraded {
		t.Fatalf("после деградации: primary=%q allowed=%v reason=%q, хотим proxy [proxy] %s", primary, allowed, reason, reasonQualityDegraded)
	}
	// Старый поток не мигрировал и не оборван: тот же снимок Flows и epoch.
	if a.Epoch() != epoch {
		t.Fatalf("epoch изменился: %d → %d", epoch, a.Epoch())
	}
	if got := a.Flows(); !reflect.DeepEqual(got, beforeFlows) || len(got) != 1 || got[0].Upstream != "direct" {
		t.Fatalf("открытый поток изменился: %+v", got)
	}

	evs := busEvents(sub)
	degraded := eventsOfType(evs, "quality.degraded")
	if len(degraded) != 1 {
		t.Fatalf("quality.degraded = %d, хотим 1 (всего событий %d)", len(degraded), len(evs))
	}
	ev := degraded[0]
	if eventString(t, ev, "type") != "quality.degraded" || eventString(t, ev, "reason") != reasonQualityDegraded {
		t.Fatalf("шапка события = %#v", ev)
	}
	if eventString(t, ev, "old_decision") != "direct" || eventString(t, ev, "new_decision") != "proxy" {
		t.Fatalf("decision события = %v→%v, хотим direct→proxy", ev["old_decision"], ev["new_decision"])
	}
	if eventString(t, ev, "correlation_id") == "" || eventString(t, ev, "timestamp") == "" {
		t.Fatalf("нет correlation_id/timestamp: %#v", ev)
	}
	if _, err := time.Parse(time.RFC3339Nano, eventString(t, ev, "timestamp")); err != nil {
		t.Fatalf("timestamp не RFC3339Nano: %v", err)
	}
	if eventString(t, ev, "scope") != "adaptive" {
		t.Fatalf("scope = %v", ev["scope"])
	}
	if host := eventString(t, ev, "host"); strings.Contains(host, "www.example.com") || host != "*.example.com" {
		t.Fatalf("host не маскирован: %q", host)
	}
	if sw, _ := ev["slow_windows"].(int); sw != 3 {
		t.Fatalf("slow_windows = %v, хотим 3", ev["slow_windows"])
	}
	if gp, _ := ev["window_goodput_bps"].(float64); gp != degradeSlowRate {
		t.Fatalf("window_goodput_bps = %v, хотим %d", ev["window_goodput_bps"], degradeSlowRate)
	}
	if len(eventsOfType(evs, "routing.action_required")) != 0 {
		t.Fatalf("при успешном переключении action_required не публикуется: %v", evs)
	}

	// Повторный такт без новых окон не плодит события (дедупликация/без перехода).
	a.evaluateQuality(end.Add(time.Second))
	if again := eventsOfType(busEvents(sub), "quality.degraded"); len(again) != 0 {
		t.Fatalf("повторный такт опубликовал quality.degraded: %v", again)
	}

	// quality.nodes отражает состояние классификатора.
	snap := a.QualitySnapshot()
	found := false
	for _, n := range snap {
		if n.Path == "direct" && n.Protocol == "tcp" {
			found = true
			if n.State != "degraded" {
				t.Fatalf("quality.nodes state = %q, хотим degraded", n.State)
			}
		}
	}
	if !found {
		t.Fatalf("нет узла direct в quality.nodes: %+v", snap)
	}
}

// TestQualityPauseNoDemandNotDegraded (c) — пауза/отсутствие спроса при
// медленных байтах: классификатор не выдаёт degraded, Plan остаётся direct.
func TestQualityPauseNoDemandNotDegraded(t *testing.T) {
	base := time.Unix(degradeBaseUnix, 0).UTC()
	clk := newFakeQualityClock(base)
	s, a := degradeSession(t, degradeSwitchAuto(t), clk.now, false)
	sub, err := s.bus.Subscribe(s.bus.LatestSeq(), 128)
	if err != nil {
		t.Fatal(err)
	}
	defer s.bus.Unsubscribe(sub)
	key := directQualityKey(t, a, "pause.example.com:443")
	tr := a.qualityTracker()

	t1 := feedDownload(t, clk, tr, key, base, 35, degradeGoodRate, true)
	a.evaluateQuality(t1)
	if snap := a.classifier.Snapshot(key, quality.DirDownload); snap.State != quality.StateHealthy {
		t.Fatalf("после хорошего старта state = %v, хотим healthy", snap.State)
	}

	// Медленные байты без подтверждённого спроса (пауза/backpressure):
	// окно с данными, но DemandConfirmed=false — не деградация.
	t2 := feedDownload(t, clk, tr, key, t1, 15, degradeSlowRate, false)
	a.evaluateQuality(t2)
	if snap := a.classifier.Snapshot(key, quality.DirDownload); snap.State == quality.StateDegraded {
		t.Fatalf("без спроса классификатор выдал degraded")
	}
	// Затем полная пауза (ноль байт, спроса нет) — тоже не деградация.
	t3 := feedDownload(t, clk, tr, key, t2, 20, 0, false)
	a.evaluateQuality(t3)

	primary, allowed, reason := a.Plan("pause.example.com:443", false)
	if primary != "direct" || !reflect.DeepEqual(allowed, []string{"direct", "proxy"}) || reason == reasonQualityDegraded {
		t.Fatalf("после паузы: primary=%q allowed=%v reason=%q, хотим direct [direct proxy]", primary, allowed, reason)
	}
	if got := eventsOfType(busEvents(sub), "quality.degraded"); len(got) != 0 {
		t.Fatalf("пауза опубликовала quality.degraded: %v", got)
	}
}

// TestQualityBlockedBySwitchPolicy (d) — switch_node=false или
// ask_before_switch=true: Plan остаётся direct, публикуются quality.degraded
// и routing.action_required (reason, scope, allowed_actions, TTL 120 с).
func TestQualityBlockedBySwitchPolicy(t *testing.T) {
	for _, tc := range []struct {
		name      string
		overrides map[string]any
		blocked   string
	}{
		{"switch_node=false", map[string]any{"switch_node": false}, "switch_node_off"},
		{"ask_before_switch=true", map[string]any{"ask_before_switch": true}, "ask_before_switch"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base := time.Unix(degradeBaseUnix, 0).UTC()
			clk := newFakeQualityClock(base)
			auto := degradeAuto(t, tc.overrides)
			s, a := degradeSession(t, auto, clk.now, false)
			sub, err := s.bus.Subscribe(s.bus.LatestSeq(), 128)
			if err != nil {
				t.Fatal(err)
			}
			defer s.bus.Unsubscribe(sub)
			key := directQualityKey(t, a, "restricted-quality.example:443")

			prePrimary, _, preReason := a.Plan("restricted-quality.example:443", false)
			if prePrimary != "direct" {
				t.Fatalf("до деградации primary=%q", prePrimary)
			}
			warmAndDegradeDirect(t, clk, a, key)

			primary, allowed, reason := a.Plan("restricted-quality.example:443", false)
			if primary != "direct" || !reflect.DeepEqual(allowed, []string{"direct", "proxy"}) {
				t.Fatalf("при %s: primary=%q allowed=%v, хотим direct [direct proxy]", tc.name, primary, allowed)
			}
			if reason == reasonQualityDegraded || reason != preReason {
				t.Fatalf("reason изменился: %q → %q, должен остаться прежним", preReason, reason)
			}
			evs := busEvents(sub)
			if got := eventsOfType(evs, "quality.degraded"); len(got) != 1 {
				t.Fatalf("quality.degraded = %d, хотим 1", len(got))
			} else if eventString(t, got[0], "new_decision") != "direct" || eventString(t, got[0], "blocked_by") != tc.blocked {
				t.Fatalf("quality.degraded = %#v, хотим new_decision=direct blocked_by=%s", got[0], tc.blocked)
			}
			actions := eventsOfType(evs, "routing.action_required")
			if len(actions) != 1 {
				t.Fatalf("routing.action_required = %d, хотим 1 (события %v)", len(actions), evs)
			}
			act := actions[0]
			if eventString(t, act, "reason") != reasonQualityDegraded || eventString(t, act, "scope") != "adaptive" {
				t.Fatalf("action_required = %#v", act)
			}
			if eventString(t, act, "blocked_by") != tc.blocked {
				t.Fatalf("blocked_by = %v, хотим %s", act["blocked_by"], tc.blocked)
			}
			if ttl, _ := act["ttl_ms"].(int64); ttl != int64(qualityActionTTL/time.Millisecond) {
				t.Fatalf("ttl_ms = %v, хотим %d", act["ttl_ms"], qualityActionTTL/time.Millisecond)
			}
			list, ok := act["allowed_actions"].([]string)
			if !ok || len(list) != 3 || list[0] != actionAllowOnce || list[1] != actionChangeProfile || list[2] != actionIgnore {
				t.Fatalf("allowed_actions = %#v", act["allowed_actions"])
			}
			if eventString(t, act, "correlation_id") == "" {
				t.Fatal("нет correlation_id у action_required")
			}
		})
	}
}

// TestQualityManualPresetNoSwitch (e) — preset manual (select_path=false и
// т.п.): классификатор работает пассивно, но переключения нет.
func TestQualityManualPresetNoSwitch(t *testing.T) {
	base := time.Unix(degradeBaseUnix, 0).UTC()
	clk := newFakeQualityClock(base)
	manual := automation.Defaults()
	manual.Preset = automation.PresetManual
	if err := manual.Validate(); err != nil {
		t.Fatal(err)
	}
	s, a := degradeSession(t, manual, clk.now, false)
	sub, err := s.bus.Subscribe(s.bus.LatestSeq(), 128)
	if err != nil {
		t.Fatal(err)
	}
	defer s.bus.Unsubscribe(sub)
	key := directQualityKey(t, a, "manual.example:443")

	warmAndDegradeDirect(t, clk, a, key)
	primary, allowed, reason := a.Plan("manual.example:443", false)
	if primary != "direct" || !reflect.DeepEqual(allowed, []string{"direct"}) {
		t.Fatalf("manual: primary=%q allowed=%v reason=%q, хотим direct [direct]", primary, allowed, reason)
	}
	if reason == reasonQualityDegraded {
		t.Fatalf("manual: reason=%q, переключение состоялось", reason)
	}
	evs := busEvents(sub)
	if got := eventsOfType(evs, "quality.degraded"); len(got) != 1 {
		t.Fatalf("quality.degraded = %d, хотим 1", len(got))
	} else if eventString(t, got[0], "new_decision") != "direct" || eventString(t, got[0], "blocked_by") != "select_path_off" {
		t.Fatalf("manual quality.degraded = %#v", got[0])
	}
	if got := eventsOfType(evs, "routing.action_required"); len(got) != 0 {
		t.Fatalf("manual не должен публиковать action_required: %v", got)
	}
}

// TestQualityVPNOnlyNeverDirect (f) — VPN-only (DirectAllowed=false): direct
// не выдаётся ни в обычном решении, ни после деградации/восстановления.
func TestQualityVPNOnlyNeverDirect(t *testing.T) {
	base := time.Unix(degradeBaseUnix, 0).UTC()
	clk := newFakeQualityClock(base)
	s, a := degradeSession(t, degradeSwitchAuto(t), clk.now, false)
	a.policy.DirectAllowed = false
	key := directQualityKey(t, a, "vpn.example:443")

	check := func(stage string) {
		t.Helper()
		primary, allowed, _ := a.Plan("vpn.example:443", false)
		if primary != "proxy" || !reflect.DeepEqual(allowed, []string{"proxy"}) {
			t.Fatalf("%s: primary=%q allowed=%v, хотим proxy [proxy]", stage, primary, allowed)
		}
		for _, p := range allowed {
			if p == "direct" {
				t.Fatalf("%s: direct в allowed: %v", stage, allowed)
			}
		}
	}
	check("до деградации")
	_ = s
	end := warmAndDegradeDirect(t, clk, a, key)
	check("после деградации")

	// Восстановление direct не возвращает: VPN-only запрещает direct.
	tr := a.qualityTracker()
	t1 := feedDownload(t, clk, tr, key, end.Add(qualityDegradeHold-15*time.Second), 15, degradeGoodRate, true)
	a.evaluateQuality(t1)
	check("после восстановления")
}

// TestQualityRecoveryAfterHoldAndTwoHealthy (g) — удержание на резерве не
// менее 120 с; до истечения hold здоровые окна не возвращают direct; после
// hold и 2 независимых здоровых наблюдений (разнос ≥10 с) — возврат direct
// и событие quality.recovered.
func TestQualityRecoveryAfterHoldAndTwoHealthy(t *testing.T) {
	base := time.Unix(degradeBaseUnix, 0).UTC()
	clk := newFakeQualityClock(base)
	s, a := degradeSession(t, degradeSwitchAuto(t), clk.now, false)
	sub, err := s.bus.Subscribe(s.bus.LatestSeq(), 128)
	if err != nil {
		t.Fatal(err)
	}
	defer s.bus.Unsubscribe(sub)
	key := directQualityKey(t, a, "recover.example:443")
	tr := a.qualityTracker()

	t0 := warmAndDegradeDirect(t, clk, a, key)
	if p, _, r := a.Plan("recover.example:443", false); p != "proxy" || r != reasonQualityDegraded {
		t.Fatalf("после деградации primary=%q reason=%q", p, r)
	}
	// Здоровые окна внутри hold (t0+15 c < t0+120 c): direct не возвращается.
	t1 := feedDownload(t, clk, tr, key, t0, 15, degradeGoodRate, true)
	a.evaluateQuality(t1)
	if p, _, r := a.Plan("recover.example:443", false); p != "proxy" || r != reasonQualityDegraded {
		t.Fatalf("до истечения hold: primary=%q reason=%q, хотим proxy", p, r)
	}
	if got := eventsOfType(busEvents(sub), "quality.recovered"); len(got) != 0 {
		t.Fatalf("до истечения hold опубликован quality.recovered: %v", got)
	}

	// Пауза без спроса до истечения hold.
	holdEnd := t0.Add(qualityDegradeHold)
	pauseStart := t1
	t2 := feedDownload(t, clk, tr, key, pauseStart, int(holdEnd.Sub(pauseStart)/time.Second), 0, false)
	a.evaluateQuality(t2)

	// Два независимых здоровых окна с разносом ≥10 с: 15 с = 3 окна (старты 0,5,10).
	t3 := feedDownload(t, clk, tr, key, t2, 15, degradeGoodRate, true)
	a.evaluateQuality(t3)

	primary, allowed, reason := a.Plan("recover.example:443", false)
	if primary != "direct" || !reflect.DeepEqual(allowed, []string{"direct", "proxy"}) || reason == reasonQualityDegraded {
		t.Fatalf("после восстановления: primary=%q allowed=%v reason=%q, хотим direct [direct proxy]", primary, allowed, reason)
	}
	recovered := eventsOfType(busEvents(sub), "quality.recovered")
	if len(recovered) != 1 {
		t.Fatalf("quality.recovered = %d, хотим 1", len(recovered))
	}
	ev := recovered[0]
	if eventString(t, ev, "old_decision") != "proxy" || eventString(t, ev, "new_decision") != "direct" {
		t.Fatalf("recovered decision = %v→%v", ev["old_decision"], ev["new_decision"])
	}
	if eventString(t, ev, "correlation_id") == "" || eventString(t, ev, "reason") != reasonQualityRecovered {
		t.Fatalf("recovered = %#v", ev)
	}
}

// TestQualitySharedNetworkNoSwitch (h) — все активные пути медленные (direct
// и proxy): локализация shared_network_problem, переключения нет,
// публикуется предупреждение routing.action_required.
func TestQualitySharedNetworkNoSwitch(t *testing.T) {
	base := time.Unix(degradeBaseUnix, 0).UTC()
	clk := newFakeQualityClock(base)
	s, a := degradeSession(t, degradeSwitchAuto(t), clk.now, false)
	sub, err := s.bus.Subscribe(s.bus.LatestSeq(), 128)
	if err != nil {
		t.Fatal(err)
	}
	defer s.bus.Unsubscribe(sub)
	direct := directQualityKey(t, a, "shared.example:443")
	proxyKey, ok := a.qualityKey("shared.example:443", "proxy", false)
	if !ok {
		t.Fatal("не удалось построить ключ proxy")
	}
	tr := a.qualityTracker()
	start := base
	for i := 0; i < 35; i++ {
		ts := start.Add(time.Duration(i) * time.Second)
		clk.set(ts)
		for _, k := range []quality.Key{direct, proxyKey} {
			tr.OnDemand(k, quality.DirDownload, true)
			tr.OnBytes(k, quality.DirDownload, degradeGoodRate, ts)
		}
	}
	clk.set(start.Add(35 * time.Second))
	tr.Tick(start.Add(35 * time.Second))
	a.evaluateQuality(start.Add(35 * time.Second))
	for i := 0; i < 15; i++ {
		ts := start.Add(35*time.Second + time.Duration(i)*time.Second)
		clk.set(ts)
		for _, k := range []quality.Key{direct, proxyKey} {
			tr.OnDemand(k, quality.DirDownload, true)
			tr.OnBytes(k, quality.DirDownload, degradeSlowRate, ts)
		}
	}
	end := start.Add(50 * time.Second)
	clk.set(end)
	tr.Tick(end)
	a.evaluateQuality(end)

	primary, allowed, reason := a.Plan("shared.example:443", false)
	if primary != "direct" || !reflect.DeepEqual(allowed, []string{"direct", "proxy"}) || reason == reasonQualityDegraded {
		t.Fatalf("shared: primary=%q allowed=%v reason=%q, хотим direct без переключения", primary, allowed, reason)
	}
	evs := busEvents(sub)
	degraded := eventsOfType(evs, "quality.degraded")
	if len(degraded) != 1 {
		t.Fatalf("quality.degraded = %d, хотим 1", len(degraded))
	}
	if eventString(t, degraded[0], "blocked_by") != "shared_network_problem" || eventString(t, degraded[0], "localization") != string(quality.LocalSharedNetwork) {
		t.Fatalf("shared quality.degraded = %#v", degraded[0])
	}
	actions := eventsOfType(evs, "routing.action_required")
	if len(actions) != 1 || eventString(t, actions[0], "blocked_by") != "shared_network_problem" {
		t.Fatalf("shared action_required = %v", actions)
	}
	list, _ := actions[0]["allowed_actions"].([]string)
	if !reflect.DeepEqual(list, []string{actionAllowOnce, actionChangeProfile, actionIgnore}) {
		t.Fatalf("shared allowed_actions = %#v", actions[0]["allowed_actions"])
	}
}

// TestQualitySwitchBudgetLimit — неаварийные переключения ограничены: после
// переключения на proxy и возврата на direct (2 записи за 10 мин) следующая
// деградация в том же окне не переключает, а публикует предупреждение.
func TestQualitySwitchBudgetLimit(t *testing.T) {
	base := time.Unix(degradeBaseUnix, 0).UTC()
	clk := newFakeQualityClock(base)
	s, a := degradeSession(t, degradeSwitchAuto(t), clk.now, false)
	sub, err := s.bus.Subscribe(s.bus.LatestSeq(), 128)
	if err != nil {
		t.Fatal(err)
	}
	defer s.bus.Unsubscribe(sub)
	key := directQualityKey(t, a, "budget.example:443")
	tr := a.qualityTracker()

	t0 := warmAndDegradeDirect(t, clk, a, key)
	// Возврат после hold и двух здоровых окон.
	holdEnd := t0.Add(qualityDegradeHold)
	t1 := feedDownload(t, clk, tr, key, holdEnd, 15, degradeGoodRate, true)
	a.evaluateQuality(t1)
	if p, _, _ := a.Plan("budget.example:443", false); p != "direct" {
		t.Fatalf("после восстановления primary=%q, хотим direct", p)
	}
	if a.switchBud.SwitchCount(clk.now()) != 2 {
		t.Fatalf("переключений = %d, хотим 2", a.switchBud.SwitchCount(clk.now()))
	}
	// Вторая деградация в пределах 10 минут: бюджет исчерпан (2/2).
	// Для новой деградации нужны свежие 3 медленных окна.
	t2 := feedDownload(t, clk, tr, key, t1, 15, degradeSlowRate, true)
	a.evaluateQuality(t2)
	primary, _, reason := a.Plan("budget.example:443", false)
	if primary != "direct" || reason == reasonQualityDegraded {
		t.Fatalf("при исчерпанном бюджете primary=%q reason=%q, хотим direct", primary, reason)
	}
	actions := eventsOfType(busEvents(sub), "routing.action_required")
	found := false
	for _, act := range actions {
		if eventString(t, act, "blocked_by") == "switch_budget_exhausted" {
			found = true
		}
	}
	if !found {
		t.Fatalf("нет action_required switch_budget_exhausted: %v", actions)
	}
}

// TestQualityLoopStartsAndStops — фоновый тикер создаётся в Ready и
// останавливается в Retire (каналы под qualityMu).
func TestQualityLoopStartsAndStops(t *testing.T) {
	base := time.Unix(degradeBaseUnix, 0).UTC()
	clk := newFakeQualityClock(base)
	_, a := degradeSession(t, automation.Defaults(), clk.now, true)
	a.qualityMu.Lock()
	started := a.qualStop != nil && a.qualDone != nil
	a.qualityMu.Unlock()
	if !started {
		t.Fatal("тикер качества не запущен в Ready")
	}
	a.Retire()
	a.qualityMu.Lock()
	stopped := a.qualStop == nil && a.qualDone == nil
	a.qualityMu.Unlock()
	if !stopped {
		t.Fatal("тикер качества не остановлен в Retire")
	}
}

// TestQualityBudgetPassiveNoActiveTransfer — пассивный бюджет (0 байт):
// срез не делает активных передач/загрузок (в классификаторе нет вызовов
// активных проб; события только по пассивным окнам трекера).
func TestQualityBudgetPassiveNoActiveTransfer(t *testing.T) {
	auto := degradeSwitchAuto(t)
	auto.Budget = automation.BudgetPassive
	if err := auto.Validate(); err != nil {
		t.Fatal(err)
	}
	if got := automation.BudgetBytes(auto.Budget); got != 0 {
		t.Fatalf("BudgetBytes(passive) = %d, хотим 0", got)
	}
	base := time.Unix(degradeBaseUnix, 0).UTC()
	clk := newFakeQualityClock(base)
	_, a := degradeSession(t, auto, clk.now, false)
	key := directQualityKey(t, a, "passive-budget.example:443")
	warmAndDegradeDirect(t, clk, a, key)
	primary, allowed, reason := a.Plan("passive-budget.example:443", false)
	if primary != "proxy" || !reflect.DeepEqual(allowed, []string{"proxy"}) || reason != reasonQualityDegraded {
		t.Fatalf("passive budget: primary=%q allowed=%v reason=%q, хотим proxy (пассивная классификация)", primary, allowed, reason)
	}
	// Ни одного активного Probe/Check: Check в тесте не задан, счётчик проб 0.
	if a.probes.Load() != 0 {
		t.Fatalf("активных проб = %d, хотим 0", a.probes.Load())
	}
}
