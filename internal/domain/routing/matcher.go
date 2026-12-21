package routing

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"
	"strings"
)

// MatcherKind — тип селектора упорядоченного матчера.
type MatcherKind int

const (
	MatcherDomain   MatcherKind = iota // домен (DNS-суффикс)
	MatcherGamePort                    // игровой вход (порт)
	MatcherProcess                     // процесс
)

// Matcher — упорядоченный матчер профиля: селектор и путь. Оба компилятора
// (Xray и при появлении sing-box) потребляют один упорядоченный список без
// пересортировки по типу внутри генераторов (план §2).
type Matcher struct {
	Kind     MatcherKind
	Domain   string // доменное правило (MatcherDomain)
	GamePort int    // игровой порт (MatcherGamePort)
	Process  string // процесс (MatcherProcess)
	Path     string // auto | vpn | direct | block
	Index    int    // порядок в исходном массиве (равный приоритет)
}

// CompileMatchers упорядочивает правила профиля в общий список матчеров:
// домены (самое длинное совпадение DNS-суффикса), затем игровой вход, затем
// процесс. Равный приоритет разрешается порядком массива; ключи map
// сортируются. Возвращает детерминированный список.
func CompileMatchers(rules []RoutingRule) []Matcher {
	out := make([]Matcher, 0, len(rules))
	for i, r := range rules {
		m := Matcher{Path: r.Path, Index: i}
		switch {
		case len(r.Domains) > 0:
			m.Kind = MatcherDomain
			// Доменное правило с несколькими доменами — первое (детерминированно).
			m.Domain = r.Domains[0]
		case r.GamePort != 0:
			m.Kind = MatcherGamePort
			m.GamePort = r.GamePort
		case r.Process != "":
			m.Kind = MatcherProcess
			m.Process = r.Process
		default:
			continue
		}
		out = append(out, m)
	}
	return out
}

// Destination — назначение для выбора победителя: хост, порт, процесс.
type Destination struct {
	Host    string
	Port    int
	Process string
}

// Winner — фактический победитель для назначения. Отдельный block имеет
// высший пользовательский приоритет; затем самое длинное совпадение
// DNS-суффикса, затем игровой вход, затем процесс. Равный приоритет —
// порядок массива (Index). Нераспознанное имя процесса маршрута не создаёт.
func Winner(matchers []Matcher, dest Destination) (Matcher, bool) {
	// block — высший приоритет.
	for _, m := range matchers {
		if m.Path == "block" && matcherMatches(m, dest) {
			return m, true
		}
	}
	// Домены: самое длинное совпадение DNS-суффикса.
	bestLen := -1
	var best Matcher
	found := false
	for _, m := range matchers {
		if m.Kind != MatcherDomain || m.Path == "block" {
			continue
		}
		if domainMatches(m.Domain, dest.Host) && len(m.Domain) > bestLen {
			bestLen = len(m.Domain)
			best = m
			found = true
		}
	}
	if found {
		return best, true
	}
	// Игровой вход.
	for _, m := range matchers {
		if m.Kind == MatcherGamePort && m.Path != "block" && m.GamePort == dest.Port {
			return m, true
		}
	}
	// Процесс.
	for _, m := range matchers {
		if m.Kind == MatcherProcess && m.Path != "block" && m.Process == dest.Process {
			return m, true
		}
	}
	return Matcher{}, false
}

// matcherMatches — совпадает ли матчер с назначением (любой тип).
func matcherMatches(m Matcher, dest Destination) bool {
	switch m.Kind {
	case MatcherDomain:
		return domainMatches(m.Domain, dest.Host)
	case MatcherGamePort:
		return m.GamePort == dest.Port
	case MatcherProcess:
		return m.Process == dest.Process
	}
	return false
}

// domainMatches — доменное совпадение: точное или DNS-суффикс.
func domainMatches(rule, host string) bool {
	rule = strings.ToLower(strings.TrimSuffix(rule, "."))
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	if rule == "" || host == "" {
		return false
	}
	return host == rule || strings.HasSuffix(host, "."+rule)
}

// StaticPlanFingerprint — канонический отпечаток статического плана
// (упорядоченных матчеров активного профиля). Структурные изменения набора
// матчеров, режима охвата или узла допускают штатный reconfigure; отпечаток
// не включает случайные порты/секреты и текущие результаты (план §6).
// Динамические решения (reachability) в отпечаток не входят.
func StaticPlanFingerprint(profiles map[string]RoutingProfile, active string, mode string) string {
	h := sha256.New()
	fmt.Fprintf(h, "mode=%s|active=%s", mode, active)
	profile, ok := profiles[active]
	if !ok {
		return hex.EncodeToString(h.Sum(nil))
	}
	matchers := CompileMatchers(profile.Rules)
	// Сортировка по (kind, selector, path) для канонического порядка.
	sort.Slice(matchers, func(i, j int) bool {
		a, b := matchers[i], matchers[j]
		if a.Kind != b.Kind {
			return a.Kind < b.Kind
		}
		if a.Domain != b.Domain {
			return a.Domain < b.Domain
		}
		if a.GamePort != b.GamePort {
			return a.GamePort < b.GamePort
		}
		if a.Process != b.Process {
			return a.Process < b.Process
		}
		return a.Path < b.Path
	})
	for _, m := range matchers {
		fmt.Fprintf(h, "|%d:%s:%d:%s:%s", m.Kind, m.Domain, m.GamePort, m.Process, m.Path)
	}
	return hex.EncodeToString(h.Sum(nil))
}
