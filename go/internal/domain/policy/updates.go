package policy

import (
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

const (
	// AssetTemplate — фиксированное имя релизного архива: CI и локальная
	// сборка дают одно и то же; выбор ассета — по точному имени.
	AssetTemplate = "obhody-%s.zip"
)

// AllowedUpdateHosts — разрешённые домены ссылок обновления.
var AllowedUpdateHosts = map[string]bool{
	"github.com": true, "codeload.github.com": true, "api.github.com": true,
	"objects.githubusercontent.com": true,
}

// VersionTuple — «v2.0.10» → (2, 0, 10); nil, если это не числовая версия.
// Суффикс пререлиза отбрасывается — такие релизы всё равно не ставим.
// ОТЛИЧИЕ от VersionKey (омарчи): tray-алгоритм требует все-цифровые части
// и режет пререлиз по -/+, без поиска версии в середине строки и без
// срезки хвостовых нулей.
func VersionTuple(text string) []int {
	raw := strings.TrimSpace(text)
	if raw == "" {
		return nil
	}
	raw = strings.TrimLeft(raw, "vV")
	for _, separator := range []string{"-", "+"} {
		if i := strings.Index(raw, separator); i >= 0 {
			raw = raw[:i]
		}
	}
	parts := strings.Split(raw, ".")
	if len(parts) == 0 {
		return nil
	}
	tuple := make([]int, 0, len(parts))
	for _, part := range parts {
		if !asciiDigits(part) {
			return nil
		}
		n, err := strconv.Atoi(part)
		if err != nil {
			// Чрезмерно длинные части — честный отказ, не паника.
			return nil
		}
		tuple = append(tuple, n)
	}
	return tuple
}

// IsNewer — установленная версия строго старше последней.
func IsNewer(installed, latest string) bool {
	have := VersionTuple(installed)
	want := VersionTuple(latest)
	if have == nil || want == nil {
		return false
	}
	size := max(len(have), len(want))
	for i := 0; i < size; i++ {
		var hv, wv int
		if i < len(have) {
			hv = have[i]
		}
		if i < len(want) {
			wv = want[i]
		}
		if hv != wv {
			return hv < wv
		}
	}
	return false
}

// CoreOutdated — «ядро устарело»: закреплённая версия новее установленной.
// Битая/пустая версия — false (нельзя подтвердить устаревание — честный
// отказ, апдейтер платформы не должен ломаться на мусоре).
func CoreOutdated(installed, pinned string) bool {
	return IsNewer(strings.TrimSpace(installed), strings.TrimSpace(pinned))
}

func assetSize(value any) int {
	switch t := value.(type) {
	case float64:
		return int(t)
	case int:
		return t
	case string:
		if n, err := strconv.Atoi(strings.TrimSpace(t)); err == nil {
			return n
		}
	}
	// Мусор («?») — 0, а не падение: повреждённые метаданные одного релиза
	// не должны ронять проверку всего источника.
	return 0
}

// ReleaseFrom — нормализация записи релиза.
func ReleaseFrom(data map[string]any) map[string]any {
	return map[string]any{
		"tag":          strAny(data["tag"]),
		"version":      strAny(data["version"]),
		"url":          strAny(data["url"]),
		"size":         assetSize(data["size"]),
		"digest":       strAny(data["digest"]),
		"published_at": strAny(data["published_at"]),
	}
}

// SafeURL — проверяет схему и домен; только https и разрешённые домены
// GitHub (или *.githubusercontent.com).
func SafeURL(rawURL string) (string, error) {
	parsed, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return "", fmt.Errorf("разрешены только https-ссылки GitHub")
	}
	host := strings.ToLower(parsed.Hostname())
	if parsed.Scheme != "https" || host == "" {
		return "", fmt.Errorf("разрешены только https-ссылки GitHub")
	}
	if !AllowedUpdateHosts[host] && !strings.HasSuffix(host, ".githubusercontent.com") {
		return "", fmt.Errorf("домен не разрешён: %s", host)
	}
	return rawURL, nil
}

// ParseRelease — выбирает релиз и его архив; пререлизы и черновики
// пропускает. Ассет ищется по точному имени obhody-<version>.zip.
func ParseRelease(data map[string]any) map[string]any {
	if data == nil {
		return nil
	}
	if truthy(data["prerelease"]) || truthy(data["draft"]) {
		return nil
	}
	tag := strings.TrimSpace(strAny(data["tag_name"]))
	if tag == "" {
		return nil
	}
	version := strings.TrimLeft(tag, "vV")
	wanted := strings.ToLower(fmt.Sprintf(AssetTemplate, version))
	var asset map[string]any
	if assets, ok := data["assets"].([]any); ok {
		for _, raw := range assets {
			item, ok := raw.(map[string]any)
			if !ok {
				item = map[string]any{}
			}
			name := strings.ToLower(strAny(item["name"]))
			if name == wanted && strAny(item["browser_download_url"]) != "" {
				asset = item
				break
			}
		}
	}
	if asset == nil {
		return nil
	}
	rawURL := strAny(asset["browser_download_url"])
	if _, err := SafeURL(rawURL); err != nil {
		return nil
	}
	return map[string]any{
		"tag":          tag,
		"version":      version,
		"url":          rawURL,
		"size":         assetSize(asset["size"]),
		"digest":       strAny(asset["digest"]),
		"published_at": strAny(data["published_at"]),
	}
}

// ---- omarchy: пакетные версии (pacman/AUR epoch:version-pkgrel) ----

var epochPrefix = regexp.MustCompile(`^[0-9]+:`)

// StripV — версия без ведущего v: «v4.0.11» и «4.0.11» — одно и то же.
func StripV(text string) string {
	value := strings.TrimSpace(text)
	if strings.HasPrefix(value, "v") || strings.HasPrefix(value, "V") {
		value = strings.TrimSpace(value[1:])
	}
	return value
}

// PackageKey — ключ версии пакета: (epoch, кортеж чисел, pkgrel); ok=false —
// не пакетная.
func PackageKey(text string) (int, []int, int, bool) {
	value := StripV(text)
	// Строгий формат [epoch:]version[-pkgrel]: одна регулярка с двумя
	// альтернативами не нужна — разбираем руками.
	epoch := 0
	rest := value
	if i := strings.Index(rest, ":"); i >= 0 {
		head := rest[:i]
		if !asciiDigits(head) {
			return 0, nil, 0, false
		}
		n, err := strconv.Atoi(head)
		if err != nil {
			return 0, nil, 0, false
		}
		epoch = n
		rest = rest[i+1:]
	}
	pkgrel := 0
	if i := strings.LastIndex(rest, "-"); i >= 0 {
		tail := rest[i+1:]
		if !asciiDigits(tail) {
			return 0, nil, 0, false
		}
		n, err := strconv.Atoi(tail)
		if err != nil {
			return 0, nil, 0, false
		}
		pkgrel = n
		rest = rest[:i]
	}
	parts := strings.Split(rest, ".")
	if len(parts) == 0 || !asciiDigits(parts[0]) {
		return 0, nil, 0, false
	}
	version := make([]int, 0, len(parts))
	for _, piece := range parts {
		if !asciiDigits(piece) {
			return 0, nil, 0, false
		}
		n, err := strconv.Atoi(piece)
		if err != nil {
			return 0, nil, 0, false
		}
		version = append(version, n)
	}
	return epoch, version, pkgrel, true
}

// PackageCompare — сравнить пакетные версии: -1/0/1; ok=false — не пакетные.
// epoch сравнивается, только когда он явно указан у обеих сторон: тег
// релиза эпохи не несёт, и упаковочная эпоха установленного пакета не
// должна скрывать обновление upstream.
func PackageCompare(installed, latest string) (int, bool) {
	epochHave, versionHave, relHave, okHave := PackageKey(installed)
	epochWant, versionWant, relWant, okWant := PackageKey(latest)
	if !okHave || !okWant {
		return 0, false
	}
	haveEpoch := epochPrefix.MatchString(StripV(installed))
	wantEpoch := epochPrefix.MatchString(StripV(latest))
	if !(haveEpoch && wantEpoch) {
		// Одна сторона без эпохи — сравниваем только версию и ревизию.
		epochHave, epochWant = 0, 0
	}
	if epochHave != epochWant {
		if epochHave < epochWant {
			return -1, true
		}
		return 1, true
	}
	if c := compareInts(versionHave, versionWant); c != 0 {
		return c, true
	}
	if relHave != relWant {
		if relHave < relWant {
			return -1, true
		}
		return 1, true
	}
	return 0, true
}

// IsOutdated — установленная версия старше последней. Пустая — не
// устарела. Сначала пакетное сравнение (без него 1.0.8-1 и 1.0.8-2
// выглядели равными); если версии не пакетные — разбор через VersionKey.
// Неразборчивая версия — «неизвестно», а не «старая».
func IsOutdated(installed, latest string) bool {
	haveRaw := strings.TrimSpace(installed)
	wantRaw := strings.TrimSpace(latest)
	if haveRaw == "" || wantRaw == "" {
		return false
	}
	if comparison, ok := PackageCompare(haveRaw, wantRaw); ok {
		return comparison < 0
	}
	have := VersionKey(haveRaw)
	want := VersionKey(wantRaw)
	if have == nil || want == nil {
		return false
	}
	return compareInts(have, want) < 0
}
