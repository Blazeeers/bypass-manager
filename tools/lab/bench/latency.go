//go:build lab

package main

import (
	"math"
	"math/rand/v2"
	"sort"
	"sync"
)

// latencySummary — сводка задержек в миллисекундах. N — сколько наблюдений
// реально поступило (при N > 200000 процентили считаются по резервуару
// фиксированного размера, max — по нему же).
type latencySummary struct {
	N     int     `json:"n"`
	P50Ms float64 `json:"p50Ms"`
	P95Ms float64 `json:"p95Ms"`
	P99Ms float64 `json:"p99Ms"`
	MaxMs float64 `json:"maxMs"`
}

// percentile — линейная интерполяция между порядковыми статистиками.
func percentile(sorted []float64, q float64) float64 {
	n := len(sorted)
	if n == 0 {
		return 0
	}
	if n == 1 {
		return sorted[0]
	}
	pos := q * float64(n-1)
	lo := int(math.Floor(pos))
	hi := int(math.Ceil(pos))
	if lo == hi {
		return sorted[lo]
	}
	frac := pos - float64(lo)
	return sorted[lo]*(1-frac) + sorted[hi]*frac
}

// reservoir — резервуарная выборка фиксированного размера с детерминированным
// seed: память и цена не зависят от длительности нагрузки.
type reservoir struct {
	rng  *rand.Rand
	max  int
	seen int64
	vals []float64
}

func newReservoir(max int, seed uint64) *reservoir {
	return &reservoir{rng: rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15)), max: max}
}

func (r *reservoir) add(v float64) {
	r.seen++
	if len(r.vals) < r.max {
		r.vals = append(r.vals, v)
		return
	}
	j := r.rng.Int64N(r.seen)
	if j < int64(r.max) {
		r.vals[j] = v
	}
}

func (r *reservoir) raw() []float64 {
	return append([]float64(nil), r.vals...)
}

func (r *reservoir) summary() latencySummary {
	n := len(r.vals)
	if n == 0 {
		return latencySummary{}
	}
	s := append([]float64(nil), r.vals...)
	sort.Float64s(s)
	return latencySummary{
		N:     int(r.seen),
		P50Ms: percentile(s, 0.50),
		P95Ms: percentile(s, 0.95),
		P99Ms: percentile(s, 0.99),
		MaxMs: s[n-1],
	}
}

// latRec — потокобезопасная обёртка резервуара для генератора.
type latRec struct {
	mu sync.Mutex
	r  *reservoir
}

func newLatRec(max int, seed uint64) *latRec { return &latRec{r: newReservoir(max, seed)} }

func (l *latRec) add(v float64) {
	if v < 0 || math.IsNaN(v) || math.IsInf(v, 0) {
		return
	}
	l.mu.Lock()
	l.r.add(v)
	l.mu.Unlock()
}

func (l *latRec) summary() latencySummary {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.r.summary()
}
