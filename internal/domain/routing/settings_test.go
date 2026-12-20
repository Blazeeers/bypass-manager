package routing

// Табличные тесты настроек P0.2.1: дефолты, валидация ключей/значений,
// строгая нормализация xray_routes.

import (
	"encoding/json"
	"errors"
	"testing"
)

func TestSettingsFromDefaults(t *testing.T) {
	s := SettingsFrom(nil)
	if s.Mode != "blocked" || s.YouTubeViaVPN || s.DiscordVia != "zapret" ||
		!s.StreamFallback || !s.SystemProxy || s.XrayPort != 10818 || s.XrayStatsPort != 10085 {
		t.Fatalf("дефолты: %+v", s)
	}
	if len(s.UserRoutes) != 0 {
		t.Errorf("UserRoutes = %v", s.UserRoutes)
	}
	// Частичные данные — дефолты для отсутствующих.
	s = SettingsFrom(map[string]any{"routing_mode": "all", "xray_port": 20000})
	if s.Mode != "all" || s.XrayPort != 20000 || s.XrayStatsPort != 10085 || !s.StreamFallback {
		t.Fatalf("частичные: %+v", s)
	}
	// Мусор — дефолт (мягкая нормализация).
	s = SettingsFrom(map[string]any{"routing_mode": "x", "xray_port": 0, "discord_via": "direct", "youtube_via_vpn": "yes"})
	if s.Mode != "blocked" || s.XrayPort != 10818 || s.DiscordVia != "zapret" || s.YouTubeViaVPN {
		t.Fatalf("мусор: %+v", s)
	}
	// json.Number из IPC-пути.
	s = SettingsFrom(map[string]any{"xray_stats_port": json.Number("12345")})
	if s.XrayStatsPort != 12345 {
		t.Errorf("json.Number: %+v", s)
	}
}

func TestValidateKeyTable(t *testing.T) {
	ok := []struct {
		key   string
		value any
	}{
		{"routing_mode", "all"},
		{"routing_mode", "blocked"},
		{"youtube_via_vpn", true},
		{"youtube_via_vpn", false},
		{"discord_via", "zapret"},
		{"discord_via", "vpn"},
		{"xray_stream_fallback", true},
		{"xray_system_proxy", false},
		{"xray_port", 10818},
		{"xray_port", 1},
		{"xray_port", 65535},
		{"xray_port", json.Number("10818")},
		{"xray_port", float64(10818)},
		{"xray_stats_port", 10085},
		{"xray_routes", map[string]any{"youtube.com": "proxy"}},
		{"xray_routes", nil},
	}
	for _, c := range ok {
		if err := ValidateKey(c.key, c.value); err != nil {
			t.Errorf("%s=%v: некорректный отказ: %v", c.key, c.value, err)
		}
	}
	bad := []struct {
		name  string
		key   string
		value any
	}{
		{"режим-мусор", "routing_mode", "x"},
		{"режим-не-строка", "routing_mode", 42},
		{"флаг-строка", "youtube_via_vpn", "yes"},
		{"discord-мусор", "discord_via", "direct"},
		{"порт-0", "xray_port", 0},
		{"порт-70000", "xray_port", 70000},
		{"порт-строка", "xray_port", "10818"},
		{"порт-дробный", "xray_port", 10.5},
		{"stats-порт-0", "xray_stats_port", 0},
		{"routes-кириллица", "xray_routes", map[string]any{"ЯНДЕКС.RU": "direct"}},
		{"routes-пробел", "xray_routes", map[string]any{"youtube com": "proxy"}},
		{"routes-block", "xray_routes", map[string]any{"a.com": "block"}},
		{"routes-не-объект", "xray_routes", "direct"},
		{"чужой-ключ", "mode", "normal"},
		{"чужой-ключ-2", "zapret_dir", "C:\\zapret"},
	}
	for _, c := range bad {
		if err := ValidateKey(c.key, c.value); err == nil {
			t.Errorf("%s: %s=%v: некорректный успех", c.name, c.key, c.value)
		}
	}
	// Чужой ключ — именно ErrUnknownKey.
	if err := ValidateKey("mode", "normal"); !errors.Is(err, ErrUnknownKey) {
		t.Errorf("чужой ключ: %v (хотим ErrUnknownKey)", err)
	}
}

func TestNormaliseUserRoutes(t *testing.T) {
	// nil → пустая карта.
	m, err := NormaliseUserRoutes(nil)
	if err != nil || len(m) != 0 {
		t.Fatalf("nil: %v %v", m, err)
	}
	// Нормализация домена: регистр, www, пробелы, завершающая точка.
	m, err = NormaliseUserRoutes(map[string]any{"WWW.YouTube.com ": "DIRECT", ".example.org.": "proxy"})
	if err != nil {
		t.Fatal(err)
	}
	if m["youtube.com"] != "direct" || m["example.org"] != "proxy" {
		t.Fatalf("нормализация: %v", m)
	}
	// Объектная форма: route берётся, сервер отбрасывается.
	m, err = NormaliseUserRoutes(map[string]any{"a.com": map[string]any{"route": "PROXY", "server": "srv"}})
	if err != nil || m["a.com"] != "proxy" {
		t.Fatalf("объектная форма: %v %v", m, err)
	}
	// Конфликт после нормализации: direct сильнее.
	m, err = NormaliseUserRoutes(map[string]any{"A.com": "proxy", "a.com": "direct"})
	if err != nil || m["a.com"] != "direct" {
		t.Fatalf("конфликт: %v %v", m, err)
	}
	// Ошибки: block, пустой домен, не-ASCII, неверный тип значения.
	for name, v := range map[string]any{
		"block":          map[string]any{"a.com": "block"},
		"пустой домен":   map[string]any{"": "proxy"},
		"кириллица":      map[string]any{"я.ru": "direct"},
		"число-значение": map[string]any{"a.com": 42},
	} {
		if _, err := NormaliseUserRoutes(v); err == nil {
			t.Errorf("%s: некорректный успех", name)
		}
	}
}

func TestIsSettingsKey(t *testing.T) {
	if !IsSettingsKey("routing_mode") || !IsSettingsKey("xray_routes") {
		t.Error("свои ключи отклонены")
	}
	if IsSettingsKey("mode") || IsSettingsKey("theme") || IsSettingsKey("") {
		t.Error("чужой ключ принят")
	}
}
