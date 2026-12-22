package quality

import (
	"math"
	"sort"
	"sync"
	"time"
)

// State — состояние качества пары ключ/направление (план §6).
type State int

const (
	StateIdle State = iota
	StateWarming
	StateHealthy
	StateSuspect
	StateDegraded
	StateRecovering
	StateInsufficientData
)

func (s State) String() string {
	switch s {
	case StateIdle:
		return "idle"
	case StateWarming:
		return "warming"
	case StateHealthy:
		return "healthy"
	case StateSuspect:
		return "suspect"
	case StateDegraded:
		return "degraded"
	case StateRecovering:
		return "recovering"
	case StateInsufficientData:
		return "insufficient_data"
	default:
		return "idle"
	}
}

// EventKind — вид перехода классификатора.
type EventKind string

const (
	KindSuspect          EventKind = "suspect"
	KindDegraded         EventKind = "degraded"
	KindRecovered        EventKind = "recovered"
	KindInsufficientData EventKind = "insufficient_data"
)

// SpeedReductionReason — нейтральная формулировка проблемы («снижение
// скорости»); классификатор не утверждает причину вмешательства.
const SpeedReductionReason = "снижение скорости"

// Evidence — числовые доказательства перехода.
type Evidence struct {
	WindowGoodput   float64 // устойчивая скорость окна, байт/с
	Baseline        float64 // база (медиана) либо минимальный уровень класса, байт/с
	Drop            float64 // относительное падение 0..1
	SlowWindows     int     // длина серии медленных окон
	DemandConfirmed bool
	WindowStart     time.Time
	WindowBytes     int64
	SlowDuration    time.Duration // длительность текущей серии медленных окон
	SlowVolume      int64         // объём текущей серии, байт
	FailureVolume   int64         // объём до подтверждения деградации
	FailureDuration time.Duration // длительность до подтверждения деградации
}

// Event — переход состояния классификатора.
type Event struct {
	Key        Key
	Time       time.Time
	Kind       EventKind
	Reason     string
	Confidence float64
	Direction  Direction
	State      State
	Evidence   Evidence
}

// ClassifierConfig — параметры классификатора. Нулевые поля заменяются
// значениями DefaultClassifierConfig в NewClassifier.
type ClassifierConfig struct {
	DropThreshold        float64                  // порог падения относительно базы (0.80)
	Window               time.Duration            // окно классификации (5 с; сетка трекера 5 с)
	ConsecutiveWindows   int                      // последовательных медленных окон до degraded (3)
	BaselineWindow       time.Duration            // окно истории для базы (5 мин)
	MinBaselineWindows   int                      // минимум пригодных окон для медианы (6)
	ColdStartMinGoodput  map[TrafficClass]float64 // переопределение ClassMinGoodput
	Hold                 time.Duration            // удержание degraded до восстановления (120 с)
	RecoveryGap          time.Duration            // минимальный разнос здоровых наблюдений (10 с)
	RecoveryObservations int                      // независимых здоровых наблюдений для recovered (2)
	NodeSlowTargets      int                      // независимых медленных целей на узле (3)
	NodeWindow           time.Duration            // окно локализации (60 с)
	MaxSwitches          int                      // неаварийных переключений назначения за окно (2)
	SwitchWindow         time.Duration            // окно лимита переключений (10 мин)
	MinSwitchInterval    time.Duration            // минимальный разнос неаварийных переключений (0 — без ограничения)
	MaxNodeRotations     int                      // ротаций узла за окно (2)
	NodeRotationWindow   time.Duration            // окно лимита ротации узла (30 мин)
}

// DefaultClassifierConfig возвращает значения плана §6.
func DefaultClassifierConfig() ClassifierConfig {
	return ClassifierConfig{
		DropThreshold:        0.80,
		Window:               5 * time.Second,
		ConsecutiveWindows:   3,
		BaselineWindow:       5 * time.Minute,
		MinBaselineWindows:   6,
		Hold:                 120 * time.Second,
		RecoveryGap:          10 * time.Second,
		RecoveryObservations: 2,
		NodeSlowTargets:      3,
		NodeWindow:           60 * time.Second,
		MaxSwitches:          2,
		SwitchWindow:         10 * time.Minute,
		MinSwitchInterval:    0, // обратная совместимость: без cooldown между переключениями
		MaxNodeRotations:     2,
		NodeRotationWindow:   30 * time.Minute,
	}
}

// StarterClassifierConfig — стартовые настройки стенда §4 «низкая скорость
// при хорошем ping»: окна 5 с, три плохих окна подряд при подтверждённом
// спросе, минимум 30 с между неаварийными переключениями, три хороших окна
// для восстановления (разнос 5 с — соседние окна). Остальные пороги — из
// DefaultClassifierConfig; это параметры испытания, а не универсальные
// пороги для любого трафика.
func StarterClassifierConfig() ClassifierConfig {
	c := DefaultClassifierConfig()
	c.MinSwitchInterval = 30 * time.Second
	c.RecoveryGap = 5 * time.Second
	c.RecoveryObservations = 3
	return c
}

func (c ClassifierConfig) withDefaults() ClassifierConfig {
	d := DefaultClassifierConfig()
	if c.DropThreshold <= 0 || c.DropThreshold >= 1 {
		c.DropThreshold = d.DropThreshold
	}
	if c.Window <= 0 {
		c.Window = d.Window
	}
	if c.ConsecutiveWindows <= 0 {
		c.ConsecutiveWindows = d.ConsecutiveWindows
	}
	if c.BaselineWindow <= 0 {
		c.BaselineWindow = d.BaselineWindow
	}
	if c.MinBaselineWindows <= 0 {
		c.MinBaselineWindows = d.MinBaselineWindows
	}
	if c.Hold <= 0 {
		c.Hold = d.Hold
	}
	if c.RecoveryGap <= 0 {
		c.RecoveryGap = d.RecoveryGap
	}
	if c.RecoveryObservations <= 0 {
		c.RecoveryObservations = d.RecoveryObservations
	}
	if c.NodeSlowTargets <= 0 {
		c.NodeSlowTargets = d.NodeSlowTargets
	}
	if c.NodeWindow <= 0 {
		c.NodeWindow = d.NodeWindow
	}
	if c.MaxSwitches <= 0 {
		c.MaxSwitches = d.MaxSwitches
	}
	if c.SwitchWindow <= 0 {
		c.SwitchWindow = d.SwitchWindow
	}
	if c.MaxNodeRotations <= 0 {
		c.MaxNodeRotations = d.MaxNodeRotations
	}
	if c.NodeRotationWindow <= 0 {
		c.NodeRotationWindow = d.NodeRotationWindow
	}
	return c
}

// classKey — классификация ведётся отдельно для каждого направления.
type classKey struct {
	key Key
	dir Direction
}

// trackState — состояние классификации ключа/направления.
//
// Допущения:
//   - база — медиана устойчивых скоростей пригодных 5-секундных окон
//     (полное покрытие, подтверждённый спрос все 5 с) за 5 минут, не ниже
//     минимального уровня класса; на подозрении база замораживается;
//   - деградация подтверждается тремя последовательными неперекрывающимися
//     медленными окнами при подтверждённом спросе; пустое окно без спроса,
//     неполное окно или окно без спроса рвут серию;
//   - без истории (холодный старт) медленное окно сравнивается с
//     минимальным уровнем класса (ClassMinGoodput / конфиг);
//   - degraded удерживается Hold (120 с), затем восстановление после
//     RecoveryObservations (2) здоровых окон с подтверждённым спросом,
//     начатых не ближе RecoveryGap (10 с) друг от друга;
//   - для непрозрачного TLS без подтверждённого спроса допускается только
//     suspect, не degraded.
type trackState struct {
	started   bool
	state     State
	class     TrafficClass
	opaqueTLS bool

	lastUnit   int64
	lastActive time.Time
	lastSlow   time.Time

	streak     int
	slowSince  time.Time
	failVolume int64
	failDur    time.Duration

	baseline      float64
	baselineReady bool
	frozen        float64
	frozenValid   bool

	degradedAt   time.Time
	holdUntil    time.Time
	firstHealthy time.Time
	recoveryObs  int
}

// Classifier — машина состояний деградации по ключам и направлениям.
// Потокобезопасен. Потребляет из Tracker только длины/времена/признаки спроса.
type Classifier struct {
	mu      sync.Mutex
	tr      *Tracker
	cfg     ClassifierConfig
	classes map[Key]TrafficClass
	opaque  map[Key]bool
	states  map[classKey]*trackState
}

// NewClassifier создаёт классификатор поверх трекера.
func NewClassifier(tr *Tracker, cfg ClassifierConfig) *Classifier {
	return &Classifier{
		tr:      tr,
		cfg:     cfg.withDefaults(),
		classes: make(map[Key]TrafficClass),
		opaque:  make(map[Key]bool),
		states:  make(map[classKey]*trackState),
	}
}

// ClearStates сбрасывает состояния классификатора и привязки классов
// (смена сети §5): прежние окна и гистерезис не переносятся на новую сеть.
// Трекер очищается отдельно (Tracker.ClearAll).
func (c *Classifier) ClearStates() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.classes = make(map[Key]TrafficClass)
	c.opaque = make(map[Key]bool)
	c.states = make(map[classKey]*trackState)
}

// SetClass задаёт класс трафика ключа (по умолчанию general).
func (c *Classifier) SetClass(key Key, class TrafficClass) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok := penaltyTable[class]; !ok {
		class = ClassGeneral
	}
	c.classes[key] = class
}

// SetOpaqueTLS помечает ключ как непрозрачный TLS: без подтверждённого
// спроса для него допускается только подозрение (suspect), не degraded.
func (c *Classifier) SetOpaqueTLS(key Key, opaque bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if opaque {
		c.opaque[key] = true
	} else {
		delete(c.opaque, key)
	}
}

func (c *Classifier) minGoodput(class TrafficClass) float64 {
	if v, ok := c.cfg.ColdStartMinGoodput[class]; ok {
		return v
	}
	return MinProfileGoodput(class)
}

// Evaluate продвигает все ключи на момент now, обрабатывает новые
// пятисекундные окна и возвращает события переходов, случившихся при этом
// вызове. Повторный вызов без новых окон событий не порождает.
func (c *Classifier) Evaluate(now time.Time) []Event {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.tr.Tick(now)
	keys := c.tr.Keys()
	nowUnit := now.Unix() / 5
	var events []Event
	for _, key := range keys {
		wins := c.tr.Windows(key, now)
		class := c.classes[key]
		if class == "" {
			class = ClassGeneral
		}
		for d := 0; d < 2; d++ {
			dir := Direction(d)
			ck := classKey{key: key, dir: dir}
			ts := c.states[ck]
			if ts == nil {
				ts = &trackState{lastUnit: -1}
				c.states[ck] = ts
			}
			ts.class = class
			ts.opaqueTLS = c.opaque[key]
			events = append(events, c.evalDirection(key, dir, ts, wins, now, nowUnit)...)
		}
	}
	return events
}

func (c *Classifier) evalDirection(key Key, dir Direction, ts *trackState, wins []Window, now time.Time, nowUnit int64) []Event {
	span := int64(c.cfg.BaselineWindow / (WindowSeconds * time.Second))
	if span <= 0 {
		span = 60
	}
	start := nowUnit - span
	if ts.lastUnit >= 0 {
		start = ts.lastUnit + 1
		if start < nowUnit-span {
			start = nowUnit - span
		}
	}
	var events []Event
	for u := start; u < nowUnit; u++ {
		win := windowAt(wins, u)
		events = append(events, c.processWindow(key, dir, ts, wins, u, win, now)...)
	}
	if nowUnit-1 > ts.lastUnit {
		ts.lastUnit = nowUnit - 1
	}
	if ts.started {
		cov, ok := c.tr.Coverage(key, now)
		if (!ok || cov == 0) && ts.state != StateDegraded && ts.state != StateRecovering {
			ts.state = StateIdle
		}
	}
	return events
}

func windowAt(wins []Window, unit int64) *Window {
	i := sort.Search(len(wins), func(i int) bool { return wins[i].Unit >= unit })
	if i < len(wins) && wins[i].Unit == unit {
		return &wins[i]
	}
	return nil
}

func (c *Classifier) processWindow(key Key, dir Direction, ts *trackState, wins []Window, unit int64, win *Window, now time.Time) []Event {
	// Окна нет, оно неполное или спрос не подтверждён — серия рвётся.
	if win == nil || !win.Valid || !win.DemandConfirmed[dir] {
		ts.streak = 0
		// Направление вообще не наблюдалось в этом окне (например, upload
		// при чистом download): это не измерение этого направления.
		if win == nil || !win.Valid || (win.Bytes[dir] == 0 && win.DemandSeconds[dir] == 0) {
			if ts.state == StateSuspect {
				ts.clearFrozen()
				if ts.baselineReady {
					ts.state = StateHealthy
				} else {
					ts.state = StateWarming
				}
			}
			return nil
		}
		// Окно с данными, но без подтверждённого спроса: медленный получатель,
		// backpressure, пауза плеера, маленькая телеметрия или односторонний
		// UDP не подтверждают ограничение.
		ts.lastActive = win.End
		s := win.Sustained[dir]
		if ts.baselineReady && ts.opaqueTLS && ts.baseline > 0 && s <= (1-c.cfg.DropThreshold)*ts.baseline {
			// Непрозрачный TLS без достоверного спроса — только подозрение.
			ts.lastSlow = win.End
			if ts.state == StateHealthy || ts.state == StateWarming || ts.state == StateInsufficientData {
				ts.started = true
				ts.state = StateSuspect
				return []Event{c.event(key, dir, now, KindSuspect, "no_confirmed_demand", 0.3, ts, win, ts.baseline)}
			}
			return nil
		}
		if ts.state == StateSuspect {
			ts.clearFrozen()
			ts.state = StateHealthy
		}
		if !ts.started || (ts.state != StateHealthy && ts.state != StateDegraded && ts.state != StateRecovering) {
			if ts.state != StateInsufficientData {
				ts.started = true
				ts.state = StateInsufficientData
				return []Event{c.event(key, dir, now, KindInsufficientData, "no_confirmed_demand", 0, ts, win, ts.baseline)}
			}
		}
		return nil
	}

	// Спрос подтверждён все 5 секунд окна.
	ts.lastActive = win.End
	sustained := win.Sustained[dir]
	minLevel := c.minGoodput(ts.class)

	if !ts.baselineReady {
		base, _, ready := c.computeBaseline(wins, dir, unit, 0, false, minLevel)
		if ready {
			ts.baseline = base
			ts.baselineReady = true
		} else {
			// Холодный старт: истории нет, проверяем по согласованному
			// минимальному уровню класса.
			if minLevel > 0 && sustained < minLevel {
				return c.handleLow(key, dir, ts, unit, win, now, 0, "below_class_minimum", 0.75)
			}
			ts.streak = 0
			if ts.state == StateDegraded || ts.state == StateRecovering {
				return c.tryRecover(key, dir, ts, win, now, 0)
			}
			ts.started = true
			ts.state = StateWarming
			return nil
		}
	}

	if !ts.frozenValid {
		if b, _, ok := c.computeBaseline(wins, dir, unit, ts.baseline, true, minLevel); ok && b > 0 {
			ts.baseline = b
		}
	}
	base := ts.baseline
	if ts.frozenValid {
		base = ts.frozen
	}
	if base > 0 && sustained <= (1-c.cfg.DropThreshold)*base {
		return c.handleLow(key, dir, ts, unit, win, now, base, "speed_drop", 0.9)
	}

	// Здоровое окно с подтверждённым спросом.
	ts.streak = 0
	if ts.state == StateSuspect {
		ts.clearFrozen()
		ts.state = StateHealthy
		return nil
	}
	if ts.state == StateDegraded || ts.state == StateRecovering {
		return c.tryRecover(key, dir, ts, win, now, base)
	}
	ts.started = true
	ts.state = StateHealthy
	return nil
}

// computeBaseline — медиана устойчивых скоростей пригодных окон за последние
// BaselineWindow, строго до текущего окна. Окна без подтверждённого спроса,
// неполные, ниже минимального уровня класса и (при наличии базы) уже
// попавшие под порог падения не обучают норму.
func (c *Classifier) computeBaseline(wins []Window, dir Direction, curUnit int64, prev float64, prevReady bool, minLevel float64) (float64, int, bool) {
	span := int64(c.cfg.BaselineWindow / (WindowSeconds * time.Second))
	if span <= 0 {
		span = 60
	}
	lo := curUnit - span
	vals := make([]float64, 0, c.cfg.MinBaselineWindows+4)
	for i := range wins {
		w := &wins[i]
		if w.Unit >= curUnit || w.Unit < lo {
			continue
		}
		if !w.Valid || !w.DemandConfirmed[dir] {
			continue
		}
		s := w.Sustained[dir]
		if s <= 0 {
			continue
		}
		if minLevel > 0 && s < minLevel {
			continue
		}
		if prevReady && prev > 0 && s <= (1-c.cfg.DropThreshold)*prev {
			continue
		}
		vals = append(vals, s)
	}
	if len(vals) < c.cfg.MinBaselineWindows {
		if prevReady && prev > 0 {
			return prev, len(vals), true
		}
		return 0, len(vals), false
	}
	sort.Float64s(vals)
	n := len(vals)
	if n%2 == 1 {
		return vals[n/2], n, true
	}
	return (vals[n/2-1] + vals[n/2]) / 2, n, true
}

func (c *Classifier) handleLow(key Key, dir Direction, ts *trackState, unit int64, win *Window, now time.Time, base float64, reason string, conf float64) []Event {
	ts.streak++
	ts.lastSlow = win.End
	if ts.slowSince.IsZero() {
		ts.slowSince = win.Start
	}
	if v, ok := addSat(ts.failVolume, win.Bytes[dir]); ok {
		ts.failVolume = v
	} else {
		ts.failVolume = math.MaxInt64
	}
	ts.failDur += c.cfg.Window
	if ts.baselineReady && !ts.frozenValid {
		// Норма замораживается при подозрении.
		ts.frozen = ts.baseline
		ts.frozenValid = true
	}
	if ts.state == StateRecovering && ts.streak < c.cfg.ConsecutiveWindows {
		// Срыв восстановления возвращает удержание.
		ts.state = StateDegraded
		ts.degradedAt = now
		ts.holdUntil = now.Add(c.cfg.Hold)
		ts.firstHealthy = time.Time{}
		ts.recoveryObs = 0
		return []Event{c.event(key, dir, now, KindDegraded, "recovery_failed", conf, ts, win, base)}
	}
	if ts.streak >= c.cfg.ConsecutiveWindows {
		if ts.state != StateDegraded {
			ts.started = true
			ts.state = StateDegraded
			ts.degradedAt = now
			ts.holdUntil = now.Add(c.cfg.Hold)
			ts.firstHealthy = time.Time{}
			ts.recoveryObs = 0
			return []Event{c.event(key, dir, now, KindDegraded, reason, conf, ts, win, base)}
		}
		return nil
	}
	if ts.state != StateSuspect && ts.state != StateDegraded {
		ts.started = true
		ts.state = StateSuspect
		ts.firstHealthy = time.Time{}
		ts.recoveryObs = 0
		return []Event{c.event(key, dir, now, KindSuspect, reason, 0.5, ts, win, base)}
	}
	return nil
}

// tryRecover: degraded удерживается Hold; затем нужны RecoveryObservations
// независимых здоровых окон с подтверждённым спросом, начатых не ближе
// RecoveryGap друг от друга. Первое наблюдение переводит в recovering.
func (c *Classifier) tryRecover(key Key, dir Direction, ts *trackState, win *Window, now time.Time, base float64) []Event {
	if now.Before(ts.holdUntil) {
		return nil
	}
	if ts.firstHealthy.IsZero() {
		ts.firstHealthy = win.Start
		ts.recoveryObs = 1
		ts.state = StateRecovering
		if c.cfg.RecoveryObservations <= 1 {
			return c.finishRecovery(key, dir, ts, win, now, base)
		}
		return nil
	}
	if win.Start.Sub(ts.firstHealthy) < c.cfg.RecoveryGap {
		return nil // слишком близко — наблюдение не независимо
	}
	ts.recoveryObs++
	if ts.recoveryObs < c.cfg.RecoveryObservations {
		return nil
	}
	return c.finishRecovery(key, dir, ts, win, now, base)
}

func (c *Classifier) finishRecovery(key Key, dir Direction, ts *trackState, win *Window, now time.Time, base float64) []Event {
	ts.state = StateHealthy
	ts.streak = 0
	ev := c.event(key, dir, now, KindRecovered, "recovered", 0.8, ts, win, base)
	ev.Evidence.FailureVolume = ts.failVolume
	ev.Evidence.FailureDuration = ts.failDur
	ev.Evidence.SlowVolume = ts.failVolume
	ev.Evidence.SlowDuration = ts.failDur
	ts.clearFrozen()
	ts.slowSince = time.Time{}
	ts.lastSlow = time.Time{}
	ts.failVolume = 0
	ts.failDur = 0
	ts.degradedAt = time.Time{}
	ts.holdUntil = time.Time{}
	ts.firstHealthy = time.Time{}
	ts.recoveryObs = 0
	return []Event{ev}
}

func (ts *trackState) clearFrozen() {
	ts.frozenValid = false
	ts.frozen = 0
}

func (c *Classifier) event(key Key, dir Direction, now time.Time, kind EventKind, reason string, conf float64, ts *trackState, win *Window, base float64) Event {
	var ev Evidence
	if win != nil {
		ev.WindowGoodput = win.Sustained[dir]
		ev.WindowStart = win.Start
		ev.WindowBytes = win.Bytes[dir]
		ev.DemandConfirmed = win.DemandConfirmed[dir]
	}
	ev.Baseline = base
	if base > 0 && ev.WindowGoodput < base {
		ev.Drop = 1 - ev.WindowGoodput/base
	}
	ev.SlowWindows = ts.streak
	ev.SlowDuration = ts.failDur
	ev.SlowVolume = ts.failVolume
	ev.FailureVolume = ts.failVolume
	ev.FailureDuration = ts.failDur
	return Event{
		Key: key, Time: now, Kind: kind, Reason: reason, Confidence: conf,
		Direction: dir, State: ts.state, Evidence: ev,
	}
}

// StateSnapshot — снимок классификатора для explain/тестов.
type StateSnapshot struct {
	State                State
	Direction            Direction
	Class                TrafficClass
	Baseline             float64
	BaselineReady        bool
	Frozen               bool
	Streak               int
	HoldUntil            time.Time
	SlowSince            time.Time
	FailureVolume        int64
	FailureDuration      time.Duration
	RecoveryObservations int
}

// Snapshot возвращает состояние классификатора по ключу и направлению.
func (c *Classifier) Snapshot(key Key, dir Direction) StateSnapshot {
	c.mu.Lock()
	defer c.mu.Unlock()
	ts := c.states[classKey{key: key, dir: dir}]
	if ts == nil {
		return StateSnapshot{Direction: dir}
	}
	return StateSnapshot{
		State: ts.state, Direction: dir, Class: ts.class,
		Baseline: ts.baseline, BaselineReady: ts.baselineReady,
		Frozen: ts.frozenValid, Streak: ts.streak,
		HoldUntil: ts.holdUntil, SlowSince: ts.slowSince,
		FailureVolume: ts.failVolume, FailureDuration: ts.failDur,
		RecoveryObservations: ts.recoveryObs,
	}
}

// LocalResult — результат локализации проблемы.
type LocalResult string

const (
	LocalHealthy       LocalResult = "healthy"
	LocalSingleTarget  LocalResult = "single_target"
	LocalNodeProblem   LocalResult = "node_problem"
	LocalSharedNetwork LocalResult = "shared_network_problem"
)

// Localization — результат локализации (§6 п.4).
type Localization struct {
	Result          LocalResult
	NodeID          NodeID
	Path            string
	Reason          string
	Confidence      float64
	RotationAllowed bool // false для shared_network_problem: ротация бессмысленна
}

// Localize определяет масштаб проблемы по последним результатам Evaluate:
//
//	все доступные пути медленные и среди них direct → shared_network_problem,
//	  ротация узлов запрещена (бессмысленна), формулировка нейтральная;
//	≥3 независимые медленные цели (разные Host) на одном узле за 60 с при
//	  здоровой альтернативе → node_problem;
//	одна медленная цель при здоровом остальном трафике → single_target;
//	иначе healthy.
func (c *Classifier) Localize(now time.Time) Localization {
	c.mu.Lock()
	defer c.mu.Unlock()
	slowByNode := make(map[NodeID]map[string]bool)
	slowPaths := make(map[string]bool)
	slowTargets := make(map[string]bool)
	activePaths := make(map[string]bool)
	healthyPaths := make(map[string]bool)
	healthyNodes := make(map[NodeID]bool)
	var singleNode NodeID
	var singlePath string

	for ck, ts := range c.states {
		recent := !ts.lastActive.IsZero() && now.Sub(ts.lastActive) <= c.cfg.NodeWindow
		if recent {
			activePaths[ck.key.Path] = true
			if ts.state == StateHealthy {
				healthyPaths[ck.key.Path] = true
				healthyNodes[ck.key.NodeID] = true
			}
		}
		if ts.state == StateSuspect || ts.state == StateDegraded || ts.state == StateRecovering {
			if !ts.lastSlow.IsZero() && now.Sub(ts.lastSlow) <= c.cfg.NodeWindow {
				hosts := slowByNode[ck.key.NodeID]
				if hosts == nil {
					hosts = make(map[string]bool)
					slowByNode[ck.key.NodeID] = hosts
				}
				hosts[ck.key.Host] = true
				slowPaths[ck.key.Path] = true
				target := ck.key.Path + "\x00" + ck.key.Host
				slowTargets[target] = true
				if singleNode == "" {
					singleNode = ck.key.NodeID
					singlePath = ck.key.Path
				}
			}
		}
	}

	// Все доступные пути медленные, включая direct.
	if activePaths["direct"] && slowPaths["direct"] {
		all := true
		for p := range activePaths {
			if !slowPaths[p] {
				all = false
				break
			}
		}
		if all {
			return Localization{
				Result: LocalSharedNetwork, Path: "direct",
				Reason:     SpeedReductionReason + ": медленные все доступные пути, включая direct",
				Confidence: 0.9, RotationAllowed: false,
			}
		}
	}

	// Проблема узла: ≥3 независимые медленные цели на одном узле при
	// здоровой альтернативе на другом пути/узле.
	for node, hosts := range slowByNode {
		if len(hosts) < c.cfg.NodeSlowTargets {
			continue
		}
		alt := false
		for hp := range healthyPaths {
			if !slowPaths[hp] {
				alt = true
				break
			}
		}
		if !alt {
			for hn := range healthyNodes {
				if hn != node {
					alt = true
					break
				}
			}
		}
		if alt {
			return Localization{
				Result: LocalNodeProblem, NodeID: node,
				Reason:     SpeedReductionReason + ": несколько независимых целей на одном узле",
				Confidence: 0.85, RotationAllowed: true,
			}
		}
	}

	// Одна медленная цель при здоровой альтернативе.
	if len(slowTargets) == 1 && len(healthyPaths) > 0 {
		alt := false
		for hp := range healthyPaths {
			if !slowPaths[hp] {
				alt = true
				break
			}
		}
		if alt {
			return Localization{
				Result: LocalSingleTarget, NodeID: singleNode, Path: singlePath,
				Reason:     SpeedReductionReason + ": одна цель, остальной трафик в норме",
				Confidence: 0.6, RotationAllowed: false,
			}
		}
	}
	return Localization{Result: LocalHealthy, Reason: "ok", RotationAllowed: true}
}

// RotationAllowed — разрешена ли ротация узла по текущей локализации.
func (c *Classifier) RotationAllowed(now time.Time) bool {
	return c.Localize(now).RotationAllowed
}

// AlternativeSufficient — достаточна ли альтернатива для объёмного трафика:
// выигрыш не меньше 25% (AlternateMinGain) и скорость не ниже минимального
// уровня профиля класса. Переход с 1024 на 1300 байт/с недостаточен: выигрыш
// есть, но минимальный уровень профиля не достигнут.
func AlternativeSufficient(currentGoodput, alternativeGoodput float64, class TrafficClass) bool {
	if currentGoodput <= 0 || alternativeGoodput <= 0 ||
		math.IsNaN(currentGoodput) || math.IsNaN(alternativeGoodput) ||
		math.IsInf(currentGoodput, 0) || math.IsInf(alternativeGoodput, 0) {
		return false
	}
	if min := MinProfileGoodput(class); min > 0 && alternativeGoodput < min {
		return false
	}
	return alternativeGoodput+1e-9 >= currentGoodput*(1+AlternateMinGain)
}

// AlternateMinGain — минимальный выигрыш альтернативы для объёмного трафика.
const AlternateMinGain = 0.25

// SwitchBudget — лимиты переключений: не более двух неаварийных переключений
// назначения за 10 минут и отдельный лимит ротации узла. Аварийная замена
// (подтверждённый обрыв, urgent=true) лимитом не ограничивается.
type SwitchBudget struct {
	mu           sync.Mutex
	maxSwitches  int
	switchWindow time.Duration
	minInterval  time.Duration
	maxRotations int
	rotWindow    time.Duration
	switches     []time.Time
	rotations    []time.Time
	lastSwitch   time.Time
	lastRotation time.Time
}

// NewSwitchBudget создаёт бюджет по параметрам классификатора.
func NewSwitchBudget(cfg ClassifierConfig) *SwitchBudget {
	cfg = cfg.withDefaults()
	return &SwitchBudget{
		maxSwitches: cfg.MaxSwitches, switchWindow: cfg.SwitchWindow,
		minInterval:  cfg.MinSwitchInterval,
		maxRotations: cfg.MaxNodeRotations, rotWindow: cfg.NodeRotationWindow,
	}
}

// MinInterval возвращает настроенный минимальный разнос переключений.
func (b *SwitchBudget) MinInterval() time.Duration {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.minInterval
}

func pruneTimes(times []time.Time, now time.Time, window time.Duration) []time.Time {
	out := times[:0]
	for _, t := range times {
		if now.Sub(t) < window {
			out = append(out, t)
		}
	}
	return out
}

// AllowSwitch — можно ли переключить назначение (urgent — подтверждённый обрыв).
func (b *SwitchBudget) AllowSwitch(now time.Time, urgent bool) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if urgent {
		return true
	}
	return b.allowSwitchLocked(now)
}

func (b *SwitchBudget) allowSwitchLocked(now time.Time) bool {
	if !b.lastSwitch.IsZero() && b.minInterval > 0 && now.Sub(b.lastSwitch) < b.minInterval {
		return false
	}
	b.switches = pruneTimes(b.switches, now, b.switchWindow)
	return len(b.switches) < b.maxSwitches
}

// BlockReason — причина запрета неаварийного переключения назначения:
// "switch_cooldown" (не прошёл MinSwitchInterval), "switch_budget_exhausted"
// (исчерпан лимит за окно) или "" (можно). urgent лимитами не ограничен.
func (b *SwitchBudget) BlockReason(now time.Time, urgent bool) string {
	if urgent {
		return ""
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.lastSwitch.IsZero() && b.minInterval > 0 && now.Sub(b.lastSwitch) < b.minInterval {
		return "switch_cooldown"
	}
	b.switches = pruneTimes(b.switches, now, b.switchWindow)
	if len(b.switches) >= b.maxSwitches {
		return "switch_budget_exhausted"
	}
	return ""
}

// RecordSwitch фиксирует неаварийное переключение назначения.
func (b *SwitchBudget) RecordSwitch(now time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.switches = append(pruneTimes(b.switches, now, b.switchWindow), now)
	if b.lastSwitch.IsZero() || now.After(b.lastSwitch) {
		b.lastSwitch = now
	}
}

// SwitchCount — число переключений назначения за окно.
func (b *SwitchBudget) SwitchCount(now time.Time) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.switches = pruneTimes(b.switches, now, b.switchWindow)
	return len(b.switches)
}

// AllowNodeRotation — можно ли ротировать весь узел (отдельный лимит).
func (b *SwitchBudget) AllowNodeRotation(now time.Time, urgent bool) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if urgent {
		return true
	}
	return b.allowRotationLocked(now)
}

func (b *SwitchBudget) allowRotationLocked(now time.Time) bool {
	if !b.lastRotation.IsZero() && b.minInterval > 0 && now.Sub(b.lastRotation) < b.minInterval {
		return false
	}
	b.rotations = pruneTimes(b.rotations, now, b.rotWindow)
	return len(b.rotations) < b.maxRotations
}

// NodeRotationBlockReason — причина запрета неаварийной ротации узла:
// "switch_cooldown", "switch_budget_exhausted" или "".
func (b *SwitchBudget) NodeRotationBlockReason(now time.Time, urgent bool) string {
	if urgent {
		return ""
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.lastRotation.IsZero() && b.minInterval > 0 && now.Sub(b.lastRotation) < b.minInterval {
		return "switch_cooldown"
	}
	b.rotations = pruneTimes(b.rotations, now, b.rotWindow)
	if len(b.rotations) >= b.maxRotations {
		return "switch_budget_exhausted"
	}
	return ""
}

// RecordNodeRotation фиксирует неаварийную ротацию узла.
func (b *SwitchBudget) RecordNodeRotation(now time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.rotations = append(pruneTimes(b.rotations, now, b.rotWindow), now)
	if b.lastRotation.IsZero() || now.After(b.lastRotation) {
		b.lastRotation = now
	}
}

// NodeRotationCount — число ротаций узла за окно.
func (b *SwitchBudget) NodeRotationCount(now time.Time) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.rotations = pruneTimes(b.rotations, now, b.rotWindow)
	return len(b.rotations)
}
