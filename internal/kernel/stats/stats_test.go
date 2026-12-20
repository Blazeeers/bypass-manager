package stats

import "testing"

// M12: проверка дельт и кольцевого буфера на синтетических часах.

func m(seq, gen, timeMS, durMS int64, rx, tx uint64) Measurement {
	return Measurement{Source: "linux_tun", Scope: ScopeInterface, Generation: int(gen), Seq: seq, TimeMS: timeMS, DurationMS: durMS, RX: rx, TX: tx}
}

// TestSeriesFirstPointUnknownDelta — первая точка: дельта неизвестна.
func TestSeriesFirstPointUnknownDelta(t *testing.T) {
	s := NewSeries("linux_tun")
	p := s.Add(m(1, 1, 1000, 1000, 100, 50))
	if p.Valid {
		t.Error("первая точка должна иметь неизвестную дельту")
	}
	if p.DeltaRX != 0 || p.DeltaTX != 0 {
		t.Errorf("дельта первой точки = %d/%d", p.DeltaRX, p.DeltaTX)
	}
}

// TestSeriesValidDelta — нормальная дельта и скорость.
func TestSeriesValidDelta(t *testing.T) {
	s := NewSeries("linux_tun")
	s.Add(m(1, 1, 1000, 1000, 100, 50))
	p := s.Add(m(2, 1, 2000, 1000, 300, 150))
	if !p.Valid {
		t.Error("дельта должна быть достоверной")
	}
	if p.DeltaRX != 200 || p.DeltaTX != 100 {
		t.Errorf("дельта = %d/%d, хотим 200/100", p.DeltaRX, p.DeltaTX)
	}
	// Скорость: (200+100) байт за 1000 мс = 300 байт/с.
	if p.RateBPS != 300 {
		t.Errorf("скорость = %v, хотим 300", p.RateBPS)
	}
}

// TestSeriesZeroTrafficStaysZero — настоящий нулевой трафик остаётся нулём
// (дельта 0, достоверна), не «неизвестная дельта».
func TestSeriesZeroTrafficStaysZero(t *testing.T) {
	s := NewSeries("linux_tun")
	s.Add(m(1, 1, 1000, 1000, 100, 50))
	p := s.Add(m(2, 1, 2000, 1000, 100, 50))
	if !p.Valid {
		t.Error("нулевой трафик должен быть достоверным")
	}
	if p.DeltaRX != 0 || p.DeltaTX != 0 {
		t.Errorf("нулевая дельта = %d/%d", p.DeltaRX, p.DeltaTX)
	}
	if p.RateBPS != 0 {
		t.Errorf("нулевая скорость = %v", p.RateBPS)
	}
}

// TestSeriesGenerationChange — смена поколения: дельта неизвестна.
func TestSeriesGenerationChange(t *testing.T) {
	s := NewSeries("linux_tun")
	s.Add(m(1, 1, 1000, 1000, 100, 50))
	p := s.Add(m(1, 2, 2000, 1000, 500, 500))
	if p.Valid {
		t.Error("смена поколения должна давать неизвестную дельту")
	}
}

// TestSeriesCounterDecrease — уменьшение счётчика (сброс): дельта неизвестна.
func TestSeriesCounterDecrease(t *testing.T) {
	s := NewSeries("linux_tun")
	s.Add(m(1, 1, 1000, 1000, 1000, 1000))
	p := s.Add(m(2, 1, 2000, 1000, 500, 500))
	if p.Valid {
		t.Error("уменьшение счётчика должно давать неизвестную дельту")
	}
}

// TestSeriesBadTime — неверное время (не монотонно): дельта неизвестна.
func TestSeriesBadTime(t *testing.T) {
	s := NewSeries("linux_tun")
	s.Add(m(1, 1, 2000, 1000, 100, 50))
	p := s.Add(m(2, 1, 1000, 1000, 200, 60)) // время уменьшилось
	if p.Valid {
		t.Error("неверное время должно давать неизвестную дельту")
	}
}

// TestSeriesGapOverLimit — разрыв более 30 с: дельта неизвестна; ровно 30 с
// — достоверна.
func TestSeriesGapOverLimit(t *testing.T) {
	s := NewSeries("linux_tun")
	s.Add(m(1, 1, 1000, 1000, 100, 50))
	// Ровно 30 с (30000 мс) — граница: достоверна.
	p := s.Add(m(2, 1, 31000, 30000, 200, 60))
	if !p.Valid {
		t.Error("разрыв ровно 30 с должен быть достоверным")
	}
	// Разрыв 31 с — неизвестна.
	p = s.Add(m(3, 1, 62000, 31000, 300, 70))
	if p.Valid {
		t.Error("разрыв более 30 с должен давать неизвестную дельту")
	}
}

// TestSeriesLargeCounter — большой счётчик без переполнения.
func TestSeriesLargeCounter(t *testing.T) {
	s := NewSeries("linux_tun")
	big := uint64(1) << 62
	s.Add(m(1, 1, 1000, 1000, big, big))
	p := s.Add(m(2, 1, 2000, 1000, big+1000, big+500))
	if !p.Valid || p.DeltaRX != 1000 || p.DeltaTX != 500 {
		t.Errorf("большой счётчик: valid=%v delta=%d/%d", p.Valid, p.DeltaRX, p.DeltaTX)
	}
}

// TestSeriesRingBuffer60_61 — 60 точек сохраняется, 61-я вытесняет первую.
func TestSeriesRingBuffer60_61(t *testing.T) {
	s := NewSeries("linux_tun")
	var time int64 = 1000
	for seq := int64(1); seq <= 61; seq++ {
		s.Add(m(seq, 1, time, 1000, uint64(seq)*100, uint64(seq)*50))
		time += 1000
	}
	pts := s.Points()
	if len(pts) != RingSize {
		t.Fatalf("история = %d точек, хотим %d", len(pts), RingSize)
	}
	// Первая сохранённая — seq=2 (seq=1 вытеснена).
	if pts[0].Seq != 2 {
		t.Errorf("первая точка seq=%d, хотим 2", pts[0].Seq)
	}
	if pts[len(pts)-1].Seq != 61 {
		t.Errorf("последняя точка seq=%d, хотим 61", pts[len(pts)-1].Seq)
	}
}

// TestSeriesZeroDurationNoDivision — нулевая длительность: дельта неизвестна,
// деления на ноль нет.
func TestSeriesZeroDurationNoDivision(t *testing.T) {
	s := NewSeries("linux_tun")
	s.Add(m(1, 1, 1000, 1000, 100, 50))
	p := s.Add(m(2, 1, 2000, 0, 200, 60))
	if p.Valid {
		t.Error("нулевая длительность должна давать неизвестную дельту")
	}
	if p.RateBPS != 0 {
		t.Errorf("скорость при нулевой длительности = %v, хотим 0", p.RateBPS)
	}
}
