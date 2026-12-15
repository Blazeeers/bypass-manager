package migration

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

// fixtureCase — профиль старой версии и ожидаемый результат миграции.
type fixtureCase struct {
	file                          string
	legacy                        []string       // ключи, которые должны исчезнуть
	expect                        map[string]any // ожидаемые значения после миграции
	preserved                     map[string]any // ключи, сохранённые без изменений (включая секреты)
	rollbackBefore, rollbackAfter bool
}

var fixtureCases = []fixtureCase{
	{
		// Чистый профиль: нет ни старых, ни новых ключей — конфиг не меняется,
		// возврат разрешён (схема совместима).
		file:           "omarchy-4.1.2-clean.json",
		expect:         map[string]any{"desired_mode": "normal", "autoconnect": false},
		preserved:      map[string]any{"desired_mode": "normal", "autoconnect": false},
		rollbackBefore: true, rollbackAfter: true,
	},
	{
		// Заполненный профиль: все старые ключи перенесены, секрет сохранён.
		file:   "omarchy-4.1.2-filled.json",
		legacy: []string{"refilter", "refilter_enabled", "theme"},
		expect: map[string]any{
			"blocked_list_enabled":   true,
			"theme_mode":             "dark",
			"auto_update_components": false, // §12.1: true неразличим со старым дефолтом
			"subscription_url":       "https://example.invalid/personal-key",
		},
		preserved:      map[string]any{"desired_mode": "normal", "subscription_url": "https://example.invalid/personal-key"},
		rollbackBefore: true, rollbackAfter: false,
	},
	{
		// Частичный профиль: только refilter=false — theme_mode не создаётся.
		file:           "omarchy-4.1.2-partial.json",
		legacy:         []string{"refilter", "refilter_enabled", "theme"},
		expect:         map[string]any{"blocked_list_enabled": false},
		preserved:      map[string]any{},
		rollbackBefore: true, rollbackAfter: false,
	},
	{
		// Уже перенесённый: повторная миграция — no-op, выбор не перетирается.
		file:           "omarchy-4.1.2-migrated.json",
		expect:         map[string]any{"blocked_list_enabled": true, "theme_mode": "dark", "auto_update_components": false},
		preserved:      map[string]any{"blocked_list_enabled": true, "theme_mode": "dark", "auto_update_components": false},
		rollbackBefore: false, rollbackAfter: false,
	},
	{
		// Новые поля без представления в старой схеме — сохраняются.
		file:           "omarchy-4.1.2-newfields.json",
		legacy:         []string{"refilter", "refilter_enabled"},
		expect:         map[string]any{"blocked_list_enabled": true, "future_field": map[string]any{"nested": float64(1)}, "unknown_key": "keep"},
		preserved:      map[string]any{"future_field": map[string]any{"nested": float64(1)}, "unknown_key": "keep"},
		rollbackBefore: true, rollbackAfter: false,
	},
	{
		// Tray 2.0.3.1: theme мигрирует при чтении, прочие ключи сохраняются.
		file:           "tray-2.0.3.1-legacy.json",
		legacy:         []string{"theme"},
		expect:         map[string]any{"theme_mode": "dark"},
		preserved:      map[string]any{"zapret_dir": "C:\\zapret", "desired_mode": "normal"},
		rollbackBefore: true, rollbackAfter: false,
	},
}

func loadFixture(t *testing.T, name string) map[string]any {
	t.Helper()
	path := filepath.Join("..", "..", "..", "fixtures", "migrations", name)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("фикстура %s: %v", name, err)
	}
	var cfg map[string]any
	if err := json.Unmarshal(raw, &cfg); err != nil {
		t.Fatalf("фикстура %s: не разобрался: %v", name, err)
	}
	return cfg
}

func copyCfg(cfg map[string]any) map[string]any {
	out := make(map[string]any, len(cfg))
	for k, v := range cfg {
		out[k] = v
	}
	return out
}

// TestMigrationCompatibility — матрица поддерживаемых старых версий (F05):
// старый → новый → редактирование → повторный запуск; возврат по §3.3;
// секреты и незнакомые поля переживают миграцию.
func TestMigrationCompatibility(t *testing.T) {
	for _, c := range fixtureCases {
		before := loadFixture(t, c.file)
		after := ApplyIdempotent(before, false)

		// Старые ключи удалены («в новый файл не попадают»).
		for _, key := range c.legacy {
			if _, ok := after[key]; ok {
				t.Errorf("%s: старый ключ %s не удалён", c.file, key)
			}
		}
		// Ожидаемые значения.
		for key, want := range c.expect {
			if !reflect.DeepEqual(after[key], want) {
				t.Errorf("%s: %s = %v, хотим %v", c.file, key, after[key], want)
			}
		}
		// Сохранённые ключи (включая секреты) не изменены.
		for key, want := range c.preserved {
			if !reflect.DeepEqual(after[key], want) {
				t.Errorf("%s: сохранённый ключ %s = %v, хотим %v", c.file, key, after[key], want)
			}
		}
		// Повторный запуск (уже мигрировано): §12.1 добавляет дефолт
		// auto_update_components=false, если ключа нет; далее — стабильно.
		second := ApplyIdempotent(after, true)
		third := ApplyIdempotent(second, true)
		if JSONNorm(third) != JSONNorm(second) {
			t.Errorf("%s: повторная миграция не стабильна:\n%s\n%s", c.file, JSONNorm(third), JSONNorm(second))
		}
		// Редактирование после миграции → повторный запуск сохраняет правку.
		edited := copyCfg(after)
		edited["future_field"] = map[string]any{"nested": 2}
		afterEdit := ApplyIdempotent(edited, true)
		if !reflect.DeepEqual(afterEdit["future_field"], map[string]any{"nested": 2}) {
			t.Errorf("%s: правка после миграции потеряна: %v", c.file, afterEdit["future_field"])
		}
		// Возврат по §3.3: до миграции разрешён, после (новые записи) — остановлен.
		allowedBefore, _ := RollbackPolicy(before)
		allowedAfter, reasonAfter := RollbackPolicy(after)
		if allowedBefore != c.rollbackBefore {
			t.Errorf("%s: возврат до миграции: %v, хотим %v", c.file, allowedBefore, c.rollbackBefore)
		}
		if allowedAfter != c.rollbackAfter {
			t.Errorf("%s: возврат после миграции: %v, хотим %v", c.file, allowedAfter, c.rollbackAfter)
		}
		if !c.rollbackAfter && reasonAfter == "" {
			t.Errorf("%s: остановка возврата без объяснения", c.file)
		}
	}
}
