package routing

import "strings"

// MergeBypass — слияние существующего bypass-листа с нашим (P0.4.1):
// чужие записи сохраняются (порядок сохраняется), наши добавляются в конец;
// дедупликация без учёта регистра; «<local>» сохраняется как есть.
func MergeBypass(existing, ours []string) []string {
	out := []string{}
	seen := map[string]bool{}
	add := func(entry string) {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			return
		}
		key := strings.ToLower(entry)
		if seen[key] {
			return
		}
		seen[key] = true
		out = append(out, entry)
	}
	for _, entry := range existing {
		add(entry)
	}
	for _, entry := range ours {
		add(entry)
	}
	return out
}

// BypassEntries — наш bypass-лист: локальные адреса плюс домены, которые
// НЕ должны идти в системный прокси (direct-домены и stream-домены, когда
// они идут напрямую через zapret). Вызов передаёт stream-домены только
// когда они direct: proxy-домен в bypass не попадает.
func BypassEntries(directDomains, streamDirectDomains []string) []string {
	ours := []string{"<local>", "127.0.0.1", "localhost"}
	ours = append(ours, directDomains...)
	ours = append(ours, streamDirectDomains...)
	return ours
}
