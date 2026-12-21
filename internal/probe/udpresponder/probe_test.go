package udpresponder

import (
	"context"
	"errors"
	"math"
	"net"
	"testing"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/domain/quality"
)

func listenLoopback(t *testing.T) (*net.UDPConn, string) {
	t.Helper()
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		t.Fatalf("ListenUDP: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn, conn.LocalAddr().String()
}

func startResponder(t *testing.T, conn *net.UDPConn, pol Policy) (*Responder, context.CancelFunc, <-chan error) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	resp := NewResponder(conn, pol)
	done := make(chan error, 1)
	go func() { done <- resp.Serve(ctx) }()
	t.Cleanup(func() {
		cancel()
		_ = conn.Close()
	})
	return resp, cancel, done
}

func waitStats(t *testing.T, resp *Responder, check func(Stats) bool) Stats {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		st := resp.Stats()
		if check(st) {
			return st
		}
		if time.Now().After(deadline) {
			t.Fatalf("stats not reached: %+v", st)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestV2UDPReorderDuplicatesLoss(t *testing.T) {
	conn, addr := listenLoopback(t)
	pol := Policy{
		Drop: func(seq uint32) bool { return seq == 3 || seq == 7 || seq == 11 || seq == 20 },
		Duplicate: func(seq uint32) int {
			if seq == 1 || seq == 2 {
				return 1
			}
			return 0
		},
		Reorder: func(seq uint32) time.Duration {
			if seq == 5 {
				return 30 * time.Millisecond
			}
			return 0
		},
	}
	resp, cancel, done := startResponder(t, conn, pol)

	cfg := DefaultClientConfig()
	cfg.Interval = 5 * time.Millisecond
	cfg.ReorderWindow = 100 * time.Millisecond
	cfg.PayloadBytes = 32

	ctx, probeCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer probeCancel()
	dial := (&net.Dialer{}).DialContext
	obs := Probe(ctx, dial, addr, cfg)
	if obs.Err != "" {
		t.Fatalf("Probe error: %s", obs.Err)
	}

	if obs.Sent != 30 {
		t.Errorf("Sent = %d, want 30", obs.Sent)
	}
	if obs.Received != 26 {
		t.Errorf("Received = %d, want 26 (30 - 4 lost)", obs.Received)
	}
	if !obs.Loss.Valid {
		t.Fatal("Loss must be valid")
	}
	if want := 4.0 / 30.0; math.Abs(obs.Loss.Value-want) > 1e-12 {
		t.Errorf("Loss = %v, want %v (exactly 4/30)", obs.Loss.Value, want)
	}
	if obs.Duplicated != 2 {
		t.Errorf("Duplicated = %d, want 2", obs.Duplicated)
	}
	if obs.Reordered < 1 {
		t.Errorf("Reordered = %d, want >= 1 (seq 5 delayed)", obs.Reordered)
	}
	if obs.Pairs < 5 {
		t.Errorf("Pairs = %d, want >= 5", obs.Pairs)
	}
	if obs.Pairs != obs.Received {
		t.Errorf("Pairs = %d, want Received %d", obs.Pairs, obs.Received)
	}
	// На грубых часах loopback RTT может быть ровно 0 мс — это валидное измерение.
	if !obs.RTTMS.Valid || obs.RTTMS.Value < 0 || math.IsNaN(obs.RTTMS.Value) {
		t.Errorf("RTT = %+v, want valid non-negative", obs.RTTMS)
	}
	if !obs.JitterMS.Valid || obs.JitterMS.Value < 0 || obs.JitterMS.Value > 1000 {
		t.Errorf("Jitter = %+v, want valid sane", obs.JitterMS)
	}
	if obs.Session == 0 {
		t.Error("Session must be non-zero")
	}
	// Фактические байты: 30 запросов × (18+32); принято 26 уникальных + 2 дубля.
	const pkt = HeaderSize + 32
	if obs.BytesTx != 30*pkt {
		t.Errorf("BytesTx = %d, want %d", obs.BytesTx, 30*pkt)
	}
	if obs.BytesRx != 28*pkt {
		t.Errorf("BytesRx = %d, want %d", obs.BytesRx, 28*pkt)
	}

	// Перестановки и дубли не попали в потери: потеряны ровно 4 номера.
	if got, want := obs.Loss.Value*float64(obs.Sent), 4.0; math.Abs(got-want) > 1e-9 {
		t.Errorf("lost count = %v, want 4", got)
	}

	st := waitStats(t, resp, func(s Stats) bool {
		return s.Received == 30 && s.Dropped == 4 && s.Sent == 28 && s.Duplicated == 2
	})
	if st.Delayed != 1 || st.Invalid != 0 || st.WriteErrors != 0 {
		t.Errorf("stats = %+v, want Delayed=1 Invalid=0 WriteErrors=0", st)
	}

	// Связка с quality.Tracker: наблюдение пробы → Quality с минимумами и
	// свежестью 120 с.
	base := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	now := base
	tr := quality.NewTrackerWithConfig(func() time.Time { return now }, quality.DefaultTrackerConfig())
	key := quality.Key{Protocol: "udp", Host: "responder.example", Port: 9000}
	now = base
	tr.OnUDPObservation(key, quality.UDPObservation{
		RTTMS: obs.RTTMS.Value, JitterMS: obs.JitterMS.Value, Loss: obs.Loss.Value,
		Pairs: obs.Pairs, Sent: obs.Sent, Received: obs.Received,
		Reordered: obs.Reordered, Duplicated: obs.Duplicated,
	})
	m, ok := tr.Quality(key, base)
	if !ok {
		t.Fatal("Quality must be valid right after observation")
	}
	if !m.RTTMS.Valid || m.RTTMS.Value != obs.RTTMS.Value {
		t.Errorf("Quality RTT = %+v, want %v", m.RTTMS, obs.RTTMS.Value)
	}
	if !m.JitterMS.Valid || m.JitterMS.Value != obs.JitterMS.Value {
		t.Errorf("Quality Jitter = %+v, want %v", m.JitterMS, obs.JitterMS.Value)
	}
	if !m.Loss.Valid || m.Loss.Value != obs.Loss.Value {
		t.Errorf("Quality Loss = %+v, want %v", m.Loss, obs.Loss.Value)
	}
	if m.Goodput.Valid {
		t.Errorf("Quality Goodput = %+v, want invalid (no byte observations)", m.Goodput)
	}
	if tr.Duplicates(key) != 2 || tr.Reordered(key) != obs.Reordered {
		t.Errorf("tracker counters = dup %d reord %d, want dup 2 reord %d", tr.Duplicates(key), tr.Reordered(key), obs.Reordered)
	}
	// Через 120 с метка ещё свежая (≤ Freshness), через 121 с — уже нет.
	if _, ok := tr.Quality(key, base.Add(120*time.Second)); !ok {
		t.Error("Quality at exactly 120s must stay valid")
	}
	stale, ok := tr.Quality(key, base.Add(121*time.Second))
	if ok {
		t.Fatalf("Quality at 121s must be invalid, got %+v", stale)
	}
	if stale.RTTMS.Valid || stale.JitterMS.Valid || stale.Loss.Valid || stale.Goodput.Valid {
		t.Errorf("stale metrics must be invalid: %+v", stale)
	}
	// Старые RTT/Jitter/Loss порогов и свежести не применяют.
	if v, ok := tr.RTT(key); !ok || v != obs.RTTMS.Value {
		t.Errorf("legacy RTT = %v,%v", v, ok)
	}

	// Отмена ctx останавливает Serve без ошибки чтения сокета.
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("Serve returned %v, want context.Canceled", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Serve did not stop on cancel")
	}
}

func TestProbeProductionEcho(t *testing.T) {
	conn, addr := listenLoopback(t)
	resp, _, _ := startResponder(t, conn, Policy{})

	cfg := DefaultClientConfig()
	cfg.Packets = 10
	cfg.MinPackets = 10
	cfg.Interval = 2 * time.Millisecond
	cfg.ReorderWindow = 60 * time.Millisecond

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	obs := Probe(ctx, (&net.Dialer{}).DialContext, addr, cfg)
	if obs.Err != "" {
		t.Fatalf("Probe error: %s", obs.Err)
	}
	if obs.Sent != 10 || obs.Received != 10 || obs.Pairs != 10 {
		t.Errorf("sent/received/pairs = %d/%d/%d, want 10/10/10", obs.Sent, obs.Received, obs.Pairs)
	}
	if obs.Duplicated != 0 || obs.Reordered != 0 {
		t.Errorf("dup/reord = %d/%d, want 0/0", obs.Duplicated, obs.Reordered)
	}
	if !obs.Loss.Valid || obs.Loss.Value != 0 {
		t.Errorf("Loss = %+v, want valid 0", obs.Loss)
	}
	if !obs.RTTMS.Valid || !obs.JitterMS.Valid {
		t.Errorf("RTT/Jitter must be valid: %+v %+v", obs.RTTMS, obs.JitterMS)
	}
	st := waitStats(t, resp, func(s Stats) bool { return s.Received == 10 && s.Sent == 10 })
	if st.Dropped != 0 || st.Duplicated != 0 || st.Delayed != 0 || st.Invalid != 0 {
		t.Errorf("stats = %+v, want clean echo", st)
	}
}

func TestProbeMinimumsGateMetrics(t *testing.T) {
	conn, addr := listenLoopback(t)
	startResponder(t, conn, Policy{})

	cfg := DefaultClientConfig()
	cfg.Packets = 8
	cfg.MinPairs = 5
	cfg.MinPackets = 30 // отправлено 8 < 30 → потери невалидны
	cfg.Interval = 2 * time.Millisecond
	cfg.ReorderWindow = 60 * time.Millisecond

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	obs := Probe(ctx, (&net.Dialer{}).DialContext, addr, cfg)
	if obs.Err != "" {
		t.Fatalf("Probe error: %s", obs.Err)
	}
	if obs.Pairs != 8 || !obs.RTTMS.Valid || !obs.JitterMS.Valid {
		t.Errorf("pairs/rtt/jitter = %d %+v %+v, want 8 and valid", obs.Pairs, obs.RTTMS, obs.JitterMS)
	}
	if obs.Loss.Valid {
		t.Errorf("Loss must be invalid when Sent %d < MinPackets %d", obs.Sent, cfg.MinPackets)
	}
}

func TestProbeCancelDoesNotHang(t *testing.T) {
	conn, addr := listenLoopback(t)
	startResponder(t, conn, Policy{})

	cfg := DefaultClientConfig()
	cfg.Interval = 100 * time.Millisecond // полная серия ~3.1 с
	cfg.Packets = 30

	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(80*time.Millisecond, cancel)
	start := time.Now()
	obs := Probe(ctx, (&net.Dialer{}).DialContext, addr, cfg)
	elapsed := time.Since(start)
	if obs.Err == "" {
		t.Fatal("canceled probe must report Err")
	}
	if obs.Err != context.Canceled.Error() {
		t.Errorf("Err = %q, want %q", obs.Err, context.Canceled.Error())
	}
	if elapsed > 1500*time.Millisecond {
		t.Errorf("canceled probe took %v, must not wait for full window", elapsed)
	}
	if obs.Sent >= cfg.Packets {
		t.Errorf("Sent = %d, probe should have been interrupted", obs.Sent)
	}
	if obs.RTTMS.Valid || obs.JitterMS.Valid || obs.Loss.Valid {
		t.Errorf("metrics must be invalid on Err: %+v %+v %+v", obs.RTTMS, obs.JitterMS, obs.Loss)
	}

	// Уже отменённый ctx — немедленный Err без обращения к dial.
	badDial := func(context.Context, string, string) (net.Conn, error) {
		t.Error("dial must not be called with canceled ctx")
		return nil, errors.New("unreachable")
	}
	obs = Probe(ctx, badDial, addr, cfg)
	if obs.Err == "" || obs.RTTMS.Valid || obs.Loss.Valid {
		t.Errorf("pre-canceled probe = %+v", obs)
	}
}

func TestProbeDialErrorAndBudget(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	obs := Probe(ctx, func(context.Context, string, string) (net.Conn, error) {
		return nil, errors.New("dial refused")
	}, "127.0.0.1:9", DefaultClientConfig())
	if obs.Err == "" || obs.RTTMS.Valid || obs.JitterMS.Valid || obs.Loss.Valid {
		t.Errorf("dial error observation = %+v", obs)
	}

	// Бюджет: 30 запросов × 50 байт, MaxBytes=100 → обрыв на третьем.
	conn, addr := listenLoopback(t)
	startResponder(t, conn, Policy{})
	cfg := DefaultClientConfig()
	cfg.MaxBytes = 100
	cfg.Interval = 2 * time.Millisecond
	obs = Probe(ctx, (&net.Dialer{}).DialContext, addr, cfg)
	if obs.Err == "" {
		t.Fatal("budget exceeded must report Err")
	}
	if obs.RTTMS.Valid || obs.JitterMS.Valid || obs.Loss.Valid {
		t.Errorf("metrics must be invalid on budget error: %+v %+v %+v", obs.RTTMS, obs.JitterMS, obs.Loss)
	}
	// Счётчики конкурентны (отправитель и приёмник), превышение — не больше
	// пары датаграмм сверх лимита.
	pkt := HeaderSize + cfg.PayloadBytes
	if obs.BytesTx+obs.BytesRx > cfg.MaxBytes+2*pkt {
		t.Errorf("budget overshoot: tx=%d rx=%d max=%d", obs.BytesTx, obs.BytesRx, cfg.MaxBytes)
	}
}

func TestJitterEWMAExact(t *testing.T) {
	// Первая разница инициализирует, далее alpha = 1/16:
	// 40,44 → 4; 40 → |40-44|=4 → 4; 68 → |68-40|=28 → 4 + (28-4)/16 = 5.5.
	j := jitterEWMA{alpha: quality.JitterAlpha}
	for _, rtt := range []float64{40, 44, 40, 68} {
		j.add(rtt)
	}
	if !j.have {
		t.Fatal("jitter must be set after two RTTs")
	}
	if math.Abs(j.value-5.5) > 1e-9 {
		t.Fatalf("jitter = %v, want 5.5", j.value)
	}

	// Ещё одна разница: |100-68| = 32 → 5.5 + (32-5.5)/16 = 7.15625.
	j.add(100)
	if math.Abs(j.value-7.15625) > 1e-9 {
		t.Fatalf("jitter after 5th = %v, want 7.15625", j.value)
	}

	// Одна пара: jitter ещё не определён.
	one := jitterEWMA{alpha: quality.JitterAlpha}
	one.add(10)
	if one.have {
		t.Fatal("jitter must be absent after a single RTT")
	}
	one.add(14)
	if math.Abs(one.value-4) > 1e-9 {
		t.Fatalf("first diff = %v, want 4", one.value)
	}
}
