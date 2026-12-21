package reachability

import (
	"testing"
	"time"
)

// baseNow — фиксированное время для детерминированных тестов (fake clock).
var baseNow = time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)

func TestNormalizeHost(t *testing.T) {
	cases := []struct {
		raw    string
		want   string
		family Family
		bad    bool
	}{
		{"example.com", "example.com", FamilyName, false},
		{"EXAMPLE.COM", "example.com", FamilyName, false},
		{"example.com.", "example.com", FamilyName, false},
		{"192.168.1.1", "192.168.1.1", FamilyV4, false},
		{"::1", "::1", FamilyV6, false},
		{"", "", "", true},
		{"exa\nmple.com", "", "", true},   // управляющий символ
		{"010.000.000.001", "", "", true}, // двусмысленный IP-литерал
		{"-bad.com", "", "", true},
		{"bad..com", "", "", true},
		{"xn--80ak6aa92e.com", "xn--80ak6aa92e.com", FamilyName, false}, // A-label
	}
	for _, c := range cases {
		host, family, err := NormalizeHost(c.raw)
		if c.bad {
			if err == nil {
				t.Errorf("NormalizeHost(%q): ожидалась ошибка, получен %q", c.raw, host)
			}
			continue
		}
		if err != nil {
			t.Errorf("NormalizeHost(%q): неожиданная ошибка %v", c.raw, err)
			continue
		}
		if host != c.want || family != c.family {
			t.Errorf("NormalizeHost(%q) = %q,%q; ожидалось %q,%q", c.raw, host, family, c.want, c.family)
		}
	}
}

func TestNewEndpointKeyPort(t *testing.T) {
	if _, err := NewEndpointKey("n", "p", "s", TransportTCP, "example.com", 0); err == nil {
		t.Error("порт 0 должен отклоняться")
	}
	if _, err := NewEndpointKey("n", "p", "s", TransportTCP, "example.com", 70000); err == nil {
		t.Error("порт 70000 должен отклоняться")
	}
	k, err := NewEndpointKey("n", "p", "s", TransportUDP, "example.com", 53)
	if err != nil {
		t.Fatalf("неожиданная ошибка: %v", err)
	}
	if k.Transport != TransportUDP || k.Port != 53 || k.Family != FamilyName {
		t.Errorf("ключ собран неверно: %+v", k)
	}
}

func TestEndpointKeyNoCarryover(t *testing.T) {
	// Разные транспорты/порты/хосты — разные ключи (нет переноса результата).
	a, _ := NewEndpointKey("n", "p", "s", TransportTCP, "cdn.example", 443)
	b, _ := NewEndpointKey("n", "p", "s", TransportUDP, "cdn.example", 443)
	c, _ := NewEndpointKey("n", "p", "s", TransportTCP, "cdn.example", 444)
	d, _ := NewEndpointKey("n", "p", "s", TransportTCP, "1.2.3.4", 443)
	if a.String() == b.String() || a.String() == c.String() || a.String() == d.String() {
		t.Error("ключи не должны совпадать между транспортами/портами/доменом и IP")
	}
}

func TestDecideUnknownGoesDirect(t *testing.T) {
	snap := Snapshot{State: StateUnknown}
	pol := Policy{DirectAllowed: true, ProxyAllowed: true}
	avail := Availability{DirectOK: true, ProxyOK: true}
	d := Decide(baseNow, pol, snap, avail)
	if d.Route != PathDirect || d.Reason != ReasonDirectConfirmed {
		t.Errorf("unknown: получен %+v; ожидался direct", d)
	}
}

func TestDecideUnknownDirectBlockedGoesProxy(t *testing.T) {
	snap := Snapshot{State: StateUnknown}
	pol := Policy{DirectAllowed: false, ProxyAllowed: true}
	avail := Availability{DirectOK: true, ProxyOK: true}
	d := Decide(baseNow, pol, snap, avail)
	if d.Route != PathProxy {
		t.Errorf("unknown+direct запрещён: получен %+v; ожидался proxy", d)
	}
}

func TestDecideForcedOverrides(t *testing.T) {
	snap := Snapshot{State: StateDirectOK, Preferred: PathDirect}
	pol := Policy{DirectAllowed: true, ProxyAllowed: true, Forced: PathProxy}
	avail := Availability{DirectOK: true, ProxyOK: true}
	d := Decide(baseNow, pol, snap, avail)
	if d.Route != PathProxy || d.Reason != ReasonPolicyForced {
		t.Errorf("forced: получен %+v; ожидался proxy/policy_forced", d)
	}
}

func TestDecideBothFailedUsesLastConfirmed(t *testing.T) {
	snap := Snapshot{State: StateUnavailable, LastConfirmed: PathDirect}
	pol := Policy{DirectAllowed: true, ProxyAllowed: true}
	avail := Availability{DirectOK: false, ProxyOK: false}
	d := Decide(baseNow, pol, snap, avail)
	if d.Route != PathDirect || d.Reason != ReasonBothFailed {
		t.Errorf("both_failed: получен %+v; ожидался direct/both_failed", d)
	}
}

func TestDecideProxyHold(t *testing.T) {
	snap := Snapshot{State: StateProxyOK, Preferred: PathProxy, HoldUntil: baseNow.Add(60 * time.Second)}
	pol := Policy{DirectAllowed: true, ProxyAllowed: true}
	avail := Availability{DirectOK: true, ProxyOK: true}
	d := Decide(baseNow, pol, snap, avail)
	if d.Route != PathProxy || d.Reason != ReasonProxyConfirmed {
		t.Errorf("proxy hold: получен %+v; ожидался proxy", d)
	}
	// После истечения удержания — recovering на direct.
	snap.HoldUntil = baseNow.Add(-time.Second)
	d = Decide(baseNow, pol, snap, avail)
	if d.Route != PathDirect || d.Reason != ReasonRecovering {
		t.Errorf("proxy истёк: получен %+v; ожидался direct/recovering", d)
	}
}

func TestDecideUnsupported(t *testing.T) {
	pol := Policy{DirectAllowed: false, ProxyAllowed: false}
	d := Decide(baseNow, pol, Snapshot{}, Availability{DirectOK: true, ProxyOK: true})
	if d.Reason != ReasonUnsupported {
		t.Errorf("ожидался unsupported, получен %q", d.Reason)
	}
}

func TestTrackerDirectSuccessGoesDirectOK(t *testing.T) {
	tr := NewTracker(1)
	key, _ := NewEndpointKey("n", "p", "s", TransportTCP, "game.example", 10830)
	st := tr.Apply(key, Event{Type: EventFirstReply, Path: PathDirect, Now: baseNow, Quality: QualityStrong, Generation: 1})
	if st != StateDirectOK {
		t.Errorf("ожидался direct_ok, получен %v", st)
	}
}

func TestTrackerTwoDirectFailuresThenProxyFreshGoesProxyOK(t *testing.T) {
	tr := NewTracker(1)
	key, _ := NewEndpointKey("n", "p", "s", TransportTCP, "game.example", 10830)
	// Свежий успех proxy за 60 с.
	tr.Apply(key, Event{Type: EventFirstReply, Path: PathProxy, Now: baseNow.Add(-10 * time.Second), Quality: QualityStrong, Generation: 1})
	// Два сбоя разных потоков за 30 с.
	tr.Apply(key, Event{Type: EventConnectError, Path: PathDirect, Now: baseNow, ErrorClass: ErrClassTimeout, FlowID: 1, Generation: 1})
	st := tr.Apply(key, Event{Type: EventConnectError, Path: PathDirect, Now: baseNow.Add(5 * time.Second), ErrorClass: ErrClassReset, FlowID: 2, Generation: 1})
	if st != StateProxyOK {
		t.Errorf("ожидался proxy_ok, получен %v", st)
	}
}

func TestTrackerSingleFailureGoesSuspect(t *testing.T) {
	tr := NewTracker(1)
	key, _ := NewEndpointKey("n", "p", "s", TransportTCP, "game.example", 10830)
	tr.Apply(key, Event{Type: EventFirstReply, Path: PathDirect, Now: baseNow.Add(-time.Minute), Quality: QualityStrong, Generation: 1})
	st := tr.Apply(key, Event{Type: EventConnectError, Path: PathDirect, Now: baseNow, ErrorClass: ErrClassTimeout, FlowID: 1, Generation: 1})
	if st != StateSuspect {
		t.Errorf("ожидался suspect, получен %v", st)
	}
}

func TestTrackerNonHurtingClassIgnored(t *testing.T) {
	tr := NewTracker(1)
	key, _ := NewEndpointKey("n", "p", "s", TransportTCP, "game.example", 10830)
	st := tr.Apply(key, Event{Type: EventConnectError, Path: PathDirect, Now: baseNow, ErrorClass: ErrClassCancel, FlowID: 1, Generation: 1})
	if st != StateUnknown {
		t.Errorf("отмена не должна ухудшать рейтинг, получен %v", st)
	}
}

func TestTrackerStaleGenerationDropped(t *testing.T) {
	tr := NewTracker(2)
	key, _ := NewEndpointKey("n", "p", "s", TransportTCP, "game.example", 10830)
	st := tr.Apply(key, Event{Type: EventFirstReply, Path: PathDirect, Now: baseNow, Quality: QualityStrong, Generation: 1})
	if st != StateUnknown {
		t.Errorf("устаревшее поколение должно отбрасываться, получен %v", st)
	}
}

func TestTrackerNetworkChangeResets(t *testing.T) {
	tr := NewTracker(1)
	key, _ := NewEndpointKey("n", "p", "s", TransportTCP, "game.example", 10830)
	tr.Apply(key, Event{Type: EventFirstReply, Path: PathDirect, Now: baseNow, Quality: QualityStrong, Generation: 1})
	st := tr.Apply(key, Event{Type: EventNetworkChange, Now: baseNow.Add(time.Second), Generation: 1})
	if st != StateUnknown {
		t.Errorf("смена сети должна сбрасывать в unknown, получен %v", st)
	}
}

func TestEvidenceScoreAndEWMA(t *testing.T) {
	var pe PathEvidence
	pe.Path = PathDirect
	// 5 измерений.
	for i := 0; i < 5; i++ {
		pe.RecordSuccess(baseNow.Add(time.Duration(i)*time.Second), QualityStrong, 50)
	}
	if !pe.HasSamples() {
		t.Error("ожидалось наличие измерений")
	}
	score, ok := pe.Score()
	if !ok {
		t.Fatal("ожидался score")
	}
	if score <= 0 {
		t.Errorf("ожидался положительный score, получен %v", score)
	}
}

func TestEvidenceFailureClassNotHurting(t *testing.T) {
	var pe PathEvidence
	pe.RecordFailure(baseNow, ErrClassCancel)
	if pe.Failures != 0 {
		t.Errorf("отмена не должна увеличивать счётчик отказов, получено %d", pe.Failures)
	}
	pe.RecordFailure(baseNow, ErrClassTimeout)
	if pe.Failures != 1 {
		t.Errorf("квалифицированный сбой должен увеличивать счётчик, получено %d", pe.Failures)
	}
}
