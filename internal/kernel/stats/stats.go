// Package stats — статистика измерений трафика (M12): формализованные
// метрики (источник, область, поколение, последовательность, время,
// длительность, RX/TX, скорость, достоверность), кольцевой буфер истории
// и проверка дельт. Чистое ядро: системное время передаётся явно, I/O нет.
//
// Разделение источников: интерфейс (interface), процесс/приложение
// (process), служебные пробы (service). Общий счётчик интерфейса не
// представляется трафиком одного приложения — Source/Scope это фиксируют.
package stats

// Область измерения (Scope).
const (
	ScopeInterface = "interface" // счётчик интерфейса (общий, не приложения)
	ScopeProcess   = "process"   // процесс/приложение
	ScopeService   = "service"   // служебные пробы
)

// Максимальная длительность интервала (мс): разрыв больше — дельта неизвестна.
const MaxIntervalMS = int64(30_000)

// RingSize — размер кольцевого буфера истории (60 интервалов).
const RingSize = 60

// Measurement — формализованная точка измерения.
type Measurement struct {
	Source     string  // источник (linux_tun, ...)
	Scope      string  // область: interface | process | service
	Generation int     // поколение источника (смена — дельта неизвестна)
	Seq        int64   // номер последовательности (монотонный в поколении)
	TimeMS     int64   // время измерения (unix-мс, передаётся явно)
	DurationMS int64   // длительность интервала (мс)
	RX         uint64  // байты получено (накопительный счётчик источника)
	TX         uint64  // байты отправлено (накопительный счётчик источника)
	RateBPS    float64 // скорость, байт/с (0 — нулевая длительность/трафик)
	Valid      bool    // достоверность дельты (false — неизвестная дельта)
}

// Point — точка истории: измерение + вычисленная дельта за интервал.
type Point struct {
	Measurement
	DeltaRX uint64 // байт получено за интервал
	DeltaTX uint64 // байт отправлено за интервал
}

// Series — кольцевой буфер истории измерений одного источника с проверкой
// дельт. Первая точка, смена поколения, уменьшение счётчика, неверное время
// и разрыв более MaxIntervalMS дают неизвестную дельту (Valid=false).
// Настоящий нулевой трафик остаётся нулём (delta=0, Valid=true).
type Series struct {
	source     string
	generation int
	seq        int64
	lastTime   int64
	lastRX     uint64
	lastTX     uint64
	started    bool
	points     []Point
}

// NewSeries создаёт серию источника.
func NewSeries(source string) *Series {
	return &Series{source: source, generation: -1}
}

// Add добавляет измерение и возвращает точку истории (дельта вычисляется
// по предыдущей точке; достоверность — по правилам проверки).
func (s *Series) Add(m Measurement) Point {
	p := Point{Measurement: m}
	switch {
	case !s.started:
		// Первая точка: дельта неизвестна (нет предыдущего измерения).
		p.Valid = false
	case m.Generation != s.generation:
		// Смена поколения источника: счётчики сброшены — дельта неизвестна.
		p.Valid = false
	case m.TimeMS <= s.lastTime:
		// Неверное время (не монотонно): дельта неизвестна.
		p.Valid = false
	case m.DurationMS <= 0 || m.DurationMS > MaxIntervalMS:
		// Разрыв более предела (или нулевая длительность): дельта неизвестна.
		p.Valid = false
	case m.RX < s.lastRX || m.TX < s.lastTX:
		// Уменьшение счётчика (сброс/переполнение): дельта неизвестна.
		p.Valid = false
	default:
		p.DeltaRX = m.RX - s.lastRX
		p.DeltaTX = m.TX - s.lastTX
		p.Valid = true
		if m.DurationMS > 0 {
			p.RateBPS = (float64(p.DeltaRX) + float64(p.DeltaTX)) / (float64(m.DurationMS) / 1000.0)
		}
	}
	s.started = true
	s.generation = m.Generation
	s.seq = m.Seq
	s.lastTime = m.TimeMS
	s.lastRX = m.RX
	s.lastTX = m.TX
	s.points = append(s.points, p)
	if len(s.points) > RingSize {
		s.points = s.points[len(s.points)-RingSize:]
	}
	return p
}

// Points — копия истории (старые в начале).
func (s *Series) Points() []Point {
	return append([]Point{}, s.points...)
}

// Last — последняя точка (nil — история пуста).
func (s *Series) Last() *Point {
	if len(s.points) == 0 {
		return nil
	}
	p := s.points[len(s.points)-1]
	return &p
}
