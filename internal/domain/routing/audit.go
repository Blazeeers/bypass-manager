package routing

// DefaultAuditDomains — рабочий список аудита. YouTube/Discord —
// намеренно нет (их закрывает stream-fallback, не аудит).
func DefaultAuditDomains() []string {
	base := []string{"api.deepseek.com", "api.telegram.org", "instagram.com",
		"huggingface.co", "github.com", "yandex.ru"}
	out := append(base, ServiceDomains("telegram")...)
	seen := map[string]bool{}
	dedup := out[:0]
	for _, domain := range out {
		if !seen[domain] {
			seen[domain] = true
			dedup = append(dedup, domain)
		}
	}
	return dedup
}

// Verdict — результат аудита домена: измерения прямого и прокси-пути.
type Verdict struct {
	Domain        string
	DirectOK      bool
	DirectChecked bool
	ProxyOK       bool
	ProxyChecked  bool
}

// RouteKind — решение маршрута по вердикту.
type RouteKind string

const (
	RouteDirect  RouteKind = "direct"
	RouteProxy   RouteKind = "proxy"
	RouteUnknown RouteKind = "unknown"
	RouteBroken  RouteKind = "broken"
)

// DecideRoute — решение по вердикту: прямой путь работает — direct;
// прокси не измерен — unknown; прокси работает — proxy; иначе broken.
func DecideRoute(v Verdict) RouteKind {
	if v.DirectOK {
		return RouteDirect
	}
	if !v.ProxyChecked {
		return RouteUnknown
	}
	if v.ProxyOK {
		return RouteProxy
	}
	return RouteBroken
}

// AuditApply — применить вердикты аудита к audit-слою:
//   - direct → запись PathDirect (пропуск, если домен в user — user
//     сильнее; в режиме all direct не пишется);
//   - proxy → запись PathProxy, только если домена нет в user;
//   - unknown/broken → прежняя audit-запись сохраняется;
//   - записи escalation/zapret_off не трогаются;
//   - full=true: домены, выпавшие из списка вердиктов, удаляются из
//     audit-слоя (полный аудит заменяет список).
func AuditApply(l Layers, verdicts []Verdict, mode string, nowMS int64, full bool) Layers {
	inList := map[string]bool{}
	replace := map[string]Path{}
	order := []string{}
	for _, v := range verdicts {
		inList[v.Domain] = true
		var path Path
		switch DecideRoute(v) {
		case RouteDirect:
			if mode == "all" {
				continue // в режиме all всё и так через прокси
			}
			path = PathDirect
		case RouteProxy:
			path = PathProxy
		default:
			continue // unknown/broken: прежняя запись сохраняется
		}
		if _, inUser := l.User[v.Domain]; inUser {
			continue // user сильнее аудита
		}
		if _, exists := replace[v.Domain]; !exists {
			order = append(order, v.Domain)
		}
		replace[v.Domain] = path
	}
	result := make([]Override, 0, len(l.Audit)+len(order))
	kept := map[string]bool{}
	for _, o := range l.Audit {
		kept[o.Domain] = true
		if path, ok := replace[o.Domain]; ok {
			result = append(result, Override{Domain: o.Domain, Path: path, Source: SourceAudit, AtMS: nowMS})
			continue
		}
		if full && !inList[o.Domain] {
			continue // домен выпал из полного списка аудита
		}
		result = append(result, o)
	}
	for _, domain := range order {
		if kept[domain] {
			continue // запись уже заменена выше
		}
		result = append(result, Override{Domain: domain, Path: replace[domain], Source: SourceAudit, AtMS: nowMS})
	}
	l.Audit = result
	return l
}
