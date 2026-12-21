package quality

import (
	"testing"
	"time"
)

// FuzzOnBytes — произвольные длины, направления и смещения времени не
// должны паниковать, ломать монотонность или давать отрицательный goodput.
func FuzzOnBytes(f *testing.F) {
	f.Add("example.com", uint8(0), int64(1024), int64(0))
	f.Add("example.com", uint8(1), int64(-5), int64(1))
	f.Add("", uint8(2), int64(9_000_000_000_000), int64(-10))
	f.Add("cdn.example", uint8(0), int64(0), int64(400_000_000))

	f.Fuzz(func(t *testing.T, host string, dir uint8, bytes int64, offsetSec int64) {
		clk := &fakeClock{t: baseTime()}
		tr := NewTracker(clk.Now)
		key := testKey(host)
		now := baseTime().Add(time.Duration(offsetSec) * time.Second)
		tr.OnBytes(key, Direction(dir%3), bytes, now)
		tr.OnBytesOnce(uint64(dir)+1, key, Direction(dir%3), bytes, now)
		tr.OnBytes(key, Direction(dir%2), bytes, now)
		if gp, ok := tr.Goodput(key, Direction(dir%2), 10*time.Second, now); ok {
			if gp < 0 {
				t.Fatalf("negative goodput %v", gp)
			}
		}
		if cov, ok := tr.Coverage(key, now); ok && (cov < 0 || cov > RingSeconds) {
			t.Fatalf("coverage out of range: %d", cov)
		}
		_ = tr.Keys()
		_ = tr.Windows(key, now)
		_ = tr.Overflow()
		tr.Clear(key)
		tr.ClearAll()
	})
}

// FuzzOnRTT — RTT/jitter/потери: нет паники, jitter не отрицателен и конечен.
func FuzzOnRTT(f *testing.F) {
	f.Add("example.com", 20.0, int64(0))
	f.Add("example.com", 0.0, int64(1))
	f.Add("x", -1.5, int64(-5))

	f.Fuzz(func(t *testing.T, host string, rtt float64, offsetSec int64) {
		clk := &fakeClock{t: baseTime()}
		tr := NewTracker(clk.Now)
		key := testKey(host)
		base := baseTime()
		for i := 0; i < 3; i++ {
			clk.t = base.Add(time.Duration(offsetSec+int64(i)) * time.Second)
			tr.OnRTT(key, rtt)
		}
		if j, ok := tr.Jitter(key); ok {
			if j < 0 || j != j { // NaN проверяется как j != j
				t.Fatalf("bad jitter %v", j)
			}
		}
		tr.OnLoss(key, int64(rtt), int64(offsetSec), 0, 0)
		tr.OnOpenOK(key)
		tr.OnOpenError(key)
		if r, ok := tr.OpenErrorRate(key, clk.t); ok && (r < 0 || r > 1) {
			t.Fatalf("open error rate out of range: %v", r)
		}
	})
}
