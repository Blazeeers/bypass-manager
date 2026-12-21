package routing

// GroupState — состояние одной группы каталога между тактами
// планировщика. Хранится по стабильному ID группы (каноническое имя
// группы — её ID из каталога, а не «youtube»/«discord»), поэтому новая
// группа получает ту же логику и независимую историю без правок кода.
type GroupState struct {
	// Intent — источник текущего намерения: "user" | "forced" | "auto".
	Intent string
	// Applied — путь, фактически применённый в движке ("" — ещё не
	// применялся; при первом такте принимается равным Desired).
	Applied string
	// Desired — путь, выбранный текущим решением.
	Desired string
	// User — намерение пользователя на прошлом такте (путь или "").
	User string
	// Reason — причина текущего состояния: причина цепочки при
	// применённом решении, "user"/"forced" при немедленном действии,
	// "hysteresis"/"cooldown" при ожидании.
	Reason string
	// Need — выбранный путь требует VPN-оверрайда (vpn/proxy/xray).
	Need bool
	// Forced — намерение применено принудительно (без гистерезиса).
	Forced bool
	// MismatchMS — начало расхождения Desired/Applied группы (0 — нет).
	// Имя без legacy-окончания: это таймер группы, а не общий флаг DTO.
	MismatchMS int64
	// LastSuccessMS — момент последнего совпадения Desired/Applied.
	LastSuccessMS int64
	// CooldownUntilMS — до какого момента группе нельзя действовать
	// автоматически (после отправленного действия).
	CooldownUntilMS int64
}

// GroupStates — состояния групп по ID каталога.
type GroupStates map[string]GroupState
