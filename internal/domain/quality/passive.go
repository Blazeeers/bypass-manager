package quality

import (
	"math"
	"sort"
	"sync"
	"time"
)

// Размеры колец пассивного трекера (план §6):
//   - 30 секундных ячеек у активного ключа (только у ключа, по которому были
//     наблюдения; на неактивный адрес ничего не выделяется);
//   - история 5 минут из 30 десятисекундных агрегатов, каждый из двух
//     пятисекундных половин (нужны для медианы 5-секундных окон классификатора).
const (
	RingSeconds    = 30
	WindowSeconds  = 5
	BucketSeconds  = 10
	HistoryBuckets = 30
	HistorySeconds = HistoryBuckets * BucketSeconds

	maxFlows = 1024 // сколько flowID помнит OnBytesOnce (anti-double-pass)
)

// cell — секундная ячейка кольца активного ключа.
type cell struct {
	sec     int64
	bytes   [2]int64
	demand  [2]bool
	touched bool   // в секунду были наблюдения или удерживался спрос
	openOK  uint32 // успешные открытия за секунду
	openErr uint32 // ошибки открытия за секунду
}

// histHalf — агрегат пяти секунд (половина десятисекундного бакета).
type histHalf struct {
	bytes     [2]int64
	covered   uint8 // сколько секунд окна покрыто наблюдением
	demandSec [2]uint8
	// sustained — устойчивая скорость хвоста окна: минимум секундных
	// скоростей секунд 2..5 окна (первая секунда исключена, чтобы быстрый
	// первый фрагмент не маскировал медленный хвост), байт/с.
	sustained [2]float64
	valid     bool // покрыты все 5 секунд
}

// histBucket — десятисекундный агрегат истории.
type histBucket struct {
	idx     int64 // номер интервала sec/10; -1 — пусто
	half    [2]histHalf
	halfMin [2]int64 // минимум секундных байт текущей половины (секунды 2..5)
}

// JitterAlpha — коэффициент EWMA jitter: |Δ| соседних RTT, 1/16 (план §3 п.5).
const JitterAlpha = 1.0 / 16

// TrackerConfig — пороги достоверности активных/пассивных измерений (план §3
// п.5): jitter EWMA alpha, минимум пар RTT/jitter (5), минимум нумерованных
// пакетов для потерь (30), срок свежести (120 с). Нулевые поля заменяются
// значениями DefaultTrackerConfig.
type TrackerConfig struct {
	Alpha      float64
	MinPairs   int
	MinPackets int
	Freshness  time.Duration
}

// DefaultTrackerConfig — значения по умолчанию (план §3 п.5).
func DefaultTrackerConfig() TrackerConfig {
	return TrackerConfig{
		Alpha:      JitterAlpha,
		MinPairs:   5,
		MinPackets: 30,
		Freshness:  120 * time.Second,
	}
}

func (c TrackerConfig) normalize() TrackerConfig {
	d := DefaultTrackerConfig()
	if !validNumber(c.Alpha) || c.Alpha <= 0 || c.Alpha > 1 {
		c.Alpha = d.Alpha
	}
	if c.MinPairs <= 0 {
		c.MinPairs = d.MinPairs
	}
	if c.MinPackets <= 0 {
		c.MinPackets = d.MinPackets
	}
	if c.Freshness <= 0 {
		c.Freshness = d.Freshness
	}
	return c
}

// UDPObservation — результат одной серии нумерованных UDP-проб доверенного
// ответчика (план §3 п.4–5). RTTMS/JitterMS/​Loss вычислены клиентом пробы:
// RTT — по совпавшей паре с монотонными часами, Jitter — EWMA |Δ| (alpha
// 1/16), Loss — доля ненайденных номеров после окна переупорядочивания.
// Received — число уникальных полученных номеров (включая переставленные, без
// дублей). Каждая серия — снимок: счётчики перезаписывают прошлые.
type UDPObservation struct {
	RTTMS      float64
	JitterMS   float64
	Loss       float64
	Pairs      int
	Sent       int
	Received   int
	Reordered  int
	Duplicated int
}

// flowEntry — сколько суммарных полезных байт потока уже учтено по направлениям.
type flowEntry struct {
	key   Key
	total [2]int64
}

// keyState — всё состояние активного ключа. Кольца встроены в структуру,
// поэтому на активный ключ приходится одна аллокация keyState, а на
// неактивный — ни одной.
type keyState struct {
	ring     [RingSeconds]cell
	hist     [HistoryBuckets]histBucket
	lastSec  int64
	demand   [2]bool
	measured [2]bool // по направлению были байты или подтверждённый спрос

	// RTT/jitter: только парные измерения одного ключа.
	haveRTT    bool
	prevRTT    float64
	lastRTT    float64
	haveJitter bool
	jitter     float64
	pairs      int       // число пар RTT (для минимума пар в Quality)
	rttAt      time.Time // время последней пары

	// Потери по нумерованным подтверждаемым запросам.
	haveLoss bool
	loss     float64
	sent     int       // сколько номеров отправлено в последнем наблюдении
	lossAt   time.Time // время последнего наблюдения потерь

	// Счётчики UDP-пробы (дубли и перестановки — отдельно от потерь).
	reordered  int
	duplicated int
}

// Tracker — пассивный счётчик полезных байт, спроса, RTT/jitter, потерь и
// ошибок открытия. Потокобезопасен. Содержимое соединений не видит.
type Tracker struct {
	mu       sync.Mutex
	nowFn    func() time.Time
	cfg      TrackerConfig
	states   map[Key]*keyState
	flows    map[uint64]*flowEntry
	flowSeq  []uint64
	overflow uint64
}

// NewTracker создаёт трекер с DefaultTrackerConfig. now — источник времени
// для методов без now (OnDemand, OnRTT, OnLoss, OnOpenOK, OnOpenError);
// nil → time.Now.
func NewTracker(now func() time.Time) *Tracker {
	return NewTrackerWithConfig(now, DefaultTrackerConfig())
}

// NewTrackerWithConfig создаёт трекер с заданными порогами достоверности;
// нулевые поля конфига заменяются значениями DefaultTrackerConfig.
func NewTrackerWithConfig(now func() time.Time, cfg TrackerConfig) *Tracker {
	if now == nil {
		now = time.Now
	}
	return &Tracker{
		nowFn:  now,
		cfg:    cfg.normalize(),
		states: make(map[Key]*keyState),
		flows:  make(map[uint64]*flowEntry),
	}
}

func slot(sec int64) int64 {
	m := sec % RingSeconds
	if m < 0 {
		m += RingSeconds
	}
	return m
}

func newKeyState() *keyState {
	ks := &keyState{lastSec: -1}
	for i := range ks.hist {
		ks.hist[i].idx = -1
	}
	return ks
}

func ensureState(s map[Key]*keyState, key Key) *keyState {
	ks := s[key]
	if ks == nil {
		ks = newKeyState()
		s[key] = ks
	}
	return ks
}

func addSat(a, b int64) (int64, bool) {
	if b > 0 && a > math.MaxInt64-b {
		return math.MaxInt64, false
	}
	if b < 0 && a < math.MinInt64-b {
		return math.MinInt64, false
	}
	return a + b, true
}

// advanceLocked переводит ключ на секунду sec. Пропущенные такты
// достраиваются нулевыми секундами с унаследованным спросом (зависшие
// интервалы при спросе не исключаются), старые секунды уходят в историю.
// Время назад игнорируется (монотонность — обязанность вызывающего).
func (t *Tracker) advanceLocked(ks *keyState, sec int64, now time.Time) bool {
	if ks.lastSec == sec {
		return true
	}
	if ks.lastSec == -1 {
		ks.lastSec = sec
		ks.ring[slot(sec)] = cell{sec: sec, demand: ks.demand, touched: ks.demand[0] || ks.demand[1]}
		return true
	}
	if sec < ks.lastSec {
		return false
	}
	start := ks.lastSec
	if sec-start > HistorySeconds {
		start = sec - HistorySeconds
	}
	for s := start; s < sec; s++ {
		sl := slot(s)
		var c cell
		if ks.ring[sl].sec == s {
			c = ks.ring[sl]
		} else {
			// пропущенный такт: байт нет, спрос наследуется
			c = cell{sec: s, demand: ks.demand, touched: ks.demand[0] || ks.demand[1]}
			ks.ring[sl] = c
		}
		t.finalizeLocked(ks, s, &c)
	}
	ks.ring[slot(sec)] = cell{sec: sec, demand: ks.demand, touched: ks.demand[0] || ks.demand[1]}
	ks.lastSec = sec
	return true
}

// finalizeLocked складывает завершённую секунду в 5/10-секундную историю.
func (t *Tracker) finalizeLocked(ks *keyState, s int64, c *cell) {
	if !c.touched && !c.demand[0] && !c.demand[1] {
		return
	}
	bidx := s / BucketSeconds
	b := &ks.hist[slot(bidx)] // slot работает по модулю 30 для любых int64
	if b.idx != bidx {
		*b = histBucket{idx: bidx, halfMin: [2]int64{math.MaxInt64, math.MaxInt64}}
	}
	pos := int(s % BucketSeconds)
	h := pos / 5
	half := &b.half[h]
	if pos%5 == 0 {
		*half = histHalf{}
		b.halfMin = [2]int64{math.MaxInt64, math.MaxInt64}
	}
	if c.touched {
		half.covered++
	}
	for d := 0; d < 2; d++ {
		if v, ok := addSat(half.bytes[d], c.bytes[d]); ok {
			half.bytes[d] = v
		} else {
			half.bytes[d] = math.MaxInt64
			t.overflow++
		}
		if c.demand[d] {
			half.demandSec[d]++
		}
		if pos%5 >= 1 && c.bytes[d] < b.halfMin[d] {
			b.halfMin[d] = c.bytes[d]
		}
	}
	if pos%5 == 4 {
		if half.covered == WindowSeconds {
			half.valid = true
			for d := 0; d < 2; d++ {
				m := b.halfMin[d]
				if m == math.MaxInt64 {
					m = 0
				}
				half.sustained[d] = float64(m)
			}
		}
	}
}

// Overflow — число отброшенных некорректных наблюдений: отрицательные байты,
// переполнение счётчиков, нечисловые/неположительные RTT, неверные потери и
// сброс счётчика потока назад в OnBytesOnce.
func (t *Tracker) Overflow() uint64 {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.overflow
}

func (t *Tracker) onBytesLocked(key Key, dir Direction, usefulBytes int64, now time.Time) int64 {
	if dir != DirDownload && dir != DirUpload {
		t.overflow++
		return 0
	}
	if usefulBytes < 0 {
		t.overflow++
		return 0
	}
	if usefulBytes == 0 {
		return 0
	}
	sec := now.Unix()
	ks := ensureState(t.states, key)
	if !t.advanceLocked(ks, sec, now) {
		return 0 // время назад: наблюдение устарело
	}
	c := &ks.ring[slot(sec)]
	sum, ok := addSat(c.bytes[dir], usefulBytes)
	if !ok {
		t.overflow++
		return 0
	}
	c.bytes[dir] = sum
	c.touched = true
	ks.measured[dir] = true
	return usefulBytes
}

// OnBytes учитывает успешно записанные полезные байты направления (без
// заголовков SOCKS). usefulBytes — приращение с прошлого вызова; сумма
// хранится в uint64-смысле int64, переполнение и отрицательные значения
// отбрасываются со счётчиком Overflow. Возвращает принятые байты (0 —
// наблюдение отброшено). Секунда определяется now.Unix(); вызовы с одним now
// накапливаются (нулевой интервал), пропущенные секунды достраиваются.
func (t *Tracker) OnBytes(key Key, dir Direction, usefulBytes int64, now time.Time) int64 {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.onBytesLocked(key, dir, usefulBytes, now)
}

// OnBytesOnce — вариант OnBytes для локального relay, через который поток
// проходит дважды (вход и выход релея). usefulBytes здесь — НАКОПЛЕННЫЙ
// счётчик потока flowID в этом направлении, а не дельта: повторный проход с
// тем же или меньшим значением игнорируется, учитывается только прирост.
// Если счётчик потока сбросился (меньше уже учтённого), принимается новая
// база; сброс фиксируется в Overflow. Возвращает учтённые сейчас байты.
func (t *Tracker) OnBytesOnce(flowID uint64, key Key, dir Direction, usefulBytes int64, now time.Time) int64 {
	if dir != DirDownload && dir != DirUpload {
		t.mu.Lock()
		t.overflow++
		t.mu.Unlock()
		return 0
	}
	if usefulBytes < 0 {
		t.mu.Lock()
		t.overflow++
		t.mu.Unlock()
		return 0
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	fe := t.flows[flowID]
	if fe == nil {
		if len(t.flows) >= maxFlows {
			// вытесняем самый старый поток
			old := t.flowSeq[0]
			t.flowSeq = t.flowSeq[1:]
			delete(t.flows, old)
		}
		fe = &flowEntry{key: key}
		t.flows[flowID] = fe
		t.flowSeq = append(t.flowSeq, flowID)
	} else if fe.key != key {
		// flowID уникален в пределах открытия; смена ключа — новый поток
		*fe = flowEntry{key: key}
	}
	prev := fe.total[dir]
	if usefulBytes < prev {
		t.overflow++ // сброс счётчика: принимаем новую базу
		prev = 0
	}
	delta := usefulBytes - prev
	if delta == 0 {
		return 0
	}
	accepted := t.onBytesLocked(key, dir, delta, now)
	if accepted == delta {
		fe.total[dir] = usefulBytes
	}
	return accepted
}

// OnDemand устанавливает сигнал подтверждённого спроса направления
// (незавершённая контролируемая загрузка, доступная очередь отправки,
// длительная запись при данных, серия активных потоков). Вызывающий не
// выставляет его по медленному получателю, backpressure, паузе плеера,
// маленькой телеметрии или одностороннему UDP без достоверного подтверждения.
// Пока спрос удерживается, пропущенные секунды считаются зависшими (0 байт),
// а не исключаются из знаменателя.
func (t *Tracker) OnDemand(key Key, dir Direction, on bool) {
	if dir != DirDownload && dir != DirUpload {
		return
	}
	now := t.nowFn()
	sec := now.Unix()
	t.mu.Lock()
	defer t.mu.Unlock()
	ks := ensureState(t.states, key)
	if !t.advanceLocked(ks, sec, now) {
		return
	}
	ks.demand[dir] = on
	c := &ks.ring[slot(sec)]
	if on {
		c.demand[dir] = true
		c.touched = true
		ks.measured[dir] = true
	} else {
		c.demand[dir] = false
	}
}

// OnRTT учитывает парное измерение RTT до цели (мс). Неположительные и
// нечисловые значения отбрасываются. Jitter — EWMA модуля разности соседних
// сопоставимых RTT с коэффициентом Alpha из конфига (по умолчанию 1/16):
// первая пара задаёт начальное значение. Считается число пар и время
// последней пары для минимумов и свежести Quality.
func (t *Tracker) OnRTT(key Key, rttMS float64) {
	if math.IsNaN(rttMS) || math.IsInf(rttMS, 0) || rttMS <= 0 {
		t.mu.Lock()
		t.overflow++
		t.mu.Unlock()
		return
	}
	now := t.nowFn()
	sec := now.Unix()
	t.mu.Lock()
	defer t.mu.Unlock()
	ks := ensureState(t.states, key)
	if !t.advanceLocked(ks, sec, now) {
		return
	}
	c := &ks.ring[slot(sec)]
	c.touched = true
	if ks.haveRTT {
		d := math.Abs(rttMS - ks.prevRTT)
		if !ks.haveJitter {
			ks.jitter = d
			ks.haveJitter = true
		} else {
			alpha := t.cfg.Alpha
			ks.jitter += alpha * (d - ks.jitter)
		}
	}
	ks.prevRTT = rttMS
	ks.lastRTT = rttMS
	ks.haveRTT = true
	ks.pairs++
	ks.rttAt = now
}

// RTT возвращает последний измеренный RTT (мс) и признак наличия измерения.
func (t *Tracker) RTT(key Key) (float64, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	ks := t.states[key]
	if ks == nil || !ks.haveRTT {
		return 0, false
	}
	return ks.lastRTT, true
}

// Jitter возвращает EWMA jitter (мс) и признак наличия хотя бы одной пары RTT.
func (t *Tracker) Jitter(key Key) (float64, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	ks := t.states[key]
	if ks == nil || !ks.haveJitter {
		return 0, false
	}
	return ks.jitter, true
}

// OnLoss учитывает потери только по нумерованным подтверждаемым запросам:
// sent — отправлено, acked — подтверждено уникально, reordered — пришло с
// переупорядочением (не потеря), duplicated — повторные подтверждения
// (не потеря и не отдельное подтверждение). Потери = clamp(sent-acked-reordered,
// 0, sent) / sent ∈ [0,1]. Некорректные значения (sent<=0, отрицательные
// счётчики) отбрасываются. Возвращает долю потерь и признак измерения.
func (t *Tracker) OnLoss(key Key, sent, acked, reordered, duplicated int64) (float64, bool) {
	if sent <= 0 || acked < 0 || reordered < 0 || duplicated < 0 {
		t.mu.Lock()
		t.overflow++
		t.mu.Unlock()
		return 0, false
	}
	lost := sent - acked - reordered
	if lost < 0 {
		lost = 0
	}
	if lost > sent {
		lost = sent
	}
	loss := float64(lost) / float64(sent)
	now := t.nowFn()
	sec := now.Unix()
	t.mu.Lock()
	defer t.mu.Unlock()
	ks := ensureState(t.states, key)
	if !t.advanceLocked(ks, sec, now) {
		return 0, false
	}
	ks.ring[slot(sec)].touched = true
	ks.loss = loss
	ks.haveLoss = true
	ks.sent = int(sent)
	ks.lossAt = now
	return loss, true
}

// Loss возвращает последнюю измеренную долю потерь и признак измерения.
func (t *Tracker) Loss(key Key) (float64, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	ks := t.states[key]
	if ks == nil || !ks.haveLoss {
		return 0, false
	}
	return ks.loss, true
}

// ObservedMetrics — сырые последние измерения ключа (без порогов Quality):
// RTT и jitter в мс, потери долей 0..1 с размером выборки. Invalid-поля —
// метрика не измерялась; отсутствие измерения не равно нулю.
type ObservedMetrics struct {
	RTTMS       float64
	JitterMS    float64
	Loss        float64
	RTTValid    bool
	JitterValid bool
	LossValid   bool
	Pairs       int
	LossSample  int
	Reordered   int
	Duplicated  int
}

// Observed возвращает последние измерения ключа для событий и диагностики
// (включая размер выборки потерь и число пар RTT).
func (t *Tracker) Observed(key Key) ObservedMetrics {
	t.mu.Lock()
	defer t.mu.Unlock()
	ks := t.states[key]
	if ks == nil {
		return ObservedMetrics{}
	}
	out := ObservedMetrics{Pairs: ks.pairs, LossSample: ks.sent, Reordered: ks.reordered, Duplicated: ks.duplicated}
	if ks.haveRTT {
		out.RTTMS, out.RTTValid = ks.lastRTT, true
		if ks.haveJitter {
			out.JitterMS, out.JitterValid = ks.jitter, true
		}
	}
	if ks.haveLoss {
		out.Loss, out.LossValid = ks.loss, true
	}
	return out
}

// OnUDPObservation учитывает серию нумерованных UDP-проб доверенного
// ответчика (план §3 п.4–5). RTT/jitter пишутся при Pairs>0 (RTT>0 конечен;
// jitter — при Pairs≥2), потери при Sent>0: Loss ∈ [0,1], иначе доля
// (Sent−Received)/Sent; дубли и перестановки хранятся счётчиками отдельно и
// в потере не участвуют. Время наблюдения — часы трекера.
func (t *Tracker) OnUDPObservation(key Key, o UDPObservation) {
	now := t.nowFn()
	sec := now.Unix()
	t.mu.Lock()
	defer t.mu.Unlock()
	ks := ensureState(t.states, key)
	if !t.advanceLocked(ks, sec, now) {
		return
	}
	ks.ring[slot(sec)].touched = true
	if o.Reordered > 0 {
		ks.reordered = o.Reordered
	} else {
		ks.reordered = 0
	}
	if o.Duplicated > 0 {
		ks.duplicated = o.Duplicated
	} else {
		ks.duplicated = 0
	}
	// RTT ≥ 0: на грубых часах совпавшая пара может дать ровно 0 мс — это
	// измерение, а не отсутствие данных.
	if o.Pairs > 0 && validNumber(o.RTTMS) && o.RTTMS >= 0 {
		ks.lastRTT = o.RTTMS
		ks.haveRTT = true
		ks.pairs = o.Pairs
		ks.rttAt = now
		if o.Pairs >= 2 && validNumber(o.JitterMS) && o.JitterMS >= 0 {
			ks.jitter = o.JitterMS
			ks.haveJitter = true
		}
	}
	if o.Sent > 0 {
		recv := o.Received
		if recv < 0 {
			recv = 0
		}
		if recv > o.Sent {
			recv = o.Sent
		}
		loss := o.Loss
		if !validNumber(loss) || loss < 0 {
			loss = float64(o.Sent-recv) / float64(o.Sent)
		}
		ks.loss = clamp01(loss)
		ks.haveLoss = true
		ks.sent = o.Sent
		ks.lossAt = now
	}
}

// Duplicates возвращает число дублей в последней UDP-серии ключа.
func (t *Tracker) Duplicates(key Key) int {
	t.mu.Lock()
	defer t.mu.Unlock()
	if ks := t.states[key]; ks != nil {
		return ks.duplicated
	}
	return 0
}

// Reordered возвращает число переставленных номеров в последней UDP-серии.
func (t *Tracker) Reordered(key Key) int {
	t.mu.Lock()
	defer t.mu.Unlock()
	if ks := t.states[key]; ks != nil {
		return ks.reordered
	}
	return 0
}

// Quality возвращает достоверные метрики ключа на момент now с учётом
// порогов TrackerConfig: RTT и jitter — только при pairs ≥ MinPairs и
// свежести последней пары ≤ Freshness; потери — при sent ≥ MinPackets и
// свежести ≤ Freshness; goodput — из Goodput(key, DirDownload, Freshness, now)
// (окно равно сроку свежести). ok=false — ни одной достоверной метрики;
// отсутствие измерения не равно нулю. Старые RTT/Jitter/Loss не меняются и
// порогов не применяют.
func (t *Tracker) Quality(key Key, now time.Time) (Metrics, bool) {
	var m Metrics
	t.mu.Lock()
	ks := t.states[key]
	if ks != nil {
		fresh := func(at time.Time) bool {
			return !at.IsZero() && now.Sub(at) <= t.cfg.Freshness
		}
		if ks.haveRTT && ks.pairs >= t.cfg.MinPairs && fresh(ks.rttAt) {
			m.RTTMS = Measured(ks.lastRTT)
			if ks.haveJitter {
				m.JitterMS = Measured(ks.jitter)
			}
		}
		if ks.haveLoss && ks.sent >= t.cfg.MinPackets && fresh(ks.lossAt) {
			m.Loss = Measured(ks.loss)
		}
	}
	cfg := t.cfg
	t.mu.Unlock()
	if gp, ok := t.Goodput(key, DirDownload, cfg.Freshness, now); ok && validNumber(gp) && gp >= 0 {
		m.Goodput = Measured(gp)
	}
	ok := m.RTTMS.Valid || m.JitterMS.Valid || m.Loss.Valid || m.Goodput.Valid
	return m, ok
}

func (t *Tracker) onOpen(key Key, ok bool) {
	now := t.nowFn()
	sec := now.Unix()
	t.mu.Lock()
	defer t.mu.Unlock()
	ks := ensureState(t.states, key)
	if !t.advanceLocked(ks, sec, now) {
		return
	}
	c := &ks.ring[slot(sec)]
	c.touched = true
	if ok {
		if c.openOK < math.MaxUint32 {
			c.openOK++
		}
	} else {
		if c.openErr < math.MaxUint32 {
			c.openErr++
		}
	}
}

// OnOpenOK учитывает успешное открытие соединения/пробы.
func (t *Tracker) OnOpenOK(key Key) { t.onOpen(key, true) }

// OnOpenError учитывает ошибку открытия соединения/пробы.
func (t *Tracker) OnOpenError(key Key) { t.onOpen(key, false) }

// OpenErrorRate — доля ошибок открытия за последние 30 секунд (0..1).
// Без открытий возвращает (0,false): отсутствие измерения — не 0%.
func (t *Tracker) OpenErrorRate(key Key, now time.Time) (float64, bool) {
	sec := now.Unix()
	t.mu.Lock()
	defer t.mu.Unlock()
	ks := t.states[key]
	if ks == nil {
		return 0, false
	}
	if !t.advanceLocked(ks, sec, now) {
		return 0, false
	}
	var okN, errN uint64
	for s := sec - RingSeconds + 1; s <= sec; s++ {
		if s < 0 {
			continue
		}
		c := ks.ring[slot(s)]
		if c.sec != s {
			continue
		}
		okN += uint64(c.openOK)
		errN += uint64(c.openErr)
	}
	total := okN + errN
	if total == 0 {
		return 0, false
	}
	return float64(errN) / float64(total), true
}

// Tick переводит все активные ключи на момент now: завершает прошедшие
// секунды (в том числе пропущенные такты) и переносит их в историю.
func (t *Tracker) Tick(now time.Time) {
	sec := now.Unix()
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, ks := range t.states {
		t.advanceLocked(ks, sec, now)
	}
}

// Keys возвращает активные ключи в стабильном порядке.
func (t *Tracker) Keys() []Key {
	t.mu.Lock()
	out := make([]Key, 0, len(t.states))
	for k := range t.states {
		out = append(out, k)
	}
	t.mu.Unlock()
	sort.Slice(out, func(i, j int) bool { return keyLess(out[i], out[j]) })
	return out
}

func keyLess(a, b Key) bool {
	switch {
	case a.NetworkID != b.NetworkID:
		return a.NetworkID < b.NetworkID
	case a.PolicyRevision != b.PolicyRevision:
		return a.PolicyRevision < b.PolicyRevision
	case a.RuleScope != b.RuleScope:
		return a.RuleScope < b.RuleScope
	case a.Protocol != b.Protocol:
		return a.Protocol < b.Protocol
	case a.Family != b.Family:
		return a.Family < b.Family
	case a.Host != b.Host:
		return a.Host < b.Host
	case a.Port != b.Port:
		return a.Port < b.Port
	case a.Path != b.Path:
		return a.Path < b.Path
	case a.NodeID != b.NodeID:
		return a.NodeID < b.NodeID
	default:
		return a.StrategyGeneration < b.StrategyGeneration
	}
}

// Coverage — сколько секунд из последних 30 покрыто наблюдениями ключа.
// ok=false при отсутствии данных (null, а не 0 секунд наблюдения).
func (t *Tracker) Coverage(key Key, now time.Time) (int, bool) {
	sec := now.Unix()
	t.mu.Lock()
	defer t.mu.Unlock()
	ks := t.states[key]
	if ks == nil {
		return 0, false
	}
	if !t.advanceLocked(ks, sec, now) {
		return 0, false
	}
	n := 0
	for s := sec - RingSeconds + 1; s <= sec; s++ {
		if s < 0 {
			continue
		}
		c := ks.ring[slot(s)]
		if c.sec == s && c.touched {
			n++
		}
	}
	if n == 0 {
		return 0, false
	}
	return n, true
}

// LastSeen возвращает секунду последнего наблюдения ключа (по кольцу, а
// старше 30 с — по пятисекундным половинам истории) и признак наличия данных.
func (t *Tracker) LastSeen(key Key, now time.Time) (time.Time, bool) {
	sec := now.Unix()
	t.mu.Lock()
	defer t.mu.Unlock()
	ks := t.states[key]
	if ks == nil {
		return time.Time{}, false
	}
	if !t.advanceLocked(ks, sec, now) {
		return time.Time{}, false
	}
	for s := sec; s >= sec-RingSeconds+1 && s >= 0; s-- {
		c := ks.ring[slot(s)]
		if c.sec == s && c.touched {
			return time.Unix(s, 0).UTC(), true
		}
	}
	toUnit := sec / 5
	fromUnit := (sec - HistorySeconds) / 5
	for u := toUnit; u >= fromUnit; u-- {
		b := &ks.hist[slot(u/2)]
		if b.idx != u/2 {
			continue
		}
		if b.half[u%2].covered > 0 {
			end := time.Unix((u+1)*5, 0).UTC()
			if end.After(now) {
				end = now.UTC()
			}
			return end, true
		}
	}
	return time.Time{}, false
}

// Bucket — десятисекундный агрегат истории ключа (единицы: байты и секунды).
type Bucket struct {
	Index     int64
	Start     time.Time
	End       time.Time
	Bytes     [2]int64
	Covered   uint8 // покрытых секунд 0..10
	DemandSec [2]uint8
	Valid     bool // покрыты все 10 секунд
}

// Buckets возвращает десятисекундные агрегаты истории ключа за последние
// 5 минут по возрастанию времени; пустые агрегаты пропускаются.
func (t *Tracker) Buckets(key Key, now time.Time) []Bucket {
	sec := now.Unix()
	t.mu.Lock()
	defer t.mu.Unlock()
	ks := t.states[key]
	if ks == nil {
		return nil
	}
	if !t.advanceLocked(ks, sec, now) {
		return nil
	}
	fromB := (sec - HistorySeconds) / BucketSeconds
	toB := sec / BucketSeconds
	var out []Bucket
	for idx := fromB; idx <= toB; idx++ {
		b := &ks.hist[slot(idx)]
		if b.idx != idx {
			continue
		}
		bk := Bucket{
			Index: idx,
			Start: time.Unix(idx*BucketSeconds, 0).UTC(),
			End:   time.Unix((idx+1)*BucketSeconds, 0).UTC(),
		}
		for h := 0; h < 2; h++ {
			half := b.half[h]
			if half.covered == 0 && half.demandSec[0] == 0 && half.demandSec[1] == 0 {
				continue
			}
			for d := 0; d < 2; d++ {
				if v, ok := addSat(bk.Bytes[d], half.bytes[d]); ok {
					bk.Bytes[d] = v
				} else {
					bk.Bytes[d] = math.MaxInt64
				}
				if int(bk.DemandSec[d])+int(half.demandSec[d]) > 255 {
					bk.DemandSec[d] = 255
				} else {
					bk.DemandSec[d] += half.demandSec[d]
				}
			}
			bk.Covered += half.covered
		}
		if bk.Covered == 0 && bk.DemandSec[0] == 0 && bk.DemandSec[1] == 0 {
			continue
		}
		bk.Valid = bk.Covered == BucketSeconds
		if bk.End.After(now) {
			bk.End = now.UTC()
		}
		out = append(out, bk)
	}
	return out
}

// Goodput — полезные байты направления / фактические покрытые секунды
// окна (байт/с). Зависшие секунды при подтверждённом спросе покрыты и входят
// в знаменатель. Окно ≤30 с считается по секундному кольцу точно; окно
// больше 30 с — по пятисекундным агрегатам истории (выравнивание вверх до
// 5 с) плюс текущая секунда. Нет данных → (0,false).
func (t *Tracker) Goodput(key Key, dir Direction, window time.Duration, now time.Time) (float64, bool) {
	if dir != DirDownload && dir != DirUpload {
		return 0, false
	}
	wsec := int64(window / time.Second)
	if wsec <= 0 {
		return 0, false
	}
	sec := now.Unix()
	t.mu.Lock()
	defer t.mu.Unlock()
	ks := t.states[key]
	if ks == nil || !ks.measured[dir] {
		return 0, false
	}
	if !t.advanceLocked(ks, sec, now) {
		return 0, false
	}
	if wsec <= RingSeconds {
		// Завершённые секунды окна [nowSec-wsec, nowSec-1] плюс текущая
		// секунда, если в ней уже есть байты направления (иначе только
		// начавшаяся секунда не считается полной секундой знаменателя).
		lo := sec - wsec
		var bytes, covered int64
		for s := lo; s < sec; s++ {
			if s < 0 {
				continue
			}
			c := ks.ring[slot(s)]
			if c.sec != s || !c.touched {
				continue
			}
			if v, ok := addSat(bytes, c.bytes[dir]); ok {
				bytes = v
			} else {
				bytes = math.MaxInt64
			}
			covered++
		}
		c := ks.ring[slot(sec)]
		if c.sec == sec && c.touched && c.bytes[dir] > 0 {
			if v, ok := addSat(bytes, c.bytes[dir]); ok {
				bytes = v
			} else {
				bytes = math.MaxInt64
			}
			covered++
		}
		if covered == 0 {
			return 0, false
		}
		return float64(bytes) / float64(covered), true
	}
	// >30 с: пятисекундные половины истории, начавшиеся не раньше начала окна
	loUnit := (sec - wsec + 4) / 5
	toUnit := sec / 5
	var bytes, covered int64
	for u := loUnit; u < toUnit; u++ {
		b := &ks.hist[slot(u/2)]
		if b.idx != u/2 {
			continue
		}
		h := b.half[u%2]
		if h.covered == 0 {
			continue
		}
		if v, ok := addSat(bytes, h.bytes[dir]); ok {
			bytes = v
		} else {
			bytes = math.MaxInt64
		}
		covered += int64(h.covered)
	}
	c := ks.ring[slot(sec)]
	if c.sec == sec && c.touched && c.bytes[dir] > 0 {
		if v, ok := addSat(bytes, c.bytes[dir]); ok {
			bytes = v
		}
		covered++
	}
	if covered == 0 {
		return 0, false
	}
	return float64(bytes) / float64(covered), true
}

// Window — завершённое пятисекундное окно истории ключа.
type Window struct {
	Start           time.Time
	End             time.Time
	Unit            int64 // номер окна start.Unix()/5
	Bytes           [2]int64
	Covered         uint8 // покрытых секунд 0..5
	DemandSeconds   [2]uint8
	Sustained       [2]float64 // устойчивая скорость хвоста (мин. секунда 2..5), байт/с
	Valid           bool       // покрыты все 5 секунд
	DemandConfirmed [2]bool    // спрос подтверждён все 5 секунд
}

// Windows возвращает завершённые пятисекундные окна ключа за последние
// 5 минут по возрастанию времени. Пустые (непокрытые) окна пропускаются.
func (t *Tracker) Windows(key Key, now time.Time) []Window {
	sec := now.Unix()
	t.mu.Lock()
	defer t.mu.Unlock()
	ks := t.states[key]
	if ks == nil {
		return nil
	}
	if !t.advanceLocked(ks, sec, now) {
		return nil
	}
	fromUnit := (sec - HistorySeconds) / 5
	toUnit := sec / 5
	var out []Window
	for u := fromUnit; u < toUnit; u++ {
		bidx := u / 2
		b := &ks.hist[slot(bidx)]
		if b.idx != bidx {
			continue
		}
		h := b.half[u%2]
		if h.covered == 0 && h.demandSec[0] == 0 && h.demandSec[1] == 0 {
			continue
		}
		w := Window{
			Start:         time.Unix(u*5, 0).UTC(),
			End:           time.Unix((u+1)*5, 0).UTC(),
			Unit:          u,
			Bytes:         h.bytes,
			Covered:       h.covered,
			DemandSeconds: h.demandSec,
			Sustained:     h.sustained,
			Valid:         h.valid,
		}
		for d := 0; d < 2; d++ {
			w.DemandConfirmed[d] = h.valid && h.demandSec[d] == WindowSeconds
		}
		out = append(out, w)
	}
	return out
}

// Clear сбрасывает состояние ключа (смена сети/поколения стратегии).
func (t *Tracker) Clear(key Key) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.states, key)
	for id, fe := range t.flows {
		if fe.key == key {
			delete(t.flows, id)
		}
	}
	t.flowSeq = t.flowSeq[:0]
}

// ClearAll сбрасывает все наблюдения (смена сети/поколения, Stop).
func (t *Tracker) ClearAll() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.states = make(map[Key]*keyState)
	t.flows = make(map[uint64]*flowEntry)
	t.flowSeq = nil
	t.overflow = 0
}
