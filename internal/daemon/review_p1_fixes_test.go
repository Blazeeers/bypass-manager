package daemon

import (
	"context"
	"net"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/domain/automation"
	"github.com/Blazeeers/bypass-manager/internal/domain/config"
	"github.com/Blazeeers/bypass-manager/internal/probe/udpresponder"
	"github.com/Blazeeers/bypass-manager/internal/protocol"
	"github.com/Blazeeers/bypass-manager/internal/storage"
)

// reviewServiceRoute — ServiceRoute из конфигурации, собранной по
// действующему (применённому) маршруту.
func reviewServiceRoute(t *testing.T, s *Server, id string) (config.ServiceRoute, bool) {
	t.Helper()
	st, err := s.store.Load()
	if err != nil {
		t.Fatal(err)
	}
	in, err := s.buildRoutingInput(st, s.effectiveRouting(st))
	if err != nil {
		t.Fatal(err)
	}
	for _, sr := range in.ServiceRoutes {
		if sr.ID == id {
			return sr, true
		}
	}
	return config.ServiceRoute{}, false
}

// TestReviewGroupConfigUsesAppliedPathInGrace (#1): reconfigure из-за группы A
// (намерение пользователя) не должен досрочно переводить группу B из grace на
// желаемый путь: конфиг B остаётся на Applied; после истечения grace и
// следующего reconfigure B переходит на Desired.
func TestReviewGroupConfigUsesAppliedPathInGrace(t *testing.T) {
	s, _, restarts := plannerServer(t)
	s.SetDPIController(&fakeDPI{observed: "stopped"})
	now := time.Now()
	plannerNow(s, now)
	s.routingTick() // zapret off: youtube и discord расходятся, таймер стартует
	b := s.loadPlanBudget()
	if b.Groups["youtube"].MismatchMS == 0 || b.Groups["discord"].MismatchMS == 0 {
		t.Fatalf("нет расхождения групп: %+v", b.Groups)
	}

	// A (youtube) — намерение пользователя: сразу vpn; B (discord) ещё в grace.
	patchSetting(t, s, "op-review-group-a", map[string]any{"youtube_via_vpn": true})
	plannerNow(s, now.Add(10*time.Second))
	s.routingTick()
	if *restarts != 1 {
		t.Fatalf("reconfigure = %d, хотим 1", *restarts)
	}
	d, ok := s.routingAdvisorLast()
	if !ok {
		t.Fatal("нет решения планировщика")
	}
	if d.Groups["youtube"] != "vpn" || d.Groups["discord"] != "pending" {
		t.Fatalf("решение: youtube=%q discord=%q, хотим vpn/pending", d.Groups["youtube"], d.Groups["discord"])
	}
	b = s.loadPlanBudget()
	dc := b.Groups["discord"]
	if dc.Applied != "zapret" || dc.Desired != "vpn" {
		t.Fatalf("discord state = %+v, хотим Applied=zapret Desired=vpn", dc)
	}
	if sr, found := reviewServiceRoute(t, s, "youtube"); !found || sr.Path != "proxy" {
		t.Fatalf("youtube ServiceRoute = %+v (found=%v), хотим proxy", sr, found)
	}
	if sr, found := reviewServiceRoute(t, s, "discord"); !found || sr.Path != "direct" {
		t.Fatalf("discord в grace получил ServiceRoute %+v (found=%v), хотим direct (Applied=zapret)", sr, found)
	}

	// Grace истёк: discord применяет Desired (vpn) отдельным reconfigure.
	plannerNow(s, now.Add(50*time.Second))
	s.routingTick()
	if *restarts != 2 {
		t.Fatalf("reconfigure = %d, хотим 2", *restarts)
	}
	b = s.loadPlanBudget()
	if dc := b.Groups["discord"]; dc.Applied != "vpn" || dc.Desired != "vpn" || dc.MismatchMS != 0 {
		t.Fatalf("discord после grace = %+v, хотим Applied=Desired=vpn", dc)
	}
	if sr, found := reviewServiceRoute(t, s, "discord"); !found || sr.Path != "proxy" {
		t.Fatalf("discord после grace ServiceRoute = %+v (found=%v), хотим proxy", sr, found)
	}
}

// TestReviewLegacyExitRespectsAutomationGates (#2): legacy-ветка TCP
// (profile=nil) при запрете автосмены (switch_node/select_path off, pinned)
// даёт только рекомендацию: choices и node.changed не меняются.
func TestReviewLegacyExitRespectsAutomationGates(t *testing.T) {
	ts, tlsConfig := qFixture(t, func(w http.ResponseWriter, r *http.Request) { w.Write(make([]byte, 128<<10)) })
	cases := []struct {
		name   string
		auto   automation.Settings
		pinned bool
	}{
		{"switch_node_off", degradeAuto(t, map[string]any{"ask_before_switch": false, "switch_node": false}), false},
		{"select_path_off", degradeAuto(t, map[string]any{"ask_before_switch": false, "select_path": false}), false},
		{"pinned", degradeSwitchAuto(t), true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			clk := newFakeQualityClock(time.Unix(degradeBaseUnix, 0).UTC())
			s, a := degradeSession(t, tc.auto, clk.now, false)
			s.SetQualityTestAdapter(QualityTestAdapter{AllowLoopback: true, TLSConfig: tlsConfig})
			d := &p1UDPDial{tcpDelay: map[string]time.Duration{"proxy": 150 * time.Millisecond}}
			p1Save(t, s, func(st *storage.State) {
				st.Data[settingQualityTestTargets] = []any{ts.URL + "/probe.bin"}
				// quality_profile не задан — legacy-ветка сравнения.
			})
			a.ConfigureExits([]AlternateExit{{ID: "B", Tag: "alt-b", Protocols: []string{"tcp"}}}, d.dial)
			if tc.pinned {
				a.nr.pinned = "A"
			}
			sub, err := s.bus.Subscribe(s.bus.LatestSeq(), 64)
			if err != nil {
				t.Fatal(err)
			}
			defer s.bus.Unsubscribe(sub)
			const target = "legacy-gate.example:443"
			k, ok := a.qualityKey(target, "proxy", false)
			if !ok {
				t.Fatal("key")
			}
			a.compareExits(context.Background(), k)
			if got := a.selectedExit(target, false); got != "" {
				t.Fatalf("при запрете применена смена: %q", got)
			}
			a.alt.mu.Lock()
			_, hasChoice := a.alt.choices[k]
			rec, hasRec := a.alt.recommend[k]
			a.alt.mu.Unlock()
			if hasChoice {
				t.Fatal("choices изменены при запрете автосмены")
			}
			if !hasRec || rec.Exit.Tag != "alt-b" {
				t.Fatalf("рекомендация не зафиксирована: %+v", rec)
			}
			evs := busEvents(sub)
			if len(eventsOfType(evs, "node.recommended")) == 0 {
				t.Fatal("нет события node.recommended")
			}
			if n := len(eventsOfType(evs, "node.changed")); n != 0 {
				t.Fatalf("node.changed при запрете = %d, хотим 0", n)
			}
		})
	}
}

// TestReviewUDPExplicitWithoutProtocols (#3): узел каталога {"udp":true} без
// protocols в реестре выходов поддерживает UDP (как и в пуле узлов).
func TestReviewUDPExplicitWithoutProtocols(t *testing.T) {
	_, a, _, _ := newRouterSession(t, routerOpts{
		auto: degradeSwitchAuto(t),
		catalog: []any{
			map[string]any{"id": "B", "name": "B", "endpoint": "127.0.0.1:1", "udp": true},
			map[string]any{"id": "C", "name": "C", "endpoint": "127.0.0.1:1"},
		},
	})
	byID := map[string]ExitCandidate{}
	for _, c := range a.exitRegistry(a.now()) {
		byID[c.NodeID] = c
	}
	b, ok := byID["B"]
	if !ok {
		t.Fatalf("B нет в реестре выходов: %+v", byID)
	}
	if !b.SupportsUDP() {
		t.Fatalf("B (udp:true без protocols): transports=%v, хотим UDP", b.Transports)
	}
	if !b.SupportsTCP() {
		t.Fatalf("B (udp:true без protocols): transports=%v, хотим TCP+UDP", b.Transports)
	}
	if c, ok := byID["C"]; ok && c.SupportsUDP() {
		t.Fatalf("C без udp:true получил UDP: transports=%v", c.Transports)
	}
}

// TestReviewCandidateLimitCountsProbed (#4): при MaxReady=2 первый кандидат,
// непригодный для TCP, не съедает слот — второй пригодный пробивается (и в
// профильной, и в legacy-ветке).
func TestReviewCandidateLimitCountsProbed(t *testing.T) {
	ts, tlsConfig := qFixture(t, func(w http.ResponseWriter, r *http.Request) { w.Write(make([]byte, 128<<10)) })
	for _, withProfile := range []bool{true, false} {
		name := "legacy"
		if withProfile {
			name = "profile"
		}
		t.Run(name, func(t *testing.T) {
			clk := newFakeQualityClock(time.Unix(degradeBaseUnix, 0).UTC())
			s, a := degradeSession(t, degradeSwitchAuto(t), clk.now, false)
			s.SetQualityTestAdapter(QualityTestAdapter{AllowLoopback: true, TLSConfig: tlsConfig})
			d := &p1UDPDial{tcpDelay: map[string]time.Duration{"proxy": 150 * time.Millisecond}}
			p1Save(t, s, func(st *storage.State) {
				st.Data[settingQualityTestTargets] = []any{ts.URL + "/probe.bin"}
				if withProfile {
					st.Data[settingQualityProfile] = p1Profile(p1LoopbackGoal)
				}
			})
			a.ConfigureExits([]AlternateExit{
				{ID: "X", Tag: "alt-x", Protocols: []string{"udp"}}, // непригоден для TCP
				{ID: "B", Tag: "alt-b", Protocols: []string{"tcp"}},
			}, d.dial)
			const target = "second-eligible.example:443"
			k, ok := a.qualityKey(target, "proxy", false)
			if !ok {
				t.Fatal("key")
			}
			a.compareExitsMode(context.Background(), k, true)
			if n := d.count(func(c p1DialCall) bool { return c.tag == "alt-x" }); n != 0 {
				t.Fatalf("непригодный X опрашивался %d раз", n)
			}
			if n := d.count(func(c p1DialCall) bool { return c.tag == "alt-b" }); n == 0 {
				t.Fatal("второй пригодный кандидат B не пробирован (слот съел индекс X)")
			}
			if got := a.selectedExit(target, false); got != "alt-b" {
				t.Fatalf("выбран %q, хотим alt-b", got)
			}
		})
	}
}

// TestReviewUDPProfileMissingNoProbes (#6): без quality_profile или с битым
// профилем UDP-пробы не планируются и не идут (dial=0), unknown содержит
// причину no_profile/invalid_profile.
func TestReviewUDPProfileMissingNoProbes(t *testing.T) {
	invalid := map[string]any{"version": float64(1), "classes": map[string]any{
		"general": map[string]any{"weight_rtt": float64(-1)},
	}}
	cases := []struct {
		name    string
		profile any
		want    string
	}{
		{"absent", nil, reasonNoProfile},
		{"invalid", invalid, reasonInvalidProfile},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			clk := newFakeQualityClock(time.Unix(degradeBaseUnix, 0).UTC())
			s, a := degradeSession(t, degradeSwitchAuto(t), clk.now, false)
			targetAddr := startP1Responder(t, udpresponder.Policy{})
			d := &p1UDPDial{udpTarget: targetAddr, udpByTag: map[string]string{"proxy": targetAddr, "alt-b": targetAddr}}
			a.ConfigureExits([]AlternateExit{{ID: "B", Tag: "alt-b", Protocols: []string{"udp"}}}, d.dial)
			p1Save(t, s, func(st *storage.State) {
				st.Data[settingQualityUDPTarget] = targetAddr
				if tc.profile != nil {
					st.Data[settingQualityProfile] = tc.profile
				}
			})
			const target = "no-profile.example:3478"
			k, _ := a.qualityKey(target, "proxy", true)

			// Планировщик (scheduleCompare) не запускает пробу.
			a.compareVPNMode(k, false)
			if got := a.UDPUnknownReason(k); got != tc.want {
				t.Fatalf("unknown после compareVPNMode = %q, хотим %q", got, tc.want)
			}
			if n := d.count(func(p1DialCall) bool { return true }); n != 0 {
				t.Fatalf("пробы пошли без валидного профиля: dial=%d", n)
			}

			// Прямой вызов сравнения — та же причина, ни одного dial.
			a.alt.mu.Lock()
			delete(a.alt.unknown, k)
			a.alt.mu.Unlock()
			a.compareUDPExits(context.Background(), k, false)
			if got := a.UDPUnknownReason(k); got != tc.want {
				t.Fatalf("unknown после compareUDPExits = %q, хотим %q", got, tc.want)
			}
			if n := d.count(func(p1DialCall) bool { return true }); n != 0 {
				t.Fatalf("compareUDPExits выполнил пробы без профиля: dial=%d", n)
			}
		})
	}
}

// TestReviewDegradedRespectsRotationBudget (#7): KindDegraded (падение
// скорости) не urgent — после исчерпания лимита ротации смена не
// применяется; подтверждённый обрыв (urgent=true) применяется сразу.
func TestReviewDegradedRespectsRotationBudget(t *testing.T) {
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
	sub, err := s.bus.Subscribe(s.bus.LatestSeq(), 64)
	if err != nil {
		t.Fatal(err)
	}
	defer s.bus.Unsubscribe(sub)

	targets := []string{"deg1.example:443", "deg2.example:443", "deg3.example:443"}
	for _, target := range targets {
		k, ok := a.qualityKey(target, "proxy", false)
		if !ok {
			t.Fatal("key")
		}
		a.compareExitsMode(context.Background(), k, true)
	}
	// Первые две деградации в лимите (MaxNodeRotations=2), третья — нет.
	if got := a.selectedExit(targets[0], false); got != "alt-b" {
		t.Fatalf("deg1: выбрано %q, хотим alt-b", got)
	}
	if got := a.selectedExit(targets[1], false); got != "alt-b" {
		t.Fatalf("deg2: выбрано %q, хотим alt-b", got)
	}
	if got := a.selectedExit(targets[2], false); got != "" {
		t.Fatalf("deg3 при исчерпанном лимите ротации применена: %q", got)
	}
	if n := len(eventsOfType(busEvents(sub), "node.changed")); n != 2 {
		t.Fatalf("node.changed после 3 деградаций = %d, хотим 2", n)
	}

	// Подтверждённый обрыв (urgent=true) лимитом не ограничен: применяется сразу.
	a.alt.mu.Lock()
	gen := a.alt.gen
	a.alt.mu.Unlock()
	const urgentTarget = "outage.example:443"
	ku, _ := a.qualityKey(urgentTarget, "proxy", false)
	a.resolveExitDecision(context.Background(), ku, gen, nil, true,
		AlternateExit{ID: "proxy", Tag: "proxy"}, AlternateExit{ID: "B", Tag: "alt-b"},
		"confirmed_outage", "node_down", false, true, nil)
	if got := a.selectedExit(urgentTarget, false); got != "alt-b" {
		t.Fatalf("обрыв (urgent) не применён сразу: %q", got)
	}
}

// TestReviewRollbackAfterFailedReconfigure: неудачный reconfigure
// (restart_failed) оставляет Applied прежним (pending), а после backoff и
// grace Desired применяется без обхода гистерезиса.
func TestReviewRollbackAfterFailedReconfigure(t *testing.T) {
	s, _, _ := plannerServer(t)
	s.SetDPIController(&fakeDPI{observed: "stopped"})
	attempts, fail := 0, true
	s.routingRestartFn = func(map[string]any) (map[string]any, *protocol.Error) {
		attempts++
		if fail {
			fail = false
			return nil, protocol.InternalError("тестовый отказ")
		}
		// успех подтверждает кандидата так же, как боевой путь
		return map[string]any{"ok": true}, nil
	}
	now := time.Now()
	plannerNow(s, now)
	s.routingTick() // расхождение, таймер стартует
	plannerNow(s, now.Add(45*time.Second))
	s.routingTick() // попытка 1 — отказ
	if attempts != 1 {
		t.Fatalf("attempts = %d, хотим 1", attempts)
	}
	b := s.loadPlanBudget()
	if b.LastReason != "restart_failed" {
		t.Fatalf("last_reason = %q, хотим restart_failed", b.LastReason)
	}
	if dc := b.Groups["discord"]; dc.Applied != "zapret" || dc.Desired != "vpn" {
		t.Fatalf("после отказа discord state = %+v, хотим Applied=zapret Desired=vpn", dc)
	}
	d, _ := s.routingAdvisorLast()
	if d.Groups["discord"] != "pending" {
		t.Fatalf("после отказа discord decision = %q, хотим pending", d.Groups["discord"])
	}
	if sr, found := reviewServiceRoute(t, s, "discord"); !found || sr.Path != "direct" {
		t.Fatalf("после отказа discord ServiceRoute = %+v, хотим direct", sr)
	}

	// Тик сразу после отказа — в пределах backoff: попытки нет, grace идёт заново.
	plannerNow(s, now.Add(50*time.Second))
	s.routingTick()
	if attempts != 1 {
		t.Fatalf("attempts в пределах backoff = %d, хотим 1", attempts)
	}
	// +45 с от нового отсчёта гистерезиса — Desired применяется.
	plannerNow(s, now.Add(95*time.Second))
	s.routingTick()
	if attempts != 2 {
		t.Fatalf("attempts после grace = %d, хотим 2", attempts)
	}
	b = s.loadPlanBudget()
	if dc := b.Groups["discord"]; dc.Applied != "vpn" || dc.Desired != "vpn" {
		t.Fatalf("после повтора discord state = %+v, хотим Applied=Desired=vpn", dc)
	}
	if sr, found := reviewServiceRoute(t, s, "discord"); !found || sr.Path != "proxy" {
		t.Fatalf("после повтора discord ServiceRoute = %+v, хотим proxy", sr)
	}
}

// TestReviewLateResultAfterNetworkChangeAndConfigureExits: смена сети ПОСЛЕ
// старта пробы (до её завершения), а также ConfigureExits (старый gen)
// отбрасывают поздний результат — и для TCP, и для UDP пробы.
func TestReviewLateResultAfterNetworkChangeAndConfigureExits(t *testing.T) {
	t.Run("tcp_network_change_mid_probe", func(t *testing.T) {
		ts, tlsConfig := qFixture(t, func(w http.ResponseWriter, r *http.Request) { w.Write(make([]byte, 128<<10)) })
		clk := newFakeQualityClock(time.Unix(degradeBaseUnix, 0).UTC())
		s, a := degradeSession(t, degradeSwitchAuto(t), clk.now, false)
		s.SetQualityTestAdapter(QualityTestAdapter{AllowLoopback: true, TLSConfig: tlsConfig})
		entered := make(chan struct{}, 1)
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
		const target = "late-net.example:443"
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
		// Смена сети во время пробы: поколение сравнения сбрасывается.
		a.network.Store("other-network")
		close(release)
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("проба не завершилась")
		}
		a.alt.mu.Lock()
		choices, samples, states := len(a.alt.choices), len(a.alt.samples), len(a.alt.states)
		a.alt.mu.Unlock()
		if choices != 0 || samples != 0 || states != 0 {
			t.Fatalf("поздний TCP-результат после смены сети принят: choices=%d samples=%d states=%d", choices, samples, states)
		}
	})

	t.Run("udp_network_change_mid_probe", func(t *testing.T) {
		ts, tlsConfig := qFixture(t, func(w http.ResponseWriter, r *http.Request) { w.Write(make([]byte, 128<<10)) })
		clk := newFakeQualityClock(time.Unix(degradeBaseUnix, 0).UTC())
		s, a := degradeSession(t, degradeSwitchAuto(t), clk.now, false)
		s.SetQualityTestAdapter(QualityTestAdapter{AllowLoopback: true, TLSConfig: tlsConfig})
		targetAddr := startP1Responder(t, udpresponder.Policy{})
		base := &p1UDPDial{udpTarget: targetAddr, udpByTag: map[string]string{"proxy": targetAddr, "alt-b": targetAddr}}
		entered := make(chan struct{}, 1)
		release := make(chan struct{})
		var once sync.Once
		dial := func(ctx context.Context, tag, addr string) (net.Conn, error) {
			once.Do(func() { entered <- struct{}{} })
			select {
			case <-release:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			return base.dial(ctx, tag, addr)
		}
		p1Save(t, s, func(st *storage.State) {
			st.Data[settingQualityTestTargets] = []any{ts.URL + "/probe.bin"}
			st.Data[settingQualityProfile] = p1Profile(0)
			st.Data[settingQualityUDPTarget] = targetAddr
		})
		a.ConfigureExits([]AlternateExit{{ID: "B", Tag: "alt-b", Protocols: []string{"udp"}}}, dial)
		const target = "late-udp.example:3478"
		k, _ := a.qualityKey(target, "proxy", true)
		done := make(chan struct{})
		go func() {
			a.compareUDPExits(context.Background(), k, false)
			close(done)
		}()
		select {
		case <-entered:
		case <-time.After(3 * time.Second):
			t.Fatal("UDP-проба не началась")
		}
		a.network.Store("other-network")
		close(release)
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("UDP-проба не завершилась")
		}
		if n := base.count(func(c p1DialCall) bool { return true }); n == 0 {
			t.Fatal("UDP-проба не выполняла dial")
		}
		a.alt.mu.Lock()
		choices, samples := len(a.alt.choices), len(a.alt.samples)
		a.alt.mu.Unlock()
		if choices != 0 || samples != 0 {
			t.Fatalf("поздний UDP-результат после смены сети принят: choices=%d samples=%d", choices, samples)
		}
	})

	t.Run("configure_exits_new_gen_drops_old_probe", func(t *testing.T) {
		ts, tlsConfig := qFixture(t, func(w http.ResponseWriter, r *http.Request) { w.Write(make([]byte, 128<<10)) })
		clk := newFakeQualityClock(time.Unix(degradeBaseUnix, 0).UTC())
		s, a := degradeSession(t, degradeSwitchAuto(t), clk.now, false)
		s.SetQualityTestAdapter(QualityTestAdapter{AllowLoopback: true, TLSConfig: tlsConfig})
		entered := make(chan struct{}, 1)
		release := make(chan struct{})
		var once sync.Once
		oldDial := func(ctx context.Context, tag, addr string) (net.Conn, error) {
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
		a.ConfigureExits([]AlternateExit{{ID: "B", Tag: "alt-b", Protocols: []string{"tcp"}}}, oldDial)
		const target = "late-gen.example:443"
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
		// Новый ConfigureExits инкрементирует gen и сбрасывает состояния,
		// пока старая проба ещё не завершилась.
		a.ConfigureExits([]AlternateExit{{ID: "B", Tag: "alt-b", Protocols: []string{"tcp"}}}, func(ctx context.Context, tag, addr string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "tcp", addr)
		})
		close(release)
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("проба не завершилась")
		}
		a.alt.mu.Lock()
		choices, samples, recs := len(a.alt.choices), len(a.alt.samples), len(a.alt.recommend)
		a.alt.mu.Unlock()
		if choices != 0 || samples != 0 || recs != 0 {
			t.Fatalf("поздний результат старого gen принят после ConfigureExits: choices=%d samples=%d recommend=%d", choices, samples, recs)
		}
		if got := a.selectedExit(target, false); got != "" {
			t.Fatalf("выбор изменился после ConfigureExits: %q", got)
		}
	})
}

// TestReviewDesireChangeInGraceDoesNotReconfigure — регрессия QR07: смена
// желания группы в гистерезисе (telegram: xray→none при пропаже VPN) не
// должна запускать reconfigure через триггер «catalog» до истечения grace;
// конфиг остаётся на прежнем Applied; после grace — ровно одна пересборка,
// применяющая none.
func TestReviewDesireChangeInGraceDoesNotReconfigure(t *testing.T) {
	s, _, restarts := plannerServer(t)
	// zapret работает: stream-группы стабильны (zapret), реагирует только
	// telegram (xray доступен лишь при verified VPN).
	s.SetDPIController(&fakeDPI{observed: "running"})
	ex, ok := s.currentExecutor().(*fakeExecutor)
	if !ok {
		t.Fatal("исполнитель не fakeExecutor")
	}
	now := time.Now()
	plannerNow(s, now)

	// Такт 1: сессия running+verified, telegram (legacy-мессенджер, цепочка
	// xray) получает Applied==Desired==xray, пересобирать нечего.
	s.routingTick()
	if *restarts != 0 {
		t.Fatalf("reconfigure на первом такте = %d, хотим 0", *restarts)
	}
	d, hasDecision := s.routingAdvisorLast()
	if !hasDecision || d.Groups["telegram"] != "xray" {
		t.Fatalf("такт 1: decision telegram = %q (ok=%v), хотим xray", d.Groups["telegram"], hasDecision)
	}
	b := s.loadPlanBudget()
	if tg := b.Groups["telegram"]; tg.Applied != "xray" || tg.Desired != "xray" || tg.MismatchMS != 0 {
		t.Fatalf("такт 1: telegram state = %+v, хотим Applied=Desired=xray", tg)
	}

	// Такт 2 (+5 с): VPN пропал (executor не verified) → путь xray
	// недоступен, желание меняется на none; стартует только grace.
	ex.mu.Lock()
	ex.status = ExecutorStatus{Running: false}
	ex.mu.Unlock()
	t2 := now.Add(5 * time.Second)
	plannerNow(s, t2)
	s.routingTick()
	if *restarts != 0 {
		t.Fatalf("reconfigure на смене желания в grace = %d, хотим 0", *restarts)
	}
	d, _ = s.routingAdvisorLast()
	if d.Groups["telegram"] != "pending" {
		t.Fatalf("такт 2: decision telegram = %q, хотим pending (Applied xray, Desired none)", d.Groups["telegram"])
	}
	b = s.loadPlanBudget()
	tg := b.Groups["telegram"]
	if tg.Applied != "xray" || tg.Desired != "none" || tg.MismatchMS != t2.UnixMilli() {
		t.Fatalf("такт 2: telegram state = %+v, хотим Applied=xray Desired=none MismatchMS=%d", tg, t2.UnixMilli())
	}
	// Применяемый путь-кандидат (конфиг) остаётся прежним Applied.
	st, err := s.store.Load()
	if err != nil {
		t.Fatal(err)
	}
	if got := s.effectiveRouting(st).Groups["telegram"]; got != "xray" {
		t.Fatalf("такт 2: effective telegram = %q, хотим xray", got)
	}

	// +44 с от старта расхождения: grace ещё не истёк — пересборки нет.
	plannerNow(s, now.Add(49*time.Second))
	s.routingTick()
	if *restarts != 0 {
		t.Fatalf("reconfigure до истечения grace = %d, хотим 0", *restarts)
	}

	// Ровно grace (+45 с от t2): одна пересборка, применяет none.
	plannerNow(s, now.Add(50*time.Second))
	s.routingTick()
	if *restarts != 1 {
		t.Fatalf("reconfigure после grace = %d, хотим 1", *restarts)
	}
	b = s.loadPlanBudget()
	if tg := b.Groups["telegram"]; tg.Applied != "none" || tg.Desired != "none" || tg.MismatchMS != 0 {
		t.Fatalf("после grace: telegram state = %+v, хотим Applied=Desired=none", tg)
	}
	d, _ = s.routingAdvisorLast()
	if d.Groups["telegram"] != "none" {
		t.Fatalf("после grace: decision telegram = %q, хотим none", d.Groups["telegram"])
	}
	st, err = s.store.Load()
	if err != nil {
		t.Fatal(err)
	}
	if got := s.effectiveRouting(st).Groups["telegram"]; got != "none" {
		t.Fatalf("после grace: effective telegram = %q, хотим none", got)
	}
}
