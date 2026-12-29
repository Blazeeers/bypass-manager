package daemon

import (
	"encoding/json"
	"fmt"
	"sync"
	"testing"

	"github.com/Blazeeers/bypass-manager/internal/protocol"
)

// TestSettingsPatchConcurrentSameRevision — F1-01: два разных изменения
// одной ревизии одновременно. Проходит ровно одно; остальные получают
// STALE_REVISION; данные победителя сохранены; ревизия увеличена на 1.
func TestSettingsPatchConcurrentSameRevision(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, e := s.dispatch("settings.patch", map[string]any{
		"operation_id":        "op-base",
		"patch":               map[string]any{"mode": "all"},
		"expected_config_rev": json.Number("0"),
	}); e != nil {
		t.Fatal(e)
	}
	const n = 8
	var wg sync.WaitGroup
	var mu sync.Mutex
	wins, stale, other := 0, 0, 0
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, e := s.dispatch("settings.patch", map[string]any{
				"operation_id":        fmt.Sprintf("op-conc-%d", i),
				"patch":               map[string]any{"mode": fmt.Sprintf("mode-%d", i)},
				"expected_config_rev": json.Number("1"),
			})
			mu.Lock()
			switch {
			case e == nil:
				wins++
			case e.Kind == protocol.KindStaleRevision:
				stale++
			default:
				other++
			}
			mu.Unlock()
		}(i)
	}
	wg.Wait()
	if wins != 1 {
		t.Errorf("успешных патчей = %d, хотим ровно 1", wins)
	}
	if stale != n-1 {
		t.Errorf("STALE_REVISION = %d, хотим %d", stale, n-1)
	}
	if other != 0 {
		t.Errorf("иных ошибок = %d, хотим 0", other)
	}
	st, err := s.store.Load()
	if err != nil {
		t.Fatal(err)
	}
	if st.Revision != 2 {
		t.Errorf("ревизия = %d, хотим 2 (одно изменение)", st.Revision)
	}
	out, e := s.dispatch("settings.get", map[string]any{})
	if e != nil {
		t.Fatal(e)
	}
	settings, _ := out["settings"].(map[string]any)
	mode, _ := settings["mode"].(string)
	if len(mode) != len("mode-0") {
		t.Errorf("mode = %v, хотим значение победителя", mode)
	}
}

// TestSettingsGetPatch — чтение и патч настроек (Q4-G02): ревизия,
// STALE_REVISION, идемпотентность по operation_id, маскирование секретов.
func TestSettingsGetPatch(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	// Пустые настройки.
	out, e := s.dispatch("settings.get", map[string]any{})
	if e != nil {
		t.Fatal(e)
	}
	if out["config_rev"] != 0 {
		t.Errorf("config_rev = %v, хотим 0", out["config_rev"])
	}
	if settings, _ := out["settings"].(map[string]any); len(settings) != 2 || settings["capture_mode"] != "existing_proxy" || settings["routing_mode"] != "blocked" {
		t.Errorf("settings = %v, ожидаются только режимы по умолчанию", out["settings"])
	}

	// Патч с верной ревизией.
	patch := map[string]any{
		"operation_id":        "op-settings-1",
		"patch":               map[string]any{"mode": "all", "api_key": "secret-value-123456"},
		"expected_config_rev": json.Number("0"),
	}
	out, e = s.dispatch("settings.patch", patch)
	if e != nil {
		t.Fatal(e)
	}
	if revOf(t, out) != 1 {
		t.Errorf("config_rev = %v, хотим 1", out["config_rev"])
	}

	// Чтение: значение видно, секрет маскируется.
	out, e = s.dispatch("settings.get", map[string]any{})
	if e != nil {
		t.Fatal(e)
	}
	settings, _ := out["settings"].(map[string]any)
	if settings["mode"] != "all" {
		t.Errorf("mode = %v", settings["mode"])
	}
	if settings["api_key"] != maskedSettings {
		t.Errorf("api_key = %v, хотим маскирование", settings["api_key"])
	}

	// Устаревшая ревизия: STALE_REVISION.
	if _, e := s.dispatch("settings.patch", map[string]any{
		"operation_id":        "op-settings-2",
		"patch":               map[string]any{"mode": "blocked"},
		"expected_config_rev": json.Number("0"),
	}); e == nil || e.Kind != protocol.KindStaleRevision {
		t.Errorf("ожидался STALE_REVISION: %v", e)
	}

	// Повтор с тем же ключом: тот же результат, эффект не удваивается.
	out, e = s.dispatch("settings.patch", patch)
	if e != nil {
		t.Fatal(e)
	}
	if revOf(t, out) != 1 {
		t.Errorf("повтор: config_rev = %v, хотим 1", out["config_rev"])
	}
	st, err := s.store.Load()
	if err != nil {
		t.Fatal(err)
	}
	if st.Revision != 1 {
		t.Errorf("ревизия хранилища = %d, хотим 1 (повтор без эффекта)", st.Revision)
	}

	// Тот же ключ с иным патчем: OPERATION_CONFLICT.
	if _, e := s.dispatch("settings.patch", map[string]any{
		"operation_id":        "op-settings-1",
		"patch":               map[string]any{"mode": "tun"},
		"expected_config_rev": json.Number("1"),
	}); e == nil || e.Kind != protocol.KindOperationConflict {
		t.Errorf("ожидался OPERATION_CONFLICT: %v", e)
	}
}

// revOf — config_rev из результата (прямой ответ — int, повтор из журнала —
// число JSON).
func revOf(t *testing.T, out map[string]any) int {
	t.Helper()
	switch v := out["config_rev"].(type) {
	case int:
		return v
	case float64:
		return int(v)
	case json.Number:
		n, _ := v.Int64()
		return int(n)
	}
	t.Fatalf("config_rev: %T %v", out["config_rev"], out["config_rev"])
	return 0
}

// TestSettingsPatchRoutingKeys — P0.2.2: settings.patch принимает ключи
// маршрутизации (валидация через internal/domain/routing) и будит
// оркестратор; чужие/невалидные значения — INVALID_PARAMS.
func TestSettingsPatchRoutingKeys(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	// Валидный ключ: ревизия растёт.
	out, e := s.dispatch("settings.patch", map[string]any{
		"operation_id":        "op-routing-1",
		"patch":               map[string]any{"routing_mode": "all"},
		"expected_config_rev": json.Number("0"),
	})
	if e != nil {
		t.Fatal(e)
	}
	if revOf(t, out) != 1 {
		t.Errorf("config_rev = %v, хотим 1", out["config_rev"])
	}
	// Повтор с тем же operation_id и теми же параметрами: идемпотентно,
	// эффект не удваивается (журнал возвращает сохранённый результат).
	out, e = s.dispatch("settings.patch", map[string]any{
		"operation_id":        "op-routing-1",
		"patch":               map[string]any{"routing_mode": "all"},
		"expected_config_rev": json.Number("0"),
	})
	if e != nil {
		t.Fatal(e)
	}
	if revOf(t, out) != 1 {
		t.Errorf("повтор: config_rev = %v, хотим 1", out["config_rev"])
	}
	st, err := s.store.Load()
	if err != nil {
		t.Fatal(err)
	}
	if st.Revision != 1 {
		t.Errorf("ревизия хранилища = %d, хотим 1", st.Revision)
	}
	if st.Data["routing_mode"] != "all" {
		t.Errorf("routing_mode = %v, хотим all", st.Data["routing_mode"])
	}
	// xray_routes: объект домен→direct|proxy принимается.
	if _, e := s.dispatch("settings.patch", map[string]any{
		"operation_id":        "op-routing-2",
		"patch":               map[string]any{"xray_routes": map[string]any{"youtube.com": "proxy"}},
		"expected_config_rev": json.Number("1"),
	}); e != nil {
		t.Fatal(e)
	}
	// Невалидные значения — INVALID_PARAMS (ревизия не растёт).
	bad := []map[string]any{
		{"routing_mode": "x"},
		{"xray_port": 0},
		{"xray_port": 70000},
		{"xray_port": "10818"},
		{"xray_routes": map[string]any{"youtube.com": "block"}},
		{"unknown_key": "value"},
	}
	for i, patch := range bad {
		if _, e := s.dispatch("settings.patch", map[string]any{
			"operation_id":        fmt.Sprintf("op-routing-bad-%d", i),
			"patch":               patch,
			"expected_config_rev": json.Number("2"),
		}); e == nil || e.Kind != protocol.KindInvalidParams {
			t.Errorf("патч %v: ожидался INVALID_PARAMS: %v", patch, e)
		}
	}
	st, err = s.store.Load()
	if err != nil {
		t.Fatal(err)
	}
	if st.Revision != 2 {
		t.Errorf("ревизия после невалидных патчей = %d, хотим 2 (без эффекта)", st.Revision)
	}
}

// TestSettingsGetKeys — фильтр ключей (Q4-G02).
func TestSettingsGetKeys(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, e := s.dispatch("settings.patch", map[string]any{
		"operation_id":        "op-keys",
		"patch":               map[string]any{"mode": "all", "api_key": "test"},
		"expected_config_rev": json.Number("0"),
	}); e != nil {
		t.Fatal(e)
	}
	out, e := s.dispatch("settings.get", map[string]any{"keys": []any{"mode"}})
	if e != nil {
		t.Fatal(e)
	}
	settings, _ := out["settings"].(map[string]any)
	if len(settings) != 1 || settings["mode"] != "all" {
		t.Errorf("keys-фильтр: %v", settings)
	}
}
