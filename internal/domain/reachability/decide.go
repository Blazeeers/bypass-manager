package reachability

import "time"

// Причины решения (план §7): клиенту доступны эти значения.
const (
	ReasonPolicyForced         = "policy_forced"
	ReasonDirectConfirmed      = "direct_confirmed"
	ReasonProxyConfirmed       = "proxy_confirmed"
	ReasonRecovering           = "recovering"
	ReasonInsufficientEvidence = "insufficient_evidence"
	ReasonBothFailed           = "both_failed"
	ReasonUnsupported          = "unsupported"
	ReasonBudgetExhausted      = "budget_exhausted"
	ReasonStaleGeneration      = "stale_generation"
)

// Decision — результат выбора пути для нового соединения.
type Decision struct {
	Route       Path          // выбранный путь (пуст — нет допустимого)
	Reason      string        // причина из списка констант Reason*
	EvidenceAge time.Duration // возраст доказательства выбранного пути
	ValidUntil  time.Time     // до какого момента решение действительно
	FallbackOK  bool          // допустимо ли резервное подключение
}

// Decide — чистый выбор пути для нового соединения. Получает now, политику,
// снимок состояния/доказательств и доступность путей. Никакого I/O.
//
// Порядок (план §2):
//  1. Принудительный путь (vpn/block) — высший приоритет.
//  2. Оба пути недоступны — lastConfirmed с backoff либо both_failed.
//  3. Машина состояний: unknown→direct, direct_ok→direct, suspect→прежний
//     путь с резервом, proxy_ok→удержание, recovering→подтверждение,
//     unavailable→последняя разрешённая политика.
func Decide(now time.Time, policy Policy, snap Snapshot, avail Availability) Decision {
	allowed := func(p Path) bool {
		return p == PathDirect && policy.DirectAllowed && avail.DirectOK || p == PathProxy && policy.ProxyAllowed && avail.ProxyOK
	}
	if policy.Forced.Valid() && !allowed(policy.Forced) {
		return Decision{Reason: ReasonBothFailed}
	}
	result := choose(now, policy, snap, avail)
	if result.Route.Valid() && !allowed(result.Route) {
		return Decision{Reason: ReasonBothFailed}
	}
	result.FallbackOK = result.FallbackOK && allowed(PathDirect) && allowed(PathProxy) && !policy.Forced.Valid()
	return result
}
func choose(now time.Time, policy Policy, snap Snapshot, avail Availability) Decision {
	// 1. Принудительный путь никогда не ослабляется auto.
	if policy.Forced.Valid() {
		return Decision{Route: policy.Forced, Reason: ReasonPolicyForced}
	}

	directOK := policy.DirectAllowed && avail.DirectOK
	proxyOK := policy.ProxyAllowed && avail.ProxyOK
	if !policy.DirectAllowed && !policy.ProxyAllowed {
		return Decision{Route: "", Reason: ReasonUnsupported}
	}

	// 2. Оба пути недоступны.
	if !directOK && !proxyOK {
		if snap.LastConfirmed.Valid() {
			return Decision{Route: snap.LastConfirmed, Reason: ReasonBothFailed}
		}
		return Decision{Route: "", Reason: ReasonBothFailed}
	}

	pathOK := func(p Path) bool {
		return p == PathDirect && directOK || p == PathProxy && proxyOK
	}

	// 3. Машина состояний.
	switch snap.State {
	case StateUnknown:
		// Нет истории: direct, если разрешён и доступен.
		if directOK {
			return Decision{Route: PathDirect, Reason: ReasonInsufficientEvidence, FallbackOK: proxyOK}
		}
		return Decision{Route: PathProxy, Reason: ReasonInsufficientEvidence}
	case StateDirectOK:
		if directOK {
			return directDecision(snap, now)
		}
		if proxyOK {
			return proxyDecision(snap, now)
		}
		return Decision{Route: snap.Preferred, Reason: ReasonBothFailed}

	case StateSuspect:
		// Прежний путь с допустимым резервом.
		prev := snap.Preferred
		if !prev.Valid() {
			prev = PathDirect
		}
		if pathOK(prev) {
			return Decision{Route: prev, Reason: ReasonInsufficientEvidence, FallbackOK: true}
		}
		// Прежний путь потерял — резерв.
		alt := PathDirect
		if prev == PathDirect {
			alt = PathProxy
		}
		if pathOK(alt) {
			return Decision{Route: alt, Reason: ReasonInsufficientEvidence, FallbackOK: true}
		}
		return Decision{Route: prev, Reason: ReasonBothFailed}

	case StateProxyOK:
		// Удержание proxy до HoldUntil.
		if proxyOK && now.Before(snap.HoldUntil) {
			return proxyDecision(snap, now)
		}
		// Истёк срок удержания: первый прямой успех → recovering.
		if directOK {
			return Decision{Route: PathDirect, Reason: ReasonRecovering, FallbackOK: true,
				EvidenceAge: snap.Direct.Age(now), ValidUntil: snap.Direct.ExpiresAt}
		}
		return proxyDecision(snap, now)

	case StateRecovering:
		// До второго подтверждения proxy.
		if proxyOK {
			return Decision{Route: PathProxy, Reason: ReasonRecovering, FallbackOK: true,
				EvidenceAge: snap.Proxy.Age(now), ValidUntil: snap.Proxy.ExpiresAt}
		}
		if directOK {
			return directDecision(snap, now)
		}
		return Decision{Route: snap.Preferred, Reason: ReasonBothFailed}

	case StateUnavailable:
		// Последняя разрешённая политика с backoff.
		if snap.LastConfirmed.Valid() && pathOK(snap.LastConfirmed) {
			return Decision{Route: snap.LastConfirmed, Reason: ReasonBothFailed}
		}
		if directOK {
			return directDecision(snap, now)
		}
		if proxyOK {
			return proxyDecision(snap, now)
		}
		return Decision{Route: "", Reason: ReasonBothFailed}
	}
	return Decision{Route: "", Reason: ReasonInsufficientEvidence}
}

func directDecision(snap Snapshot, now time.Time) Decision {
	return Decision{
		Route: PathDirect, Reason: ReasonDirectConfirmed,
		EvidenceAge: snap.Direct.Age(now), ValidUntil: snap.Direct.ExpiresAt,
	}
}

func proxyDecision(snap Snapshot, now time.Time) Decision {
	return Decision{
		Route: PathProxy, Reason: ReasonProxyConfirmed,
		EvidenceAge: snap.Proxy.Age(now), ValidUntil: snap.Proxy.ExpiresAt,
	}
}
