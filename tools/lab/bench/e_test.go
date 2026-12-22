//go:build lab

package main

import (
	"context"
	"net"
	"testing"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/probe/udpresponder"
)

// TestELimiterRecoverPhases — серверный лимитер выхода A: 1 МиБ/с → 1024 Б/с
// → восстановление 1 МиБ/с только при Recover; без Recover фаза 2 постоянна
// (обратная совместимость failover).
func TestELimiterRecoverPhases(t *testing.T) {
	cfg := echoConfig{Throttle: true, Phase1Ms: 100, Phase2Ms: 100, Rate1Bps: 1 << 20, Rate2Bps: 1024, Recover: true}
	l := &echoLimiter{cfg: cfg}
	if r, ph := l.rateAt(50 * time.Millisecond); r != 1<<20 || ph != 0 {
		t.Fatalf("фаза 1: rate=%v phase=%d", r, ph)
	}
	if r, ph := l.rateAt(150 * time.Millisecond); r != 1024 || ph != 1 {
		t.Fatalf("фаза 2: rate=%v phase=%d", r, ph)
	}
	if r, ph := l.rateAt(250 * time.Millisecond); r != 1<<20 || ph != 0 {
		t.Fatalf("восстановление: rate=%v phase=%d, хотим 1МиБ/с", r, ph)
	}
	cfg.Recover = false
	l2 := &echoLimiter{cfg: cfg}
	if r, ph := l2.rateAt(250 * time.Millisecond); r != 1024 || ph != 1 {
		t.Fatalf("без Recover фаза 2 должна сохраняться: rate=%v phase=%d", r, ph)
	}
}

// TestEUDPKnownNumberPolicy — управляемая последовательность UDP с известными
// номерами: политика drop seq%5==0 и задержки чёт/нечет дают наблюдаемые
// потери 6/30 и ненулевой jitter; молчание без ответа не выдумывает потери
// (проверяется udpresponder.Probe: все 30 номеров, Loss валиден по sample).
func TestEUDPKnownNumberPolicy(t *testing.T) {
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		t.Fatal(err)
	}
	pol := udpresponder.Policy{
		Drop: func(seq uint32) bool { return seq%5 == 0 },
		Delay: func(seq uint32) time.Duration {
			if seq%2 == 0 {
				return 15 * time.Millisecond
			}
			return 0
		},
	}
	resp := udpresponder.NewResponder(conn, pol)
	ctx, cancel := context.WithCancel(context.Background())
	defer func() {
		cancel()
		_ = conn.Close()
	}()
	done := make(chan struct{})
	go func() { defer close(done); _ = resp.Serve(ctx) }()
	addr := conn.LocalAddr().String()
	cfg := udpresponder.DefaultClientConfig()
	obs := udpresponder.Probe(context.Background(), func(c context.Context, network, a string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(c, "udp4", a)
	}, addr, cfg)
	if obs.Err != "" {
		t.Fatalf("проба: %s", obs.Err)
	}
	if obs.Sent != 30 || obs.Received != 24 || !obs.Loss.Valid || obs.Loss.Value < 0.19 || obs.Loss.Value > 0.21 {
		t.Fatalf("потери по известным номерам: sent=%d recv=%d loss=%+v", obs.Sent, obs.Received, obs.Loss)
	}
	if !obs.RTTMS.Valid || !obs.JitterMS.Valid || obs.JitterMS.Value <= 0 {
		t.Fatalf("RTT/jitter не измерены: %+v %+v", obs.RTTMS, obs.JitterMS)
	}
	st := resp.Stats()
	if st.Dropped != 6 || st.Received != 30 {
		t.Fatalf("ответчик: received=%d dropped=%d, хотим 30/6", st.Received, st.Dropped)
	}
	cancel()
	<-done
}

// TestSelectScenariosELowrateOnly — обратная совместимость флагов: lowrate
// доступен только с E и не попадает в default all; E запускается отдельно.
func TestSelectScenariosELowrateOnly(t *testing.T) {
	if _, err := selectScenarios("lowrate", false, false, false); err == nil {
		t.Fatal("lowrate без E должен быть отклонён")
	}
	if names, err := selectScenarios("lowrate", false, false, true); err != nil || len(names) != 1 || names[0] != "lowrate" {
		t.Fatalf("lowrate с E: %v %v", names, err)
	}
	names, err := selectScenarios("all", false, true, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range names {
		if n == "lowrate" {
			t.Fatal("lowrate попал в default all без E")
		}
	}
	vars, err := parseVariants("A,B,C,D,E")
	if err != nil || len(vars) != 5 || vars[4] != "E" {
		t.Fatalf("parseVariants: %v %v", vars, err)
	}
}
