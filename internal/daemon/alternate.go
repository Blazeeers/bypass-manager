package daemon

import (
	"context"
	"net"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/domain/automation"
	"github.com/Blazeeers/bypass-manager/internal/domain/quality"
	"github.com/Blazeeers/bypass-manager/internal/storage"
)

// AlternateExit is an engine-local outbound. IDs and aliases never become protocol tags.
type AlternateExit struct {
	ID, Alias, Tag string
	expires        time.Time
}
type probeDial func(context.Context, string, string) (net.Conn, error)
type alternateChoice struct {
	exit  AlternateExit
	until time.Time
}
type alternateState struct {
	mu         sync.Mutex
	candidates []AlternateExit
	dial       probeDial
	choices    map[quality.Key]alternateChoice
	cancel     context.CancelFunc
	done       chan struct{}
	next       time.Time
}

func (a *AdaptiveSession) nodeAutomation() automation.Settings {
	if v := a.live.Load(); v != nil {
		return v.settings
	}
	return a.auto
}
func (a *AdaptiveSession) mayCompare() bool {
	eff := a.switches()
	return a.nr != nil && a.nr.pinned == "" && a.nr.nodeGateLocked(a) == "" &&
		effectiveBool(eff, automation.SwitchPassive) && effectiveBool(eff, automation.SwitchGoodput) &&
		effectiveString(eff, automation.SwitchSpeedConfirm) == automation.SpeedConfirmOnSuspicion &&
		effectiveString(eff, automation.SwitchActiveChecks) == automation.ActiveChecksConfigured &&
		automation.BudgetBytes(a.nodeAutomation().Budget) > 0 && a.nodeAutomation().Pool.MaxReady > 1
}
func (a *AdaptiveSession) initAlternates(st *storage.State) {
	if !a.mayCompare() || st.Data["selection_mode"] != "auto" {
		return
	}
	if _, ok := a.nr.metas[a.nr.engine]; !ok {
		return
	}
	targets, err := qualityTestTargetsFrom(st.Data, false)
	if err != nil || len(targets) == 0 {
		return
	}
	for _, id := range a.nr.order {
		m := a.nr.metas[id]
		if !slices.Contains(m.protocols, "tcp") || id == a.nr.engine || m.pinned || m.explicit || !m.packageOK || (!m.expires.IsZero() && !m.expires.After(a.now())) {
			continue
		}
		ep, err := nodeEndpoint(st.Data, id)
		alias, ok := strings.CutPrefix(ep, "external:")
		if err != nil || !ok || alias == "" {
			continue
		}
		a.alt.candidates = append(a.alt.candidates, AlternateExit{ID: id, Alias: alias, expires: m.expires})
	}
}

// ConfigureExits must run before Arm, after the engine has accepted the local configurations.
func (a *AdaptiveSession) AlternateExits() ([]AlternateExit, int) {
	return slices.Clone(a.alt.candidates), a.auto.Pool.MaxReady - 1
}
func (a *AdaptiveSession) ConfigureExits(exits []AlternateExit, dial func(context.Context, string, string) (net.Conn, error)) {
	a.alt.candidates = slices.Clone(exits)
	a.alt.dial = dial
}
func (a *AdaptiveSession) permitsExit(x AlternateExit, now time.Time) bool {
	pool := a.nodeAutomation().Pool
	return (len(pool.Allow) == 0 || slices.Contains(pool.Allow, x.ID)) && (x.expires.IsZero() || now.Before(x.expires))
}
func (a *AdaptiveSession) stopComparison() {
	b := &a.alt
	b.mu.Lock()
	cancel, done := b.cancel, b.done
	b.choices = nil
	b.next = time.Time{}
	b.mu.Unlock()
	if cancel != nil {
		cancel()
		<-done
	}
}
func (a *AdaptiveSession) compareVPN(k quality.Key) {
	b := &a.alt
	if b.dial == nil || len(b.candidates) == 0 || (k.Protocol != "tcp" && k.Protocol != "udp") || !a.mayCompare() || a.owner.liveReach.Load() != a {
		return
	}
	if match := a.match(k.Host, "", 0); match != "" && match != "adaptive" {
		return
	}
	now := a.now()
	b.mu.Lock()
	if b.cancel != nil || now.Before(b.next) {
		b.mu.Unlock()
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	done := make(chan struct{})
	b.cancel = cancel
	b.done = done
	b.next = now.Add(2 * time.Minute)
	b.mu.Unlock()
	go func() {
		defer func() { cancel(); b.mu.Lock(); b.cancel = nil; close(done); b.mu.Unlock() }()
		a.compareExits(ctx, k)
	}()
}
func (a *AdaptiveSession) compareExits(ctx context.Context, k quality.Key) {
	s := a.owner
	st, err := s.store.Load()
	if err != nil {
		return
	}
	adapter := s.qualityTestAdapterSnapshot()
	targets, err := qualityTestTargetsFrom(st.Data, adapter.AllowLoopback)
	if err != nil || len(targets) == 0 {
		return
	}
	u, err := validateQualityTargetURL(targets[0], adapter.AllowLoopback)
	if err != nil {
		return
	}
	valid := func() bool {
		return ctx.Err() == nil && a.owner.liveReach.Load() == a && a.Epoch() == uint64(k.StrategyGeneration) && a.networkID() == k.NetworkID && a.mayCompare() && (!effectiveBool(a.switches(), automation.SwitchRespectMetered) || !s.qualityTestMeteredNow())
	}
	const limit int64 = 128 << 10
	// altSample — измерение выхода: полезные байты приёмника за активное
	// время (goodput), время до первого байта (RTT-прокси) и сам факт
	// подтверждённой приёмником передачи (bytesRead >= 4096).
	type altSample struct {
		ok     bool
		bps    float64
		ttfbMS float64
		bytes  int64
	}
	probe := func(tag string) altSample {
		if !valid() {
			return altSample{}
		}
		m := s.qualityTestManager()
		m.mu.Lock()
		m.budget.SetLimit(automation.BudgetBytes(a.nodeAutomation().Budget))
		if m.current != nil && m.current.state == "running" || m.comparing || !m.budget.Reserve(2*limit) {
			m.mu.Unlock()
			return altSample{}
		}
		m.comparing = true
		m.mu.Unlock()
		timed, cancel := context.WithTimeout(ctx, 6*time.Second)
		defer cancel()
		adapter.dial = func(c context.Context, addr string) (net.Conn, error) { return a.alt.dial(c, tag, addr) }
		start := time.Now()
		res := fetchQualityProbe(timed, adapter, u, limit)
		elapsed := time.Since(start)
		m.mu.Lock()
		m.budget.Commit(2 * res.bytesRead)
		m.comparing = false
		m.mu.Unlock()
		m.persistBudget()
		if res.failed || res.bytesRead < 4096 || elapsed <= 0 || (tag != "proxy" && res.partial) {
			return altSample{}
		}
		ttfb := float64(res.ttfbMS)
		if ttfb <= 0 {
			ttfb = float64(elapsed) / float64(time.Millisecond)
		}
		return altSample{ok: true, bps: float64(res.bytesRead) / elapsed.Seconds(), ttfbMS: ttfb, bytes: res.bytesRead}
	}
	score := func(x altSample, required float64) float64 {
		v, ok := quality.Score(quality.Metrics{
			RTTMS:   quality.Measured(x.ttfbMS),
			Goodput: quality.Measured(x.bps),
		}, required, true, quality.ClassGeneral)
		if !ok {
			return 0
		}
		return v
	}
	base := probe("proxy")
	if !base.ok {
		return
	}
	baseScore := score(base, base.bps)
	best := base
	bestScore := baseScore
	var winner AlternateExit
	for i, x := range a.alt.candidates {
		if i >= a.nodeAutomation().Pool.MaxReady-1 {
			break
		}
		if !a.permitsExit(x, a.now()) {
			continue
		}
		sample := probe(x.Tag)
		if !sample.ok {
			continue
		}
		sc := score(sample, base.bps)
		// Новый выход должен дать выигрыш не меньше 5 баллов и 20% по
		// goodput (скорость подтверждена приёмником) либо по RTT при
		// сохранённой пропускной способности.
		goodputGain := quality.AlternativeSufficient(base.bps, sample.bps, quality.ClassGeneral)
		rttGain := base.ttfbMS > 0 && sample.ttfbMS <= base.ttfbMS*0.8 && sample.bps >= base.bps*0.9
		if sc >= bestScore+5 && sc >= baseScore+5 && (goodputGain || rttGain) {
			winner = x
			best = sample
			bestScore = sc
		}
	}
	if winner.Tag == "" || !valid() {
		return
	}
	now := a.now()
	b := &a.alt
	b.mu.Lock()
	defer b.mu.Unlock()
	if ctx.Err() != nil || !a.switchBud.AllowNodeRotation(now, false) {
		return
	}
	if b.choices == nil {
		b.choices = map[quality.Key]alternateChoice{}
	}
	for key, c := range b.choices {
		if !now.Before(c.until) {
			delete(b.choices, key)
		}
	}
	b.choices[k] = alternateChoice{winner, now.Add(10 * time.Minute)}
	a.switchBud.RecordNodeRotation(now)
	s.bus.Publish("node.changed", map[string]any{"scope": "endpoint", "old": a.nr.engine, "new": winner.ID, "reason": "confirmed_goodput", "current_bps": base.bps, "alternative_bps": best.bps, "current_ttfb_ms": base.ttfbMS, "alternative_ttfb_ms": best.ttfbMS, "receiver_bytes": best.bytes})
}

// Ключ выбора включает транспорт: подтверждение для TCP-назначения не
// действует на UDP того же IP, и наоборот. Исходный proxy остаётся резервом;
// явные маршруты обходят ранжирование.
func (a *AdaptiveSession) selectedExit(target string, udp bool) string {
	if a.alt.dial == nil || !a.mayCompare() {
		return ""
	}
	k, ok := a.qualityKey(target, "proxy", udp)
	if !ok {
		return ""
	}
	a.alt.mu.Lock()
	c, found := a.alt.choices[k]
	a.alt.mu.Unlock()
	if found && a.now().Before(c.until) && a.permitsExit(c.exit, a.now()) {
		return c.exit.Tag
	}
	return ""
}
