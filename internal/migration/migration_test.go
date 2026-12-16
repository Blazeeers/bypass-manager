package migration

import (
	"reflect"
	"testing"
)

func TestTruthy(t *testing.T) {
	truthy := []any{true, 1, 1.0, "1", "true", "TRUE", "yes", "on", "да", " Yes "}
	for _, v := range truthy {
		if !Truthy(v) {
			t.Errorf("Truthy(%v) = false, хотим true", v)
		}
	}
	falsy := []any{false, 0, 0.0, "", "0", "false", "no", "нет", nil, "мусор"}
	for _, v := range falsy {
		if Truthy(v) {
			t.Errorf("Truthy(%v) = true, хотим false", v)
		}
	}
}

func TestAsIntFloat(t *testing.T) {
	if AsInt("42", 0) != 42 || AsInt("мусор", 7) != 7 || AsInt(3.9, 0) != 3 {
		t.Error("AsInt")
	}
	if AsFloat("1.5", 0) != 1.5 || AsFloat("мусор", 2.5) != 2.5 {
		t.Error("AsFloat")
	}
}

func TestJSONNorm(t *testing.T) {
	// Ключи отсортированы, компактно, не-ASCII без экранирования.
	got := JSONNorm(map[string]any{"b": 1, "a": "привет"})
	if got != `{"a":"привет","b":1}` {
		t.Errorf("JSONNorm = %s", got)
	}
}

func TestNormDomain(t *testing.T) {
	if NormDomain(" Example.COM. ") != "example.com" {
		t.Error("NormDomain")
	}
}

func TestCountEntries(t *testing.T) {
	text := "a.com\n# комментарий\n\nb.com\nc.com # инлайн\n"
	if CountEntries(text) != 3 {
		t.Errorf("CountEntries = %d, хотим 3", CountEntries(text))
	}
}

func TestRouteOverrides(t *testing.T) {
	raw := map[string]any{
		"Example.com.": "direct",                                 // строка → {path}
		"sub.test.org": map[string]any{"path": "proxy", "ts": 5}, // объект
		"bad.org":      42,                                       // не-объект → заметка
		"unknown.org":  map[string]any{"path": "vpn"},            // неизвестный путь → заметка
	}
	var notes []string
	got := RouteOverrides(raw, &notes)
	// Сортировка по домену; bad.org и unknown.org пропущены с заметками.
	if len(got) != 2 {
		t.Fatalf("записей = %d, хотим 2: %v", len(got), got)
	}
	if got[0]["domain"] != "example.com" || got[0]["path"] != "direct" {
		t.Errorf("первая запись = %v", got[0])
	}
	if got[1]["domain"] != "sub.test.org" || got[1]["path"] != "proxy" || got[1]["since"] != 5 {
		t.Errorf("вторая запись = %v", got[1])
	}
	if len(notes) != 2 {
		t.Errorf("заметок = %d, хотим 2: %v", len(notes), notes)
	}
}

func TestMigrateAutoUpdate(t *testing.T) {
	// already_migrated — выбор пользователя сохраняется (нормализация).
	if v, note := MigrateAutoUpdate(true, true, true); !v || note != "" {
		t.Errorf("already_migrated=true: %v %q", v, note)
	}
	// Ключа нет — новый дефолт False, без заметки.
	if v, note := MigrateAutoUpdate(nil, false, false); v || note != "" {
		t.Errorf("нет ключа: %v %q", v, note)
	}
	// Сохранено true (неразличимо со старым дефолтом) — False + заметка.
	if v, note := MigrateAutoUpdate(true, true, false); v || note == "" {
		t.Errorf("сохранено true: %v %q", v, note)
	}
	// Сохранено false — False без заметки.
	if v, note := MigrateAutoUpdate(false, true, false); v || note != "" {
		t.Errorf("сохранено false: %v %q", v, note)
	}
}

func TestNormaliseAutoUpdateComponents(t *testing.T) {
	if !NormaliseAutoUpdateComponents("true") || !NormaliseAutoUpdateComponents("1") {
		t.Error("строки true/1 должны включать")
	}
	if NormaliseAutoUpdateComponents("мусор") || NormaliseAutoUpdateComponents(nil) {
		t.Error("мусор/nil должны выключать")
	}
}

func TestRouteOverrides_NotDict(t *testing.T) {
	if got := RouteOverrides("не словарь", nil); !reflect.DeepEqual(got, []map[string]any(nil)) && got != nil {
		t.Errorf("не-словарь = %v", got)
	}
}
