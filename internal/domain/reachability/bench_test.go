package reachability

import (
	"testing"
	"time"
)

// BenchmarkDecideHot — горячий Decide на готовом ключе без I/O; целевой
// показатель 0 allocs/op (план §10).
func BenchmarkDecideHot(b *testing.B) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	key, _ := NewEndpointKey("net", "policy", "scope", TransportTCP, "game.example", 10830)
	_ = key
	pol := Policy{DirectAllowed: true, ProxyAllowed: true, PreferDirect: true}
	avail := Availability{DirectOK: true, ProxyOK: true}
	// Готовый снимок (доказательства заполнены).
	snap := Snapshot{
		State: StateDirectOK, Preferred: PathDirect, LastConfirmed: PathDirect,
		Direct: PathEvidence{Path: PathDirect, Successes: 3, LastGood: now.Add(-time.Minute), ExpiresAt: now.Add(4 * time.Minute)},
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = Decide(now, pol, snap, avail)
	}
}

// BenchmarkNormalizeHostHot — нормализация готового имени; целевой 0 allocs/op.
func BenchmarkNormalizeHostHot(b *testing.B) {
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_, _, _ = NormalizeHost("game.example")
	}
}
