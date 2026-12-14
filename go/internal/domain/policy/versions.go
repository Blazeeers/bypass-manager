// Package policy — чистые политики (карточка E06): health-вердикты, guard
// (эскалация с бэкоффами), правило владения системным прокси (panic),
// версии и политика обновлений. Перенос core/domain/{health,guard,panic,
// versions,updates}.py.
//
// Модуль чистый: без I/O, сети и глобального состояния; время передаётся
// параметром (порт Clock). Оркестрация (пробы, загрузки, UAC, реестр) —
// адаптеры платформенного уровня, здесь только решения.
package policy

import (
	"regexp"
	"strconv"
	"strings"
)

// anywhereRe — первая «похожая на версию» подстрока: запасной разбор, если
// строка начинается не с числа («Xray 26.3.27 (…»). Минимум одна точка.
// [0-9] вместо \d: юникод-цифры (²) — не цифры версии.
var anywhereRe = regexp.MustCompile(`[0-9]+(?:\.[0-9]+)+`)

func asciiDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// leadingDigits — числовые цифры в начале части (до первого не-цифрового).
func leadingDigits(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r < '0' || r > '9' {
			break
		}
		b.WriteRune(r)
	}
	return b.String()
}

// VersionKey — числовая версия кортежем чисел; nil, если это не версия.
// ``v``, регистр и хвостовые нули не важны. При неудаче разбора с начала
// ищем первое похожее на версию число в любом месте строки.
// («0.6.9» < «0.6.10» строками проверить нельзя.)
func VersionKey(text string) []int {
	value := strings.TrimSpace(text)
	if strings.HasPrefix(value, "v") || strings.HasPrefix(value, "V") {
		value = value[1:]
	}
	var parts []int
	for _, chunk := range strings.Split(value, ".") {
		digits := leadingDigits(chunk)
		if digits == "" {
			break
		}
		n, err := strconv.Atoi(digits)
		if err != nil {
			break
		}
		parts = append(parts, n)
	}
	if len(parts) == 0 {
		match := anywhereRe.FindString(value)
		if match == "" {
			return nil
		}
		for _, piece := range strings.Split(match, ".") {
			n, err := strconv.Atoi(piece)
			if err != nil {
				return nil
			}
			parts = append(parts, n)
		}
	}
	for len(parts) > 1 && parts[len(parts)-1] == 0 {
		parts = parts[:len(parts)-1]
	}
	return parts
}

// VersionGT — left строго новее right; нераспознанная версия — false.
func VersionGT(left, right string) bool {
	leftKey := VersionKey(left)
	rightKey := VersionKey(right)
	if leftKey == nil || rightKey == nil {
		return false
	}
	return compareInts(leftKey, rightKey) > 0
}

func compareInts(a, b []int) int {
	size := max(len(a), len(b))
	for i := 0; i < size; i++ {
		var av, bv int
		if i < len(a) {
			av = a[i]
		}
		if i < len(b) {
			bv = b[i]
		}
		if av != bv {
			if av < bv {
				return -1
			}
			return 1
		}
	}
	return 0
}