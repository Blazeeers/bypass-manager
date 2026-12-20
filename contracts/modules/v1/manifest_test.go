package modules

// Тестовые векторы контракта contracts/modules/v1 (M04.2): строгая схема,
// числовое сравнение версий (1.10 > 1.9), защита путей, пределы, канонические
// байты. Негативные контроли на каждый класс отказа.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

var validRaw = `{
  "schema": 1,
  "id": "diagnostics",
  "version": "1.0.0",
  "kind": "oneshot",
  "os": "linux",
  "arch": "amd64",
  "host_api": {"min": 1, "max": 1},
  "module_api": 1,
  "entry": "bin/diagnostics",
  "provides": ["diagnostics.extended"],
  "requires": [],
  "conflicts": [],
  "permissions": ["probe.controlled"],
  "files": [{"path": "bin/diagnostics", "sha256": "` + strings.Repeat("a", 64) + `", "size": 12345}]
}`

func TestParseValid(t *testing.T) {
	m, err := Parse([]byte(validRaw))
	if err != nil {
		t.Fatalf("валидный манифест отклонён: %v", err)
	}
	if m.ID != "diagnostics" || m.Version != "1.0.0" || m.Kind != KindOneshot {
		t.Errorf("поля: %+v", m)
	}
	if len(m.Files) != 1 || m.Files[0].Size != 12345 {
		t.Errorf("файлы: %+v", m.Files)
	}
}

func TestRejectBadSchema(t *testing.T) {
	for _, raw := range []string{
		strings.Replace(validRaw, `"schema": 1`, `"schema": 2`, 1),
		strings.Replace(validRaw, `"schema": 1`, `"schema": 0`, 1),
	} {
		if _, err := Parse([]byte(raw)); err == nil {
			t.Errorf("схема %q должна отклоняться", raw)
		}
	}
}

func TestRejectUnknownField(t *testing.T) {
	raw := strings.Replace(validRaw, `"module_api": 1`, `"module_api": 1, "extra": true`, 1)
	if _, err := Parse([]byte(raw)); err == nil {
		t.Error("неизвестное поле должно отклоняться")
	}
}

func TestVersionCompareNumeric(t *testing.T) {
	cases := []struct {
		a, b string
		want int
	}{
		{"1.10.0", "1.9.0", 1},  // числовое, не строковое
		{"1.9.0", "1.10.0", -1}, // обратный порядок исключён
		{"1.0", "1.0.0", 0},     // дополнение нулями
		{"2.0.0", "1.99.99", 1}, // старший разряд
		{"1.0.1", "1.0.1", 0},   // равенство
		{"1.0.2", "1.0.1", 1},   // патч
	}
	for _, c := range cases {
		if got := CompareVersions(c.a, c.b); got != c.want {
			t.Errorf("CompareVersions(%q,%q) = %d, хотим %d", c.a, c.b, got, c.want)
		}
	}
	// Строковое сравнение дало бы обратный порядок для 1.10 vs 1.9 — контроль.
	if "1.10.0" < "1.9.0" { // строковое: '1'=='1', '.'=='.', '1'<'9' → true
		// это ожидаемо для строк; числовое должно противоречить строке
		if CompareVersions("1.10.0", "1.9.0") <= 0 {
			t.Error("числовое сравнение 1.10 > 1.9 не сработало")
		}
	}
}

func TestRejectBadVersion(t *testing.T) {
	for _, v := range []string{"", "1", "1.", ".1", "a.b.c", "1.x", "01.0", "1..0"} {
		raw := strings.Replace(validRaw, `"version": "1.0.0"`, `"version": "`+v+`"`, 1)
		if _, err := Parse([]byte(raw)); err == nil {
			t.Errorf("версия %q должна отклоняться", v)
		}
	}
}

func TestRejectPathTraversal(t *testing.T) {
	for _, p := range []string{"../x", "/abs", `C:\x`, "a/../b", "bin//x", "./x", "x/"} {
		raw := strings.Replace(validRaw, `"entry": "bin/diagnostics"`, `"entry": "`+p+`"`, 1)
		if _, err := Parse([]byte(raw)); err == nil {
			t.Errorf("путь %q должен отклоняться", p)
		}
	}
}

func TestRejectWindowsCaseCollision(t *testing.T) {
	hex := strings.Repeat("a", 64)
	raw := `{
  "schema": 1, "id": "m", "version": "1.0.0", "kind": "service", "os": "windows", "arch": "amd64",
  "host_api": {"min": 1, "max": 1}, "module_api": 1, "entry": "bin/m",
  "provides": [], "requires": [], "conflicts": [], "permissions": [],
  "files": [
    {"path": "bin/m", "sha256": "` + hex + `", "size": 1},
    {"path": "bin/M", "sha256": "` + hex + `", "size": 1}
  ]
}`
	if _, err := Parse([]byte(raw)); err == nil {
		t.Error("коллизия путей Windows (регистр) должна отклоняться")
	}
}

func TestRejectBadDigest(t *testing.T) {
	for _, d := range []string{strings.Repeat("a", 63), strings.Repeat("A", 64), strings.Repeat("g", 64), ""} {
		raw := strings.Replace(validRaw, `"sha256": "`+strings.Repeat("a", 64)+`"`, `"sha256": "`+d+`"`, 1)
		if _, err := Parse([]byte(raw)); err == nil {
			t.Errorf("digest %q должен отклоняться", d)
		}
	}
}

func TestRejectLimits(t *testing.T) {
	// Слишком много файлов.
	hex := strings.Repeat("a", 64)
	var files []string
	for i := 0; i <= MaxFiles; i++ {
		files = append(files, `{"path": "bin/f`+itoa(i)+`", "sha256": "`+hex+`", "size": 1}`)
	}
	raw := strings.Replace(validRaw,
		`"files": [{"path": "bin/diagnostics", "sha256": "`+hex+`", "size": 12345}]`,
		`"files": [`+strings.Join(files, ",")+`]`, 1)
	if _, err := Parse([]byte(raw)); err == nil {
		t.Errorf(">%d файлов должен отклоняться", MaxFiles)
	}
	// Общий объём сверх предела.
	raw2 := strings.Replace(validRaw, `"size": 12345`, `"size": `+itoa(MaxTotalSize+1), 1)
	if _, err := Parse([]byte(raw2)); err == nil {
		t.Error("общий объём сверх предела должен отклоняться")
	}
	// Глубина сверх предела.
	deep := "bin/" + strings.Repeat("x/", MaxDepth) + "f"
	raw3 := strings.Replace(validRaw, `"entry": "bin/diagnostics"`, `"entry": "`+deep+`"`, 1)
	if _, err := Parse([]byte(raw3)); err == nil {
		t.Errorf("глубина >%d должна отклоняться", MaxDepth)
	}
}

func TestRejectBadEnums(t *testing.T) {
	for _, pair := range [][2]string{
		{`"kind": "oneshot"`, `"kind": "unknown"`},
		{`"os": "linux"`, `"os": "plan9"`},
		{`"arch": "amd64"`, `"arch": "mips"`},
	} {
		raw := strings.Replace(validRaw, pair[0], pair[1], 1)
		if _, err := Parse([]byte(raw)); err == nil {
			t.Errorf("%s должен отклоняться", pair[1])
		}
	}
}

func TestRejectBadAPIRange(t *testing.T) {
	for _, r := range []string{`"host_api": {"min": 0, "max": 1}`, `"host_api": {"min": 2, "max": 1}`, `"module_api": 0`} {
		var raw string
		switch {
		case strings.HasPrefix(r, `"module_api"`):
			raw = strings.Replace(validRaw, `"module_api": 1`, r, 1)
		default:
			raw = strings.Replace(validRaw, `"host_api": {"min": 1, "max": 1}`, r, 1)
		}
		if _, err := Parse([]byte(raw)); err == nil {
			t.Errorf("%s должен отклоняться", r)
		}
	}
}

func TestCanonicalDeterminism(t *testing.T) {
	m1, err := Parse([]byte(validRaw))
	if err != nil {
		t.Fatal(err)
	}
	m2, err := Parse([]byte(validRaw))
	if err != nil {
		t.Fatal(err)
	}
	c1, err := m1.Canonical()
	if err != nil {
		t.Fatal(err)
	}
	c2, err := m2.Canonical()
	if err != nil {
		t.Fatal(err)
	}
	if string(c1) != string(c2) {
		t.Error("одинаковые манифесты должны давать одинаковые канонические байты")
	}
	// Изменение любого поля меняет канонические байты (подпись чувствительна).
	m3 := m1
	m3.Version = "1.0.1"
	c3, _ := m3.Canonical()
	if string(c1) == string(c3) {
		t.Error("разные манифесты не должны совпадать по каноническим байтам")
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}

// TestExampleManifests — валидируемые примеры манифестов модулей (P5.1):
// zapret2 и tg-ws-proxy проходят строгую схему v1 (плейсхолдер-digest
// допустимы: схема проверяет формат, не наличие файлов).
func TestExampleManifests(t *testing.T) {
	for _, name := range []string{"zapret2.manifest.json", "tg-ws-proxy.manifest.json"} {
		raw, err := os.ReadFile(filepath.Join("..", "..", "..", "examples", "modules", name))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		m, err := Parse(raw)
		if err != nil {
			t.Errorf("%s: пример не прошёл схему v1: %v", name, err)
			continue
		}
		if m.Kind != KindService {
			t.Errorf("%s: kind = %q, хотим service", name, m.Kind)
		}
		found := false
		for _, f := range m.Files {
			if f.Path == m.Entry {
				found = true
			}
		}
		if !found {
			t.Errorf("%s: точка входа %q отсутствует в списке файлов", name, m.Entry)
		}
	}
}
