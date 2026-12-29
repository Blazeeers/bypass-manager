package daemon

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/domain/quality"
	"github.com/Blazeeers/bypass-manager/internal/probe/udpresponder"
	"github.com/Blazeeers/bypass-manager/internal/storage"
)

// A 128 KiB probe with at least 150 ms injected delay stays below 1 MiB/s.
// Use a reachable goal for the fast path even with race-instrumented TLS.
// The production gain thresholds and consecutive windows remain unchanged.
const p1LoopbackGoal = 2 << 20

// p1Profile — профиль качества для P1-тестов: general допускает одну
// достоверную метрику (TCP-goodput без выдуманных RTT), веса классов по
// умолчанию.
func p1Profile(goodputGoal float64) map[string]any {
	general := map[string]any{
		"required": map[string]any{"min_metrics": float64(1)},
	}
	if goodputGoal > 0 {
		general["goodput_goal_bps"] = goodputGoal
	}
	return map[string]any{
		"version": float64(1),
		"classes": map[string]any{
			"general": general,
		},
	}
}

func startP1Responder(t *testing.T, pol udpresponder.Policy) string {
	t.Helper()
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		t.Fatalf("ListenUDP: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	resp := udpresponder.NewResponder(conn, pol)
	go func() { _ = resp.Serve(ctx) }()
	t.Cleanup(func() {
		cancel()
		_ = conn.Close()
	})
	return conn.LocalAddr().String()
}

func p1Save(t *testing.T, s *Server, fn func(*storage.State)) {
	t.Helper()
	if _, err := s.store.Save(fn); err != nil {
		t.Fatal(err)
	}
}

// p1UDPDial — dial через выход для loopback-стенда: TCP-адреса идут через
// net.Dialer (с опциональной задержкой по тегу), адрес UDP-цели — в
// соответствующий ответчик по тегу выхода. Все вызовы фиксируются.
type p1UDPDial struct {
	mu        sync.Mutex
	udpTarget string
	udpByTag  map[string]string
	tcpDelay  map[string]time.Duration
	calls     []p1DialCall
}

type p1DialCall struct {
	tag, network, addr string
}

func (d *p1UDPDial) dial(ctx context.Context, tag, addr string) (net.Conn, error) {
	d.mu.Lock()
	d.calls = append(d.calls, p1DialCall{tag: tag, addr: addr})
	target := d.udpByTag[tag]
	delay := d.tcpDelay[tag]
	udpTarget := d.udpTarget
	d.mu.Unlock()
	if udpTarget != "" && addr == udpTarget {
		if target == "" {
			return nil, errP1NoUDP
		}
		ua, err := net.ResolveUDPAddr("udp4", target)
		if err != nil {
			return nil, err
		}
		return net.DialUDP("udp4", nil, ua)
	}
	if delay > 0 {
		select {
		case <-time.After(delay):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return (&net.Dialer{}).DialContext(ctx, "tcp", addr)
}

type p1Err string

func (e p1Err) Error() string { return string(e) }

const errP1NoUDP = p1Err("no udp mapping")

func (d *p1UDPDial) count(match func(p1DialCall) bool) int {
	d.mu.Lock()
	defer d.mu.Unlock()
	n := 0
	for _, c := range d.calls {
		if match(c) {
			n++
		}
	}
	return n
}

func (d *p1UDPDial) reset() {
	d.mu.Lock()
	d.calls = nil
	d.mu.Unlock()
}

// TestV3TCPSpeedVsUDPStability — A (текущий proxy) быстр по TCP, но теряет
// UDP; B медленнее по TCP, но стабилен по UDP. TCP-сравнение оставляет A,
// UDP-сравнение выбирает B; TCP-only C не участвует в UDP и не выбирается им.
func TestV3TCPSpeedVsUDPStability(t *testing.T) {
	ts, tlsConfig := qFixture(t, func(w http.ResponseWriter, r *http.Request) { w.Write(make([]byte, 128<<10)) })
	clk := newFakeQualityClock(time.Unix(degradeBaseUnix, 0).UTC())
	s, a := degradeSession(t, degradeSwitchAuto(t), clk.now, false)
	s.SetQualityTestAdapter(QualityTestAdapter{AllowLoopback: true, TLSConfig: tlsConfig})

	lossy := startP1Responder(t, udpresponder.Policy{Drop: func(seq uint32) bool { return seq%3 == 0 }})
	clean := startP1Responder(t, udpresponder.Policy{})
	d := &p1UDPDial{
		udpTarget: lossy,
		udpByTag:  map[string]string{"proxy": lossy, "alt-b": clean},
		tcpDelay:  map[string]time.Duration{"alt-b": 150 * time.Millisecond, "alt-c": 150 * time.Millisecond},
	}
	p1Save(t, s, func(st *storage.State) {
		st.Data[settingQualityTestTargets] = []any{ts.URL + "/probe.bin"}
		st.Data[settingQualityProfile] = p1Profile(0)
		st.Data[settingQualityUDPTarget] = lossy
	})
	a.ConfigureExits([]AlternateExit{
		{ID: "B", Tag: "alt-b", Protocols: []string{"tcp", "udp"}},
		{ID: "C", Tag: "alt-c", Protocols: []string{"tcp"}},
	}, d.dial)

	const target = "game.example:3478"
	tcpKey, ok := a.qualityKey(target, "proxy", false)
	if !ok {
		t.Fatal("tcp key")
	}
	for i := 0; i < 3; i++ {
		a.compareExits(context.Background(), tcpKey)
		clk.set(clk.now().Add(2 * time.Second))
	}
	if got := a.selectedExit(target, false); got != "" {
		t.Fatalf("TCP-сравнение должно оставить быстрый A (proxy), выбрано %q", got)
	}

	udpKey, ok := a.qualityKey(target, "proxy", true)
	if !ok {
		t.Fatal("udp key")
	}
	for i := 0; i < 3; i++ {
		a.compareUDPExits(context.Background(), udpKey, false)
		clk.set(clk.now().Add(2 * time.Second))
	}
	if got := a.selectedExit(target, true); got != "alt-b" {
		t.Fatalf("UDP-сравнение должно выбрать стабильный B, выбрано %q (unknown=%q)", got, a.UDPUnknownReason(udpKey))
	}
	if got := a.selectedExit(target, false); got != "" {
		t.Fatalf("UDP-решение не должно переноситься на TCP: %q", got)
	}
	if n := d.count(func(c p1DialCall) bool { return c.tag == "alt-c" && c.addr == lossy }); n != 0 {
		t.Fatalf("TCP-only C опрашивался по UDP %d раз", n)
	}
	if n := d.count(func(c p1DialCall) bool { return c.tag == "alt-b" && c.addr == lossy }); n == 0 {
		t.Fatal("UDP-проба B не шла через выход alt-b")
	}
	// Повторное TCP-сравнение после UDP-победы B не тянет B в TCP.
	for i := 0; i < 3; i++ {
		a.compareExits(context.Background(), tcpKey)
		clk.set(clk.now().Add(2 * time.Second))
	}
	if got := a.selectedExit(target, false); got != "" {
		t.Fatalf("TCP выбран по UDP-результату: %q", got)
	}
}

// TestV3UDPProbeThroughExitAndBudgets — UDP-проба идёт через указанный выход
// только на quality_udp_target; бюджет байт учитывается как BytesTx+BytesRx;
// без цели — unknown no_udp_target; при отсутствии UDP-диала — udp_unsupported;
// исчерпанный бюджет — budget_exhausted без вызова dial.
func TestV3UDPProbeThroughExitAndBudgets(t *testing.T) {
	clk := newFakeQualityClock(time.Unix(degradeBaseUnix, 0).UTC())
	s, a := degradeSession(t, degradeSwitchAuto(t), clk.now, false)
	targetAddr := startP1Responder(t, udpresponder.Policy{})
	d := &p1UDPDial{udpTarget: targetAddr, udpByTag: map[string]string{"proxy": targetAddr, "alt-b": targetAddr}}
	a.ConfigureExits([]AlternateExit{{ID: "B", Tag: "alt-b", Protocols: []string{"udp"}}}, d.dial)

	const target = "game.example:3478"
	udpKey, _ := a.qualityKey(target, "proxy", true)

	// Без цели: пробы не идут, причина no_udp_target.
	a.compareUDPExits(context.Background(), udpKey, false)
	if got := a.UDPUnknownReason(udpKey); got != reasonNoUDPTarget {
		t.Fatalf("без цели причина = %q, хотим %q", got, reasonNoUDPTarget)
	}
	if d.count(func(p1DialCall) bool { return true }) != 0 {
		t.Fatal("без цели выполнялись пробы")
	}

	// Профиль качества обязателен для UDP-сравнения (без него — пауза,
	// фиксируем валидный: тест проверяет сам механизм проб и бюджета).
	p1Save(t, s, func(st *storage.State) {
		st.Data[settingQualityUDPTarget] = map[string]any{"addr": targetAddr, "probe_id": "p1"}
		st.Data[settingQualityProfile] = p1Profile(0)
	})
	a.compareUDPExits(context.Background(), udpKey, false)
	calls := d.count(func(p1DialCall) bool { return true })
	if calls != 2 {
		t.Fatalf("dial вызовов = %d, хотим 2 (proxy + alt-b)", calls)
	}
	if n := d.count(func(c p1DialCall) bool { return c.addr != targetAddr }); n != 0 {
		t.Fatalf("%d проб ушли не на quality_udp_target (игровые адреса запрещены)", n)
	}
	// 2 пробы × 30 пакетов × (18+32) байт в каждую сторону.
	m := s.qualityTestManager()
	if used := m.budget.Used(); used != 6000 {
		t.Fatalf("учтено бюджетом %d байт, хотим 6000 (BytesTx+BytesRx двух проб)", used)
	}

	// Исчерпанный бюджет: израсходован весь лимит — резерв не проходит, dial
	// не вызывается.
	d.reset()
	m.mu.Lock()
	m.budget.Commit(m.budget.Limit())
	m.mu.Unlock()
	a.alt.mu.Lock()
	delete(a.alt.unknown, udpKey)
	a.alt.mu.Unlock()
	a.compareUDPExits(context.Background(), udpKey, false)
	if got := a.UDPUnknownReason(udpKey); got != reasonUDPBudgetDenied {
		t.Fatalf("при исчерпанном бюджете причина = %q, хотим %q", got, reasonUDPBudgetDenied)
	}
	if d.count(func(p1DialCall) bool { return true }) != 0 {
		t.Fatal("проба выполнена при исчерпанном бюджете")
	}

	// Технически невозможный UDP через выход (SOCKS-релей): udp_unsupported.
	s2, a2 := degradeSession(t, degradeSwitchAuto(t), clk.now, false)
	a2.ConfigureExitsWithUDP([]AlternateExit{{ID: "B", Tag: "alt-b", Protocols: []string{"udp"}}}, d.dial, nil)
	p1Save(t, s2, func(st *storage.State) { st.Data[settingQualityUDPTarget] = targetAddr })
	k2, _ := a2.qualityKey(target, "proxy", true)
	a2.compareUDPExits(context.Background(), k2, false)
	if got := a2.UDPUnknownReason(k2); got != reasonUDPUnsupported {
		t.Fatalf("без UDP-диала причина = %q, хотим %q", got, reasonUDPUnsupported)
	}

	// Валидация настроек: пусто — выкл, мусор — ошибка.
	for _, bad := range []any{"nohost", "host:99999", map[string]any{"addr": "x"}, 12} {
		if validatePatchField(settingQualityUDPTarget, bad) == nil {
			t.Fatalf("мусор %#v принят как quality_udp_target", bad)
		}
	}
	if err := validatePatchField(settingQualityUDPTarget, ""); err != nil {
		t.Fatalf("пустая цель должна выключать пробы: %v", err)
	}
	if err := validatePatchField(settingQualityUDPTarget, targetAddr); err != nil {
		t.Fatalf("корректная цель отклонена: %v", err)
	}
	badProfile := map[string]any{"version": float64(1), "classes": map[string]any{"general": map[string]any{"weight_rtt": float64(-1)}}}
	if validatePatchField(settingQualityProfile, badProfile) == nil {
		t.Fatal("невалидный quality_profile принят")
	}
	if err := validatePatchField(settingQualityProfile, p1Profile(0)); err != nil {
		t.Fatalf("корректный профиль отклонён: %v", err)
	}
}

// TestV4StablePingThenBandwidthDrop — A (proxy) стабилен по ping, затем
// goodput падает 8МиБ/с → 1024Б/с на 60с: классификатор даёт KindDegraded,
// evaluateQuality запускает ускоренный выбор (Degraded=true, одно окно) —
// новый TCP-поток получает B, уже открытый поток остаётся на A (Plan
// вызывается только для новых потоков; открытые соединения не перепланируются).
func TestV4StablePingThenBandwidthDrop(t *testing.T) {
	ts, tlsConfig := qFixture(t, func(w http.ResponseWriter, r *http.Request) { w.Write(make([]byte, 128<<10)) })
	clk := newFakeQualityClock(time.Unix(degradeBaseUnix, 0).UTC())
	s, a := degradeSession(t, degradeSwitchAuto(t), clk.now, false)
	s.SetQualityTestAdapter(QualityTestAdapter{AllowLoopback: true, TLSConfig: tlsConfig})

	var slowProxy atomic.Bool
	udpTarget := startP1Responder(t, udpresponder.Policy{})
	d := &p1UDPDial{udpTarget: udpTarget, udpByTag: map[string]string{"proxy": udpTarget, "alt-b": udpTarget}}
	baseDial := d.dial
	a.ConfigureExits([]AlternateExit{{ID: "B", Tag: "alt-b", Protocols: []string{"tcp"}}}, func(ctx context.Context, tag, addr string) (net.Conn, error) {
		if tag == "proxy" && addr != udpTarget && slowProxy.Load() {
			select {
			case <-time.After(300 * time.Millisecond):
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		return baseDial(ctx, tag, addr)
	})
	p1Save(t, s, func(st *storage.State) {
		st.Data[settingQualityTestTargets] = []any{ts.URL + "/probe.bin"}
		st.Data[settingQualityProfile] = p1Profile(p1LoopbackGoal)
	})

	const target = "video.example:443"
	// Открытый поток на A (proxy): его upstream закреплён на момент CONNECT.
	a.Flows = func() []ConnectionInfo {
		return []ConnectionInfo{{FlowID: 1, Epoch: a.Epoch(), Target: target, Upstream: "proxy", RX: 1024, TX: 1 << 20}}
	}
	key, ok := a.qualityKey(target, "proxy", false)
	if !ok {
		t.Fatal("key")
	}
	tr := a.qualityTracker()
	start := clk.now()
	t1 := feedDownload(t, clk, tr, key, start, 35, 8*1024*1024, true)
	a.evaluateQuality(t1)
	if snap := a.classifier.Snapshot(key, quality.DirDownload).State; snap == quality.StateDegraded {
		t.Fatalf("до падения состояние degraded")
	}
	// Падение до 1024 Б/с на 60 секунд: классификатор подтверждает деградацию.
	slowProxy.Store(true)
	t2 := feedDownload(t, clk, tr, key, t1, 60, 1024, true)
	a.evaluateQuality(t2)

	// Ускоренный выбор идёт в горутине замера; ждём применения.
	deadline := time.Now().Add(6 * time.Second)
	for a.selectedExit(target, false) != "alt-b" && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if got := a.selectedExit(target, false); got != "alt-b" {
		t.Fatalf("после падения goodput новый TCP-поток не выбран B: %q", got)
	}
	// Новый поток (PlanFlow) получает B в разрешённых выходах.
	_, allowed, _ := a.PlanFlow(2, target, false)
	found := false
	for _, p := range allowed {
		if p == "alt-b" {
			found = true
		}
	}
	if !found {
		t.Fatalf("новый поток не получил B: allowed=%v", allowed)
	}
	// Открытый поток 1 остаётся на A: его upstream не переписан, lease на A жив.
	if flows := a.Flows(); len(flows) != 1 || flows[0].Upstream != "proxy" {
		t.Fatalf("открытый поток изменил путь: %+v", flows)
	}
	if got := a.selectedExit("other.example:443", false); got != "" {
		t.Fatalf("выбор вышел за пределы ключа: %q", got)
	}
}

// TestV5AutoForbiddenStaleSamplesBadChannelsNetworkChange — запрет автосмены
// (pinned/switchAllowed=false) даёт рекомендацию без применения; устаревшие
// образцы не влияют; одинаково плохие каналы оставляют текущий; смена
// поколения (stop/настройки/сеть) во время пробы отбрасывает поздний
// результат и не меняет choices.
func TestV5AutoForbiddenStaleSamplesBadChannelsNetworkChange(t *testing.T) {
	t.Run("forbidden_recommend_only", func(t *testing.T) {
		ts, tlsConfig := qFixture(t, func(w http.ResponseWriter, r *http.Request) { w.Write(make([]byte, 128<<10)) })
		clk := newFakeQualityClock(time.Unix(degradeBaseUnix, 0).UTC())
		s, a := degradeSession(t, degradeSwitchAuto(t), clk.now, false)
		s.SetQualityTestAdapter(QualityTestAdapter{AllowLoopback: true, TLSConfig: tlsConfig})
		d := &p1UDPDial{tcpDelay: map[string]time.Duration{"proxy": 150 * time.Millisecond}}
		p1Save(t, s, func(st *storage.State) {
			st.Data[settingQualityTestTargets] = []any{ts.URL + "/probe.bin"}
			st.Data[settingQualityProfile] = p1Profile(p1LoopbackGoal)
		})
		a.ConfigureExits([]AlternateExit{{ID: "B", Tag: "alt-b", Protocols: []string{"tcp"}}}, d.dial)
		a.nr.pinned = "A" // ручной выбор узла: автосмена запрещена
		sub, err := s.bus.Subscribe(s.bus.LatestSeq(), 64)
		if err != nil {
			t.Fatal(err)
		}
		defer s.bus.Unsubscribe(sub)
		const target = "pinned.example:443"
		k, _ := a.qualityKey(target, "proxy", false)
		for i := 0; i < 3; i++ {
			a.compareExits(context.Background(), k)
			clk.set(clk.now().Add(2 * time.Second))
		}
		if got := a.selectedExit(target, false); got != "" {
			t.Fatalf("при pinned применена смена: %q", got)
		}
		a.alt.mu.Lock()
		rec, has := a.alt.recommend[k]
		st := a.alt.states[k]
		var dbg string
		if st != nil {
			dbg = fmt.Sprintf("%+v", *st)
		}
		smp := len(a.alt.samples[k])
		var smpD string
		for id, s := range a.alt.samples[k] {
			smpD += fmt.Sprintf("%s:%v/%d ", id, s.metrics, s.samples)
		}
		a.alt.mu.Unlock()
		if !has || rec.Exit.Tag != "alt-b" {
			t.Fatalf("рекомендация не зафиксирована: %+v state{%s} samples=%d %s", rec, dbg, smp, smpD)
		}
		evs := busEvents(sub)
		if len(eventsOfType(evs, "node.recommended")) == 0 {
			t.Fatal("нет события node.recommended")
		}
		if n := len(eventsOfType(evs, "node.changed")); n != 0 {
			t.Fatalf("node.changed при запрете = %d, хотим 0", n)
		}
	})

	t.Run("stale_samples_ignored", func(t *testing.T) {
		base := time.Unix(degradeBaseUnix, 0).UTC()
		clk := newFakeQualityClock(base)
		_, a := degradeSession(t, degradeSwitchAuto(t), clk.now, false)
		k, _ := a.qualityKey("stale.example:53", "proxy", true)
		tr := a.qualityTracker()
		tr.OnUDPObservation(k, quality.UDPObservation{RTTMS: 5, JitterMS: 0.5, Loss: 0, Pairs: 30, Sent: 30, Received: 30})
		now := clk.now()
		if m, ok := tr.Quality(k, now); !ok || !m.RTTMS.Valid || !m.Loss.Valid {
			t.Fatalf("свежие UDP-метрики недостоверны: %+v ok=%v", m, ok)
		}
		// Старше Freshness (120 с): метрики невалидны, старое наблюдение не влияет.
		later := now.Add(121 * time.Second)
		if m, _ := tr.Quality(k, later); m.RTTMS.Valid || m.JitterMS.Valid || m.Loss.Valid {
			t.Fatalf("устаревшие UDP-метрики остались валидными: %+v", m)
		}
		// Rank: образец старше MaxAge не участвует.
		p := quality.DefaultProfile()
		cfg := quality.RankConfig{
			Now: later, Profile: &p, RequireWindows: true, AllowSwitch: true,
			State: quality.NewRankState(), MinGainAbs: 5, MinGainPct: 20,
		}
		cur := quality.Candidate{NodeID: "proxy", Intent: "i", ProbeKind: "k", Transport: "udp", WindowID: "w4",
			ObservedAt: later, Samples: 30, Metrics: quality.Metrics{RTTMS: quality.Measured(100), JitterMS: quality.Measured(30), Loss: quality.Measured(0.04)}}
		chall := quality.Candidate{NodeID: "B", Intent: "i", ProbeKind: "k", Transport: "udp", WindowID: "w4",
			ObservedAt: later.Add(-6 * time.Minute), Samples: 30, Metrics: quality.Metrics{RTTMS: quality.Measured(5), JitterMS: quality.Measured(0.5), Loss: quality.Measured(0)}}
		if w, changed, _ := quality.Rank("proxy", []quality.Candidate{cur, chall}, cfg); changed || w != "proxy" {
			t.Fatalf("устаревший претендент выиграл: %q changed=%v", w, changed)
		}
	})

	t.Run("equal_bad_channels_keep_current", func(t *testing.T) {
		now := time.Unix(degradeBaseUnix, 0).UTC()
		p := quality.DefaultProfile()
		state := quality.NewRankState()
		bad := quality.Metrics{RTTMS: quality.Measured(190), JitterMS: quality.Measured(75), Loss: quality.Measured(0.049)}
		for i := 0; i < 4; i++ {
			cfg := quality.RankConfig{
				Now: now, Profile: &p, RequireWindows: true, AllowSwitch: true, State: state,
				MinGainAbs: 5, MinGainPct: 20,
			}
			cands := []quality.Candidate{
				{NodeID: "proxy", Intent: "i", ProbeKind: "k", Transport: "udp", WindowID: "w" + string(rune('a'+i)), ObservedAt: now, Samples: 30, Metrics: bad},
				{NodeID: "B", Intent: "i", ProbeKind: "k", Transport: "udp", WindowID: "w" + string(rune('a'+i)), ObservedAt: now, Samples: 30, Metrics: bad},
			}
			w, changed, why := quality.Rank("proxy", cands, cfg)
			if changed || w != "proxy" {
				t.Fatalf("при равных плохих каналах смена: %q %s", w, why)
			}
		}
	})

	t.Run("stop_and_network_change_drop_late_result", func(t *testing.T) {
		ts, tlsConfig := qFixture(t, func(w http.ResponseWriter, r *http.Request) { w.Write(make([]byte, 128<<10)) })
		clk := newFakeQualityClock(time.Unix(degradeBaseUnix, 0).UTC())
		s, a := degradeSession(t, degradeSwitchAuto(t), clk.now, false)
		s.SetQualityTestAdapter(QualityTestAdapter{AllowLoopback: true, TLSConfig: tlsConfig})
		entered := make(chan struct{}, 4)
		release := make(chan struct{})
		var once sync.Once
		dial := func(ctx context.Context, tag, addr string) (net.Conn, error) {
			once.Do(func() { entered <- struct{}{} })
			select {
			case <-release:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			return (&net.Dialer{}).DialContext(ctx, "tcp", addr)
		}
		p1Save(t, s, func(st *storage.State) {
			st.Data[settingQualityTestTargets] = []any{ts.URL + "/probe.bin"}
			st.Data[settingQualityProfile] = p1Profile(0)
		})
		a.ConfigureExits([]AlternateExit{{ID: "B", Tag: "alt-b", Protocols: []string{"tcp"}}}, dial)
		const target = "late.example:443"
		k, _ := a.qualityKey(target, "proxy", false)
		done := make(chan struct{})
		go func() {
			a.compareExits(context.Background(), k)
			close(done)
		}()
		select {
		case <-entered:
		case <-time.After(3 * time.Second):
			t.Fatal("проба не началась")
		}
		// Смена поколения (stopComparison вызывается при смене сети/настроек)
		// и сброс состояний во время активной пробы.
		a.resetRankStates()
		a.stopComparison()
		close(release)
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Fatal("проба не завершилась после отмены")
		}
		a.alt.mu.Lock()
		choices := len(a.alt.choices)
		samples := len(a.alt.samples)
		recs := len(a.alt.recommend)
		a.alt.mu.Unlock()
		if choices != 0 || samples != 0 || recs != 0 {
			t.Fatalf("поздний результат старого generation принят: choices=%d samples=%d recommend=%d", choices, samples, recs)
		}
		if got := a.selectedExit(target, false); got != "" {
			t.Fatalf("выбор изменился после stop: %q", got)
		}
		// Смена NetworkKey: ключ старой сети не проходит проверку сети.
		a.ConfigureExits([]AlternateExit{{ID: "B", Tag: "alt-b", Protocols: []string{"tcp"}}}, func(ctx context.Context, tag, addr string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "tcp", addr)
		})
		a.network.Store("other-network")
		a.compareExits(context.Background(), k)
		if got := a.selectedExit(target, false); got != "" {
			t.Fatalf("выбор применён для старой сети: %q", got)
		}
	})
}

// TestRankThreeDifferentWindows — три вызова с одним WindowID = одно
// наблюдение; три разных окна → переключение только при ≥20% и ≥5 баллах;
// равенство оставляет текущий.
func TestRankThreeDifferentWindows(t *testing.T) {
	now := time.Unix(degradeBaseUnix, 0).UTC()
	p := quality.DefaultProfile()
	state := quality.NewRankState()
	baseMetrics := quality.Metrics{RTTMS: quality.Measured(120), JitterMS: quality.Measured(40), Loss: quality.Measured(0.04)}
	// B лучше: RTT 30, jitter 5, loss 0 → оценка сильно выше, ≥20% и ≥5 пунктов.
	better := quality.Metrics{RTTMS: quality.Measured(30), JitterMS: quality.Measured(5), Loss: quality.Measured(0)}
	rank := func(win string, bMetrics quality.Metrics) (quality.NodeID, bool, string) {
		cfg := quality.RankConfig{Now: now, Profile: &p, RequireWindows: true, AllowSwitch: true, State: state, NeededEvaluations: 3, MinGainPct: 20, MinGainAbs: 5}
		cands := []quality.Candidate{
			{NodeID: "proxy", Intent: "i", ProbeKind: "k", Transport: "udp", WindowID: win, ObservedAt: now, Samples: 30, Metrics: baseMetrics},
			{NodeID: "B", Intent: "i", ProbeKind: "k", Transport: "udp", WindowID: win, ObservedAt: now, Samples: 30, Metrics: bMetrics},
		}
		return quality.Rank("proxy", cands, cfg)
	}
	// Одно и то же окно три раза — одно наблюдение, смены нет.
	for i := 0; i < 3; i++ {
		if w, changed, _ := rank("same-win", better); changed || w != "proxy" {
			t.Fatalf("одно окно %d: смена %q", i, w)
		}
	}
	// Три разных окна — смена только на третьем (свежая память гистерезиса).
	state = quality.NewRankState()
	if w, changed, why := rank("w1", better); changed || w != "proxy" {
		t.Fatalf("w1: смена %q (%s)", w, why)
	}
	if w, changed, why := rank("w2", better); changed || w != "proxy" {
		t.Fatalf("w2: смена %q (%s)", w, why)
	}
	if w, changed, why := rank("w3", better); !changed || w != "B" {
		t.Fatalf("w3: нет смены на B: %q changed=%v (%s)", w, changed, why)
	}
	// Равенство → остаётся текущий.
	state2 := quality.NewRankState()
	for i := 0; i < 4; i++ {
		cfg := quality.RankConfig{Now: now, Profile: &p, RequireWindows: true, AllowSwitch: true, State: state2, MinGainPct: 20, MinGainAbs: 5}
		win := "e" + string(rune('a'+i))
		cands := []quality.Candidate{
			{NodeID: "proxy", Intent: "i", ProbeKind: "k", Transport: "udp", WindowID: win, ObservedAt: now, Samples: 30, Metrics: baseMetrics},
			{NodeID: "B", Intent: "i", ProbeKind: "k", Transport: "udp", WindowID: win, ObservedAt: now, Samples: 30, Metrics: baseMetrics},
		}
		if w, changed, why := quality.Rank("proxy", cands, cfg); changed || w != "proxy" {
			t.Fatalf("равенство: смена %q changed=%v (%s)", w, changed, why)
		}
	}
	// Недостаточный выигрыш (<20% и/или <5 пунктов) → текущий.
	state3 := quality.NewRankState()
	cfg := quality.RankConfig{Now: now, Profile: &p, RequireWindows: true, AllowSwitch: true, State: state3, MinGainPct: 20, MinGainAbs: 5}
	almost := quality.Metrics{RTTMS: quality.Measured(118), JitterMS: quality.Measured(39), Loss: quality.Measured(0.04)}
	for i := 0; i < 4; i++ {
		win := "a" + string(rune('a'+i))
		cands := []quality.Candidate{
			{NodeID: "proxy", Intent: "i", ProbeKind: "k", Transport: "udp", WindowID: win, ObservedAt: now, Samples: 30, Metrics: baseMetrics},
			{NodeID: "B", Intent: "i", ProbeKind: "k", Transport: "udp", WindowID: win, ObservedAt: now, Samples: 30, Metrics: almost},
		}
		if w, changed, _ := quality.Rank("proxy", cands, cfg); changed || w != "proxy" {
			t.Fatalf("малый выигрыш: смена %q", w)
		}
	}
}
