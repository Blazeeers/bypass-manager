package daemon

import (
	"context"
	"errors"
	"fmt"
	"net"
	"slices"
	"strconv"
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
	// Protocols — транспортные возможности узла (tcp/udp). TCP-only узел не
	// может выиграть UDP-назначение; UDP-only не отбрасывается из реестра.
	Protocols []string
	expires   time.Time
}
type probeDial func(context.Context, string, string) (net.Conn, error)
type alternateChoice struct {
	exit  AlternateExit
	until time.Time
}

// exitSample — последний подтверждённый замер выхода для ключа сравнения:
// метрики, время наблюдения, окно (полный цикл) и число качественных отсчётов.
type exitSample struct {
	metrics  quality.Metrics
	observed time.Time
	window   string
	samples  int
}

// ExitRecommendation — рекомендация смены выхода, не применённая из-за
// запрета автосмены (switchAllowed=false, pinned): choices не меняются.
type ExitRecommendation struct {
	Exit     AlternateExit
	At       time.Time
	Reason   string
	Why      string
	Degraded bool
}

type alternateState struct {
	mu         sync.Mutex
	candidates []AlternateExit
	// dormant keeps configured exits whose catalog authorization/state is
	// temporarily ineligible so a later committed catalog update can restore
	// the same provider without implicitly configuring new ones.
	dormant map[string]AlternateExit
	dial    probeDial
	dialUDP probeDial
	choices map[quality.Key]alternateChoice
	cancel  context.CancelFunc
	done    chan struct{}
	next    time.Time
	// gen — поколение сравнений: stopComparison/смена настроек/сети
	// увеличивают его, поздние результаты со старым gen отбрасываются.
	gen uint64
	// states — гистерезис quality.Rank по ключу сравнения (до 3 разных окон);
	// samples — базовые и альтернативные замеры по выходам; cycles — счётчик
	// полных циклов (WindowID); recommend — неприменённые рекомендации;
	// unknown — причина неизвестности замеров (no_udp_target, ...).
	states    map[quality.Key]*quality.RankState
	samples   map[quality.Key]map[quality.NodeID]exitSample
	cycles    map[quality.Key]uint64
	recommend map[quality.Key]ExitRecommendation
	unknown   map[quality.Key]string
}

func (a *AdaptiveSession) nodeAutomation() automation.Settings {
	if v := a.live.Load(); v != nil {
		return v.settings
	}
	return a.auto
}

// comparisonAllowed gates automatic TCP/UDP quality comparisons on the
// effective measurement permissions. Switching-specific gates (pinned,
// ask_before_switch, select_node/switch_node) are checked when applying a
// result so a forbidden switch can still produce a recommendation.
func (a *AdaptiveSession) comparisonAllowed() bool {
	if a == nil || a.nr == nil || a.owner == nil {
		return false
	}
	eff := a.switches()
	return effectiveBool(eff, automation.SwitchPassive) && effectiveBool(eff, automation.SwitchGoodput) &&
		effectiveString(eff, automation.SwitchSpeedConfirm) == automation.SpeedConfirmOnSuspicion &&
		effectiveString(eff, automation.SwitchActiveChecks) == automation.ActiveChecksConfigured &&
		automation.BudgetBytes(a.nodeAutomation().Budget) > 0 && a.nodeAutomation().Pool.MaxReady > 1
}

func (a *AdaptiveSession) mayCompare() bool {
	return a.comparisonAllowed() && a.nr.pinnedID() == "" && a.nr.nodeGateLocked(a) == ""
}

// comparePossible — можно ли вообще запускать замеры (в т.ч. ради
// рекомендации при запрещённой автосмене): нужен пул/альтернативы, бюджет и
// активная сессия. Запрет смены проверяется отдельно при применении.
func (a *AdaptiveSession) comparePossible() bool {
	return a.comparisonAllowed() && a.owner.liveReach.Load() == a
}

// switchApplyAllowed — разрешено ли применить подтверждённую смену выхода
// (auto не запрещена, узел не pinned, гейты automation открыты).
func (a *AdaptiveSession) switchApplyAllowed() bool {
	return a.mayCompare()
}

// nodeAlternatesAllowed applies the documented node selection/capacity gates
// for explicit node:<id> policy exits, independently of comparison/probing
// switches (passive, goodput, active_checks, budget).
func (a *AdaptiveSession) nodeAlternatesAllowed() bool {
	if a == nil || a.nr == nil || a.nr.pinnedID() != "" {
		return false
	}
	if a.nr.nodeGateLocked(a) != "" {
		return false
	}
	return a.nodeAutomation().Pool.MaxReady > 1
}

func (a *AdaptiveSession) initAlternates(st *storage.State) {
	if st == nil || a.nr == nil {
		return
	}
	if a.nodeAutomation().Pool.MaxReady <= 1 || a.nr.pinnedID() != "" {
		return
	}
	requested := a.requestedPolicyNodeIDs()
	requestedSet := make(map[string]bool, len(requested))
	for _, id := range requested {
		requestedSet[id] = true
	}
	general := a.nodeAlternatesAllowed()
	candidate := func(id string) (AlternateExit, bool) {
		m, ok := a.nr.metas[id]
		if !ok {
			return AlternateExit{}, false
		}
		protocols := transportsForMeta(m)
		if len(protocols) == 0 {
			return AlternateExit{}, false
		}
		if id == a.nr.engine || m.pinned || !m.packageOK || (!m.expires.IsZero() && !m.expires.After(a.now())) {
			return AlternateExit{}, false
		}
		if m.explicit && !requestedSet[id] {
			return AlternateExit{}, false
		}
		ep, err := nodeEndpoint(st.Data, id)
		alias, ok := strings.CutPrefix(ep, "external:")
		if err != nil || !ok || alias == "" {
			return AlternateExit{}, false
		}
		return AlternateExit{ID: id, Alias: alias, Protocols: protocols, expires: m.expires}, true
	}
	seen := map[string]bool{}
	var added []AlternateExit
	add := func(id string) {
		if seen[id] {
			return
		}
		if x, ok := candidate(id); ok {
			seen[id] = true
			added = append(added, x)
		}
	}
	// Requested policy exits keep their strategy order and are configured even
	// while ask_before_switch/selection gates are off so a live patch can grant
	// them without restarting the engine. Ineligible requested nodes are skipped
	// before they consume a bounded pool slot.
	for _, id := range requested {
		add(id)
	}
	if general {
		for _, id := range a.nr.order {
			add(id)
		}
	}
	if len(added) > 0 {
		a.alt.mu.Lock()
		a.alt.candidates = append(a.alt.candidates, added...)
		a.alt.mu.Unlock()
	}
}

// altSnapshot — согласованный снимок кандидатов и диалов под alt.mu:
// ConfigureExitsWithUDP пишет их под тем же мьютексом, а сравнения, реестр
// и выбор выхода работают только со снимком.
type altSnapshot struct {
	candidates []AlternateExit
	dial       probeDial
	dialUDP    probeDial
}

func (a *AdaptiveSession) altSnapshot() altSnapshot {
	b := &a.alt
	b.mu.Lock()
	defer b.mu.Unlock()
	return altSnapshot{candidates: slices.Clone(b.candidates), dial: b.dial, dialUDP: b.dialUDP}
}

// setUnknown фиксирует причину неизвестности замеров ключа.
func (a *AdaptiveSession) setUnknown(k quality.Key, reason string) {
	b := &a.alt
	b.mu.Lock()
	if b.unknown == nil {
		b.unknown = map[quality.Key]string{}
	}
	b.unknown[k] = reason
	b.mu.Unlock()
}

// ConfigureExits must run before Arm, after the engine has accepted the local configurations.
func (a *AdaptiveSession) AlternateExits() ([]AlternateExit, int) {
	limit := a.nodeAutomation().Pool.MaxReady - 1
	if limit < 0 {
		limit = 0
	}
	return a.altSnapshot().candidates, limit
}
func (a *AdaptiveSession) ConfigureExits(exits []AlternateExit, dial func(context.Context, string, string) (net.Conn, error)) {
	// Для тестов на loopback тот же dial обслуживает и UDP; боевой cmd
	// вызывает ConfigureExitsWithUDP с отдельным UDP-диалом (SOCKS5 UDP
	// ASSOCIATE к приватному входу движка).
	a.ConfigureExitsWithUDP(exits, dial, dial)
}

// ConfigureExitsWithUDP задаёт TCP-dial через выход и отдельный UDP-dial
// (nil — UDP через выход технически невозможно → unknown udp_unsupported).
func (a *AdaptiveSession) ConfigureExitsWithUDP(exits []AlternateExit, dial, udpDial func(context.Context, string, string) (net.Conn, error)) {
	b := &a.alt
	b.mu.Lock()
	b.candidates = slices.Clone(exits)
	b.dormant = nil
	b.dial = dial
	b.dialUDP = udpDial
	b.gen++
	b.states, b.samples, b.cycles, b.recommend, b.unknown = nil, nil, nil, nil, nil
	b.mu.Unlock()
}

func (a *AdaptiveSession) permitsExit(x AlternateExit, now time.Time) bool {
	pool := a.nodeAutomation().Pool
	return (len(pool.Allow) == 0 || slices.Contains(pool.Allow, x.ID)) && (x.expires.IsZero() || now.Before(x.expires))
}

func (a *AdaptiveSession) stopComparison() {
	b := &a.alt
	b.mu.Lock()
	b.gen++
	cancel, done := b.cancel, b.done
	b.choices = nil
	b.next = time.Time{}
	b.states, b.samples, b.cycles, b.recommend, b.unknown = nil, nil, nil, nil, nil
	b.mu.Unlock()
	if cancel != nil {
		cancel()
		<-done
	}
}

// resetRankStates очищает состояния/образцы/рекомендации сравнения без
// отмены контекста запущенной пробы (используется при смене настроек вместе
// со stopComparison).
func (a *AdaptiveSession) resetRankStates() {
	b := &a.alt
	b.mu.Lock()
	b.gen++
	b.states, b.samples, b.cycles, b.recommend, b.unknown = nil, nil, nil, nil, nil
	b.mu.Unlock()
}

// passiveRankWindow — окно пассивного ранжирования (пути/узлы): поколение
// сессии + 30-секундный интервал; один интервал — одно наблюдение.
func passiveRankWindow(a *AdaptiveSession, now time.Time) string {
	gen := "e0"
	if a != nil {
		gen = fmt.Sprintf("e%d", a.Epoch())
	}
	return fmt.Sprintf("%s-%d", gen, now.Unix()/30)
}

// nextCompareCycle выдаёт номер полного цикла замера для ключа (WindowID).
func (a *AdaptiveSession) nextCompareCycle(k quality.Key) uint64 {
	b := &a.alt
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.cycles == nil {
		b.cycles = map[quality.Key]uint64{}
	}
	b.cycles[k]++
	return b.cycles[k]
}

// compareVPN — диспетчер по транспорту ключа: TCP → HTTPS-goodput
// (compareExits), UDP → UDP-пробы к quality_udp_target (compareUDPExits).
// Для одного IP TCP и UDP сравниваются раздельно (разные ключи).
func (a *AdaptiveSession) compareVPN(k quality.Key) {
	a.compareVPNMode(k, false)
}

// compareVPNMode — то же с признаком подтверждённой деградации (ускоренный
// выбор без трёх окон, порог ≥25% и минимум класса).
func (a *AdaptiveSession) compareVPNMode(k quality.Key, degraded bool) {
	if k.Protocol == "udp" {
		a.scheduleCompare(k, degraded, true)
		return
	}
	if k.Protocol != "tcp" {
		return
	}
	a.scheduleCompare(k, degraded, false)
}

func (a *AdaptiveSession) scheduleCompare(k quality.Key, degraded, udp bool) {
	if !a.comparisonAllowed() {
		a.qstats.skip("not_compare_possible")
		return
	}
	a.qstats.request()
	b := &a.alt
	snap := a.altSnapshot()
	if udp {
		if snap.dialUDP == nil {
			a.setUnknown(k, reasonUDPUnsupported)
			a.qstats.skip(reasonUDPUnsupported)
			return
		}
		if _, ok := a.qualityUDPTarget(); !ok {
			a.setUnknown(k, reasonNoUDPTarget)
			a.qstats.skip(reasonNoUDPTarget)
			return
		}
		if p, reason := a.qualityProfileStatus(); p == nil {
			// Без валидного профиля UDP-проба бесполезна: не планируем
			// (бюджет не тратится), фиксируем причину неизвестности.
			a.setUnknown(k, reason)
			a.qstats.skip(reason)
			return
		}
	} else if snap.dial == nil {
		a.qstats.skip("no_dial")
		return
	}
	if len(snap.candidates) == 0 {
		a.qstats.skip("no_candidates")
		return
	}
	if !a.comparePossible() {
		a.qstats.skip("not_compare_possible")
		return
	}
	if a.owner.liveReach.Load() != a {
		a.qstats.skip("not_live")
		return
	}
	if match := a.match(k.Host, "", 0); match != "" && match != "adaptive" {
		a.qstats.skip("not_adaptive_match")
		return
	}
	now := a.now()
	b.mu.Lock()
	if b.cancel != nil || now.Before(b.next) {
		b.mu.Unlock()
		a.qstats.skip("cooldown")
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	done := make(chan struct{})
	b.cancel = cancel
	b.done = done
	b.next = now.Add(30 * time.Second)
	b.mu.Unlock()
	a.qstats.run()
	go func() {
		defer func() {
			cancel()
			b.mu.Lock()
			b.cancel = nil
			close(done)
			b.mu.Unlock()
		}()
		if udp {
			a.compareUDPExits(ctx, k, degraded)
		} else {
			a.compareExitsMode(ctx, k, degraded)
		}
	}()
}

func (a *AdaptiveSession) compareExits(ctx context.Context, k quality.Key) {
	a.compareExitsMode(ctx, k, false)
}

func (a *AdaptiveSession) compareExitsMode(ctx context.Context, k quality.Key, degraded bool) {
	if !a.comparisonAllowed() {
		a.qstats.skip("not_compare_possible")
		return
	}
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
	targetRaw := targets[0]
	u, err := validateQualityTargetURL(targetRaw, adapter.AllowLoopback)
	if err != nil {
		return
	}
	port := 443
	if p := u.Port(); p != "" {
		if n, perr := strconv.Atoi(p); perr == nil && n > 0 && n <= 65535 {
			port = n
		}
	}
	allowedTags, pinned, ok := a.authorizeComparisonTarget(ctx, u.Hostname(), port, false, adapter.AllowLoopback, targetRaw)
	if !ok || (allowedTags != nil && !allowedTags["proxy"]) {
		return
	}
	startRev := st.Revision
	b := &a.alt
	snap := a.altSnapshot()
	if snap.dial == nil {
		return
	}
	b.mu.Lock()
	gen := b.gen
	b.mu.Unlock()
	stillCurrent := func() bool {
		if ctx.Err() != nil || a.owner.liveReach.Load() != a || a.Epoch() != uint64(k.StrategyGeneration) || a.networkID() != k.NetworkID ||
			(effectiveBool(a.switches(), automation.SwitchRespectMetered) && s.qualityTestMeteredNow()) {
			return false
		}
		cur, cerr := s.store.Load()
		return cerr == nil && cur != nil && cur.Revision == startRev
	}
	revalidate := func(tag string) (map[string]bool, bool) {
		tags, ok := a.currentComparisonAuthorization(u.Hostname(), nil, pinned, port, false, adapter.AllowLoopback, targetRaw)
		if !ok || (tags != nil && !tags[tag]) {
			return nil, false
		}
		return tags, true
	}
	genCurrent := func() bool {
		b.mu.Lock()
		defer b.mu.Unlock()
		return b.gen == gen
	}
	valid := func() bool {
		if !stillCurrent() {
			return false
		}
		b.mu.Lock()
		same := b.gen == gen
		b.mu.Unlock()
		return same
	}
	const limit int64 = 128 << 10
	// altSample — измерение выхода: полезные байты приёмника за активное
	// время (goodput), время до первого байта (RTT-прокси) и сам факт
	// подтверждённой приёмником передачи (bytesRead >= 4096).
	type altSample struct {
		ok     bool
		bps    float64
		ttfbMS float64 // время до первого байта (HTTPS), НЕ RTT
		bytes  int64
	}
	probe := func(tag string) altSample {
		freshTags, ok := revalidate(tag)
		if !ok || !valid() || (freshTags != nil && !freshTags[tag]) {
			return altSample{}
		}
		m := s.qualityTestManager()
		m.mu.Lock()
		m.budget.SetLimit(automation.BudgetBytes(a.nodeAutomation().Budget))
		if m.current != nil && m.current.state == "running" || m.comparing || !m.budget.Reserve(2*limit) {
			m.mu.Unlock()
			a.qstats.skip("tcp_budget_busy")
			return altSample{}
		}
		m.comparing = true
		m.mu.Unlock()
		timed, cancel := context.WithTimeout(ctx, 6*time.Second)
		defer cancel()
		adapter.dial = func(c context.Context, addr string) (net.Conn, error) {
			if tags, ok := revalidate(tag); !ok || (tags != nil && !tags[tag]) || !stillCurrent() {
				return nil, errors.New("policy_revoked")
			}
			return snap.dial(c, tag, addr)
		}
		start := time.Now()
		a.qstats.attempt()
		res := fetchQualityProbeAt(timed, adapter, u, limit, pinned, start)
		a.qstats.tcpResult(res.failed, res.bytesRead)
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
	now := a.now()
	reg := a.exitRegistry(now)
	regByID := make(map[string]ExitCandidate, len(reg))
	for _, rc := range reg {
		regByID[rc.NodeID] = rc
	}
	eligibleExit := func(x AlternateExit) bool {
		if a.isExplicitNode(x.ID) {
			return false
		}
		if allowedTags != nil && !allowedTags[x.Tag] {
			return false
		}
		if !a.permitsExit(x, a.now()) {
			return false
		}
		if rc, ok := regByID[x.ID]; ok {
			if !rc.Usable(a.now()) || !rc.SupportsTCP() {
				return false
			}
		} else if len(x.Protocols) > 0 && !slices.Contains(x.Protocols, "tcp") {
			return false
		}
		return true
	}
	profile := a.qualityProfile()
	// profilePath — выбор по профилю качества: quality.Rank с гистерезисом
	// (3 разных окна), порогом ≥20% и ≥5 пунктов, свежестью и минимумом
	// отсчётов; при деградации/отказе узла — ускоренный выбор (Degraded).
	profilePath := func(base altSample) {
		if profile == nil || !base.ok || !stillCurrent() {
			return
		}
		cycle := a.nextCompareCycle(k)
		generation := "g"
		if rc, ok := regByID["proxy"]; ok && rc.Generation != "" {
			generation = rc.Generation
		} else if len(reg) > 0 && reg[0].Generation != "" {
			generation = reg[0].Generation
		}
		windowID := fmt.Sprintf("%s-%d", generation, cycle)
		type measured struct {
			nodeID string
			exit   AlternateExit
			sample altSample
			n      int
		}
		var got []measured
		nSamples := func(x altSample) int {
			n := int(x.bytes / 4096)
			if n < 1 {
				n = 1
			}
			return n
		}
		got = append(got, measured{nodeID: "proxy", sample: base, n: nSamples(base)})
		// Слоты MaxReady-1 считаются по реально опрошенным пригодным
		// кандидатам, а не по индексу в списке.
		maxCands := a.nodeAutomation().Pool.MaxReady - 1
		if maxCands < 1 {
			maxCands = 1
		}
		probed := 0
		for _, x := range snap.candidates {
			if probed >= maxCands {
				break
			}
			if !eligibleExit(x) {
				continue
			}
			probed++
			sample := probe(x.Tag)
			if !sample.ok {
				continue
			}
			got = append(got, measured{nodeID: x.ID, exit: x, sample: sample, n: nSamples(sample)})
		}
		if len(got) < 2 || !stillCurrent() || !genCurrent() {
			return
		}
		b.mu.Lock()
		if b.gen != gen {
			b.mu.Unlock()
			return
		}
		if b.samples == nil {
			b.samples = map[quality.Key]map[quality.NodeID]exitSample{}
		}
		byExit := b.samples[k]
		if byExit == nil {
			byExit = map[quality.NodeID]exitSample{}
			b.samples[k] = byExit
		}
		var cands []quality.Candidate
		for _, m := range got {
			// Goodput подтверждён приёмником; RTT/jitter/loss для TCP честно
			// не измерены (unknown). OpenErrors=0 — успешное открытие пробы.
			metrics := quality.Metrics{
				Goodput:    quality.Measured(m.sample.bps),
				OpenErrors: quality.Measured(0),
			}
			prev := byExit[quality.NodeID(m.nodeID)]
			cur := exitSample{metrics: metrics, observed: a.now(), window: windowID, samples: prev.samples + m.n}
			byExit[quality.NodeID(m.nodeID)] = cur
			cands = append(cands, quality.Candidate{
				NodeID: quality.NodeID(m.nodeID), Intent: "tcp.proxy", ProbeKind: "active-goodput",
				Transport: "tcp", WindowID: windowID, Class: quality.ClassGeneral,
				ObservedAt: cur.observed, Samples: cur.samples, Metrics: cur.metrics,
			})
		}
		if b.states == nil {
			b.states = map[quality.Key]*quality.RankState{}
		}
		state := b.states[k]
		if state == nil {
			state = quality.NewRankState()
			b.states[k] = state
		}
		current := "proxy"
		var currentExit AlternateExit
		if c, found := b.choices[k]; found && a.now().Before(c.until) {
			current = c.exit.ID
			currentExit = c.exit
		}
		b.mu.Unlock()

		switchAllowed := a.switchApplyAllowed()
		needed := 3
		if degraded {
			// Подтверждённая деградация/отказ узла: ускоренный выбор без
			// трёх разных окон; порог ≥25% и минимум класса (Degraded).
			needed = 1
		}
		curGP, bestGP := candidateGoodput(cands, current)
		cfg := quality.RankConfig{
			Now: a.now(), Profile: profile, RequireWindows: !degraded, MaxAge: 5 * time.Minute,
			MinSamples: 5, NeededEvaluations: needed, MinGainPct: 20, MinGainAbs: 5,
			AllowSwitch: true, Degraded: degraded, MinGainPctDegraded: 25,
			SpeedCriteriaMet: !(bestGP > curGP) || quality.AlternativeSufficient(curGP, bestGP, quality.ClassGeneral),
			ClassMinGoodput:  quality.MinProfileGoodput(quality.ClassGeneral), State: state,
		}
		winner, changed, why := quality.Rank(quality.NodeID(current), cands, cfg)
		if !changed || string(winner) == current {
			return
		}
		var win altSample
		var winExit AlternateExit
		for _, m := range got {
			if m.nodeID == string(winner) {
				win, winExit = m.sample, m.exit
			}
		}
		if string(winner) == "proxy" {
			winExit = AlternateExit{ID: "proxy", Tag: "proxy"}
			if current == "proxy" {
				return
			}
		}
		if winExit.ID == "" {
			winExit = AlternateExit{ID: string(winner), Tag: string(winner)}
		}
		a.resolveExitDecision(ctx, k, gen, stillCurrent, switchAllowed, currentExit, winExit, "confirmed_goodput", why, degraded, false,
			map[string]any{"transport": "tcp", "current_bps": base.bps, "alternative_bps": win.bps, "current_ttfb_ms": base.ttfbMS, "alternative_ttfb_ms": win.ttfbMS, "receiver_bytes": win.bytes})
	}
	// TTFB не подменяет RTT: транспортный RTT для HTTPS здесь не измеряется
	// пассивно, поэтому RTTMS остаётся неизвестным (Metric{Valid:false}) и
	// в оценку входит только подтверждённая приёмником скорость.
	score := func(x altSample, required float64) float64 {
		v, ok := quality.Score(quality.Metrics{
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
	if profile != nil {
		profilePath(base)
		return
	}
	// Legacy-путь (профиль качества не задан): один замер, победа при
	// выигрыше ≥5 баллов и ≥20% goodput либо заметно меньшем TTFB.
	best := base
	bestScore := 0.0
	var winner AlternateExit
	maxCands := a.nodeAutomation().Pool.MaxReady - 1
	if maxCands < 1 {
		maxCands = 1
	}
	probed := 0
	for _, x := range snap.candidates {
		if probed >= maxCands {
			break
		}
		if !eligibleExit(x) {
			continue
		}
		probed++
		sample := probe(x.Tag)
		if !sample.ok {
			continue
		}
		// Общая цель для пары: 100 × min(1, goodput / цель). Оба выхода
		// оцениваются относительно одной цели (максимум пары), иначе более
		// быстрый получал бы те же 100 баллов, что и базовый.
		goal := base.bps
		if sample.bps > goal {
			goal = sample.bps
		}
		bSc := score(base, goal)
		sc := score(sample, goal)
		// Новый выход должен дать выигрыш не меньше 5 баллов и 20% по
		// goodput (скорость подтверждена приёмником) либо заметно меньший
		// TTFB при сохранённой пропускной способности. TTFB здесь только
		// порог переключения, не RTT.
		goodputGain := quality.AlternativeSufficient(base.bps, sample.bps, quality.ClassGeneral)
		ttfbGain := base.ttfbMS > 0 && sample.ttfbMS <= base.ttfbMS*0.8 && sample.bps >= base.bps*0.9
		if sc >= bSc+5 && (winner.Tag == "" || sc >= bestScore+5) && (goodputGain || ttfbGain) {
			winner = x
			best = sample
			bestScore = sc
		}
	}
	if winner.Tag == "" || !valid() {
		return
	}
	// Legacy-ветка подчиняется тем же гейтам автоматики, что и профильная:
	// при запрете (switch_node/select_path off, pinned) — только рекомендация,
	// choices не меняются и node.changed не публикуется.
	// pre=stillCurrent (без захвата alt.mu: resolveExitDecision сам держит
	// мьютекс при вызове pre и сверяет gen).
	a.resolveExitDecision(ctx, k, gen, stillCurrent, a.switchApplyAllowed(),
		AlternateExit{ID: "proxy", Tag: "proxy"}, winner, "confirmed_goodput", "legacy_goodput", false, false,
		map[string]any{"transport": "tcp", "current_bps": base.bps, "alternative_bps": best.bps, "current_ttfb_ms": base.ttfbMS, "alternative_ttfb_ms": best.ttfbMS, "receiver_bytes": best.bytes})
}

// Ключ выбора включает транспорт: подтверждение для TCP-назначения не
// действует на UDP того же IP, и наоборот. Исходный proxy остаётся резервом;
// явные маршруты обходят ранжирование.
func (a *AdaptiveSession) selectedExit(target string, udp bool) string {
	if a.altSnapshot().dial == nil || !a.mayCompare() {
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
