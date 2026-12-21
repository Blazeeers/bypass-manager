package reachability

import "time"

// Policy — параметры разрешения путей для назначения. Влияет на канонический
// policyID (digest) и на решение Decide. Секретов не содержит.
type Policy struct {
	// DirectAllowed / ProxyAllowed — разрешены ли пути политикой.
	DirectAllowed bool
	ProxyAllowed  bool
	// PreferDirect — рабочий прямой маршрут сохраняется вне зависимости от
	// небольшого выигрыша VPN (план §3.3, по умолчанию true).
	PreferDirect bool
	// Forced — принудительный путь (vpn/block/специальная политика). Пустой —
	// нет принуждения. Принудительный vpn/block никогда не ослабляется auto.
	Forced Path
	// Zapret — активен ли Zapret (успех direct = «прямой путь в текущей
	// конфигурации»).
	Zapret bool
}

// Availability — фактическая доступность путей в момент решения (из
// наблюдений и проб).
type Availability struct {
	DirectOK bool
	ProxyOK  bool
}

// State — состояние назначения (машина переходов, план §3.2).
type State int

const (
	StateUnknown     State = iota // нет истории
	StateDirectOK                 // прямой путь подтверждён
	StateSuspect                  // единственный квалифицированный сбой
	StateProxyOK                  // прокси подтверждён (удержание)
	StateRecovering               // истёк срок удержания proxy, ждём подтверждения
	StateUnavailable              // оба пути упали
)

// String — имя состояния (для RPC и диагностики).
func (s State) String() string {
	switch s {
	case StateUnknown:
		return "unknown"
	case StateDirectOK:
		return "direct_ok"
	case StateSuspect:
		return "suspect"
	case StateProxyOK:
		return "proxy_ok"
	case StateRecovering:
		return "recovering"
	case StateUnavailable:
		return "unavailable"
	default:
		return "unknown"
	}
}

// Snapshot — снимок состояния и доказательств назначения для чистого Decide.
type Snapshot struct {
	State         State
	Preferred     Path // предпочтительный путь (предыдущий/закреплённый)
	LastConfirmed Path // последний подтверждённый путь
	Direct        PathEvidence
	Proxy         PathEvidence
	// HoldUntil — до какого момента удерживается proxy_ok (план: 120 с).
	HoldUntil time.Time
}
