// Package failover — политика активного восстановления после деградации
// соединения (M13): состояния наблюдения, подтверждения деградации,
// ожидания, повторного соединения, выбора альтернативы, проверки
// готовности и исчерпания бюджета. Чистая модель: время передаётся явно,
// I/O и системных часов нет. Разрешение показывать совет (пассивные
// рекомендации) отделено от разрешения действовать (активное восстановление,
// по умолчанию выключено).
package failover

// Состояния политики восстановления.
type State int

const (
	StateIdle         State = iota // наблюдение: деградация не подтверждена
	StateConfirming                // накопление подтверждённых отказов
	StateWaiting                   // пауза между действиями
	StateReconnecting              // повторное соединение текущим узлом
	StateSelecting                 // выбор альтернативы
	StateChecking                  // проверка готовности альтернативы
	StateExhausted                 // исчерпание бюджета: попытки прекращены
)

// Консервативные пороги тестового режима (M13 §3): три последовательных
// подтверждённых отказа, одна попытка текущего узла, до двух альтернатив
// суммарно за десять минут, пауза минимум тридцать секунд между действиями.
type Policy struct {
	ConfirmFailures int   // последовательных подтверждённых отказов до действия
	CurrentAttempts int   // попыток повторного соединения текущим узлом
	MaxAlternatives int   // альтернатив суммарно за окно
	WindowMS        int64 // окно бюджета (мс)
	PauseMS         int64 // пауза между действиями (мс)
	CooldownMS      int64 // кулдаун автосмены после последней автосмены (мс)
}

// DefaultPolicy — консервативные пороги по умолчанию.
func DefaultPolicy() Policy {
	return Policy{
		ConfirmFailures: 3,
		CurrentAttempts: 1,
		MaxAlternatives: 2,
		WindowMS:        10 * 60 * 1000,
		PauseMS:         30 * 1000,
		CooldownMS:      10 * 60 * 1000,
	}
}

// Budget — состояние бюджета восстановления (не обнуляется простым
// рестартом: сохраняется вызывающей стороной между циклами).
type Budget struct {
	WindowStartMS int64 // начало окна бюджета
	Alternatives  int   // использованные альтернативы в окне
	CurrentTried  int   // попытки текущего узла в окне
	LastActionMS  int64 // время последнего действия (пауза)
	LastSwitchMS  int64 // время последней автосмены на альтернативу (кулдаун)
	Failures      int   // последовательные подтверждённые отказы
	Exhausted     bool  // бюджет исчерпан (явная остановка)
}

// Observation — вход решения: свежесть данных, состояние сети, профиль,
// поколение, ручное закрепление узла, разрешения и состояние защиты.
type Observation struct {
	NowMS     int64           // системное время (передаётся явно)
	Fresh     bool            // данные свежи (устаревшие — не отказ)
	NetworkOK bool            // состояние сети
	Degraded  bool            // деградация подтверждена наблюдением
	Pinned    string          // ручное закрепление узла (приоритет)
	Allowed   []string        // разрешённые профилем узлы
	GuardOK   bool            // состояние защиты (щит не блокирует переключение)
	EngineOK  map[string]bool // совместимость узла с установленным движком
	Current   string          // текущий узел
}

// Decision — решение политики: состояние, действие, узел, причина и время
// следующего разрешённого действия.
type Decision struct {
	State         State
	Action        string // "" | reconnect_current | select_alternative | check_ready | stop
	Node          string
	Reason        string
	NextAllowedMS int64
}

// Decide — чистое решение политики восстановления. Неизвестное измерение
// (Fresh=false) не принимается за отказ; единичный всплеск задержки не
// переключает (нужно ConfirmFailures последовательных подтверждённых отказов).
// Ручное закрепление (Pinned) и отсутствие разрешения (GuardOK/Allowed)
// останавливают автоматику. Бюджет защищён от обнуления: исчерпание —
// явная остановка (StateExhausted), а не тихий сброс.
func Decide(policy Policy, obs Observation, budget Budget) Decision {
	next := budget.LastActionMS + policy.PauseMS
	// Ручное закрепление: автоматика отключена (пользователь выбрал узел).
	if obs.Pinned != "" {
		return Decision{State: StateIdle, Action: "stop", Node: obs.Pinned,
			Reason: "manual_pin", NextAllowedMS: next}
	}
	// Устаревшие данные — не отказ: ждём свежих измерений.
	if !obs.Fresh {
		return Decision{State: StateWaiting, Action: "", Reason: "stale_data", NextAllowedMS: next}
	}
	// Бюджет исчерпан — явная остановка с объяснимой причиной.
	if budget.Exhausted {
		return Decision{State: StateExhausted, Action: "stop", Reason: "budget_exhausted", NextAllowedMS: next}
	}
	// Защита недоступна или сеть отсутствует — переключение небезопасно.
	if !obs.NetworkOK {
		return Decision{State: StateWaiting, Reason: "network_unavailable", NextAllowedMS: next}
	}
	if !obs.GuardOK {
		return Decision{State: StateWaiting, Action: "", Reason: "guard_unavailable", NextAllowedMS: next}
	}
	// Деградация не подтверждена — наблюдение.
	if !obs.Degraded {
		return Decision{State: StateIdle, Action: "", Reason: "not_degraded", NextAllowedMS: next}
	}
	// Пауза между действиями не выдержана — ожидание.
	if obs.NowMS < next && budget.LastActionMS != 0 {
		return Decision{State: StateWaiting, Action: "", Reason: "pause", NextAllowedMS: next}
	}
	// Накопление подтверждённых отказов.
	if budget.Failures < policy.ConfirmFailures {
		return Decision{State: StateConfirming, Action: "", Reason: "confirming", NextAllowedMS: next}
	}
	// Попытка текущего узла (одна).
	if budget.CurrentTried < policy.CurrentAttempts && obs.Current != "" && obs.EngineOK[obs.Current] {
		return Decision{State: StateReconnecting, Action: "reconnect_current", Node: obs.Current,
			Reason: "reconnect_current", NextAllowedMS: next}
	}
	// Кулдаун автосмены (P1.3): переключение на альтернативу молчит
	// CooldownMS после последней автосмены; переподключение текущего
	// узла кулдауном не блокируется (иначе при WindowMS==CooldownMS
	// сброс окна бюджета делал бы альтернативы недостижимыми).
	if budget.LastSwitchMS != 0 && obs.NowMS-budget.LastSwitchMS < policy.CooldownMS {
		return Decision{State: StateWaiting, Action: "", Reason: "cooldown",
			NextAllowedMS: budget.LastSwitchMS + policy.CooldownMS}
	}
	// Выбор альтернативы (в пределах бюджета окна).
	if budget.Alternatives >= policy.MaxAlternatives || windowExpired(policy, obs, budget) {
		return Decision{State: StateExhausted, Action: "stop", Reason: "budget_exhausted", NextAllowedMS: next}
	}
	alt := pickAlternative(policy, obs)
	if alt == "" {
		// Нет допустимого узла: остановка попыток с объяснимой причиной
		// (политика не ослабляется, прямого соединения нет).
		return Decision{State: StateExhausted, Action: "stop", Reason: "no_eligible_node", NextAllowedMS: next}
	}
	return Decision{State: StateChecking, Action: "check_ready", Node: alt,
		Reason: "check_ready", NextAllowedMS: next}
}

func windowExpired(policy Policy, obs Observation, budget Budget) bool {
	return budget.WindowStartMS != 0 && obs.NowMS-budget.WindowStartMS > policy.WindowMS
}

// pickAlternative — допустимый альтернативный узел: разрешён профилем,
// совместим с движком, устойчивое разрешение равенства оценок (лексикографический
// минимальный ID — детерминированный выбор при равенстве). Текущий узел исключается.
func pickAlternative(policy Policy, obs Observation) string {
	best := ""
	for _, id := range obs.Allowed {
		if id == obs.Current {
			continue
		}
		if !obs.EngineOK[id] {
			continue
		}
		if best == "" || id < best {
			best = id
		}
	}
	return best
}

// Apply обновляет бюджет после выполнения действия (вызывается оболочкой).
// Бюджет не обнуляется простым рестартом: окно и счётчики наследуются.
func Apply(policy Policy, obs Observation, budget Budget, action string) Budget {
	switch action {
	case "reconnect_current":
		budget.CurrentTried++
	case "check_ready":
		budget.Alternatives++
		budget.LastSwitchMS = obs.NowMS
	}
	budget.LastActionMS = obs.NowMS
	budget.Failures = 0 // действие выполнено — счётчик отказов сброшен
	if budget.Alternatives >= policy.MaxAlternatives {
		budget.Exhausted = true
	}
	return budget
}

// ObserveFailure учитывает подтверждённый отказ (неизвестное измерение
// отказом не считается — вызывающая сторона не вызывает её при Fresh=false).
func ObserveFailure(budget Budget) Budget {
	budget.Failures++
	return budget
}

// Sample advances the budget once per distinct observation. Pauses and
// unknown measurements never consume attempts. Reserve before emitting I/O.
func Sample(p Policy, o Observation, b Budget) (Decision, Budget) {
	if b.WindowStartMS != 0 && o.NowMS-b.WindowStartMS >= p.WindowMS {
		b = Budget{LastActionMS: b.LastActionMS, LastSwitchMS: b.LastSwitchMS}
	}
	if !o.Fresh || !o.Degraded || !o.NetworkOK || !o.GuardOK || o.Pinned != "" {
		b.Failures = 0
	} else if b.Failures < p.ConfirmFailures {
		b = ObserveFailure(b)
	}
	d := Decide(p, o, b)
	if d.Action == "reconnect_current" || d.Action == "check_ready" {
		if b.WindowStartMS == 0 {
			b.WindowStartMS = o.NowMS
		}
		b = Apply(p, o, b, d.Action)
	}
	return d, b
}
