package routing

import (
	"testing"
	"time"
)

func TestPOL92FallbackDisabledReportedInSkipped(t *testing.T) {
	now := time.Unix(1700000000, 0).UTC()
	policy := ProfilePolicy{Strategies: []string{"zapret", "vpn"}}
	caps := PolicyCapabilities{DirectAllowed: true, ProxyAllowed: true, ZapretAvailable: false}
	dec := EvaluatePolicy(policy, caps, PolicyOptions{AllowFallback: false}, nil, now)
	if dec.Primary != "" || len(dec.Allowed) != 0 || !dec.Exhausted || dec.Reason != "policy_exhausted" {
		t.Fatalf("fallback-disabled decision = %+v", dec)
	}
	reasons := map[string]string{}
	for _, skip := range dec.Skipped {
		reasons[skip.Strategy] = skip.Reason
	}
	if reasons["zapret"] != "module_unavailable" || reasons["vpn"] != "fallback_disabled" {
		t.Fatalf("fallback-disabled skips = %+v", dec.Skipped)
	}
	// Control: enabling fallback selects the second strategy.
	dec = EvaluatePolicy(policy, caps, PolicyOptions{AllowFallback: true}, nil, now)
	if dec.Primary != "proxy" || dec.Reason != "policy_failover" {
		t.Fatalf("fallback-enabled decision = %+v", dec)
	}
}
