package quality

import (
	"testing"
	"time"
)

// BenchmarkTrackerTick — такт пассивного трекера: приём байт и продвижение
// секунды активного ключа.
func BenchmarkTrackerTick(b *testing.B) {
	clk := &fakeClock{t: baseTime()}
	tr := NewTracker(clk.Now)
	key := testKey("bench.example")
	tr.OnDemand(key, DirDownload, true)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		clk.t = clk.t.Add(time.Second)
		tr.OnBytes(key, DirDownload, 1400*1024, clk.t)
		tr.Tick(clk.t)
	}
}

// BenchmarkScore — оценка кандидата класса video с полным набором метрик.
func BenchmarkScore(b *testing.B) {
	m := Metrics{
		RTTMS: Measured(40), JitterMS: Measured(8), Loss: Measured(0.004),
		Goodput: Measured(1_200_000), OpenErrors: Measured(0.01),
		RTTBeforeVPN: Measured(5),
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_, _ = Score(m, 2_000_000, true, ClassVideo)
	}
}
