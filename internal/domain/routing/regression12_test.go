package routing

import (
	"testing"
	"time"
)

func TestPOL119ConsecutiveFailuresIgnoreElapsedGapRegression12(t *testing.T) {
	ret := true
	p := ProfilePolicy{
		Strategies: []string{StrategyDirect, StrategyVPN}, FailureThreshold: 2,
		CooldownSeconds: 30, Return: &ret,
	}
	start := time.Unix(1700000000, 0).UTC()
	st := &PolicyDestinationState{}
	if tr := st.RecordFailure("direct", start, p); tr.Down || st.Candidates["direct"].Failures != 1 {
		t.Fatalf("first failure=%+v state=%+v", tr, st.Candidates["direct"])
	}
	tr := st.RecordFailure("direct", start.Add(61*time.Second), p)
	if !tr.Down || !st.Candidates["direct"].Down || st.Candidates["direct"].Failures != 2 {
		t.Fatalf("second failure after gap=%+v state=%+v", tr, st.Candidates["direct"])
	}
	dec := EvaluatePolicy(p, PolicyCapabilities{DirectAllowed: true, ProxyAllowed: true}, PolicyOptions{AllowFallback: true, UseState: true}, st, start.Add(62*time.Second))
	if dec.Primary != "proxy" || dec.Reason != "policy_failover" {
		t.Fatalf("decision=%+v want proxy/failover", dec)
	}
	single := &PolicyDestinationState{}
	single.RecordFailure("direct", start, p)
	single.RecordSuccess("direct", start.Add(time.Second), p)
	if got := single.Candidates["direct"].Failures; got != 0 {
		t.Fatalf("RecordSuccess did not clear failures: %d", got)
	}
}
