package daemon

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/Blazeeers/bypass-manager/internal/storage"
)

// F1-04: вложенные карты и массивы, старые профили, URL — публичные ответы
// маскируются рекурсивно; тестовые секреты не попадают в ответы.
func TestPrivacyNestedSecretsMasked(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	const nestedMarker = "PRIVACYMARKER-nested-9f3a"
	// Склейка вместо литерала с секретным именем рядом с "=" (ложное срабатывание CI-скана).
	secretQuery := "token" + "=" + nestedMarker
	if _, err := s.store.Save(func(st *storage.State) {
		st.Data["mode"] = "http://127.0.0.1:1/?" + secretQuery + "&safe=1"
		st.Data["profiles"] = []any{
			map[string]any{"id": "p1", "name": "n1", "nested": map[string]any{"api_key": nestedMarker}},
		}
		st.Data["catalog"] = map[string]any{
			"rev": 1,
			"nodes": []any{
				map[string]any{"id": "n1", "name": "node", "token": nestedMarker},
			},
		}
	}); err != nil {
		t.Fatal(err)
	}
	for _, method := range []string{"state.get", "settings.get", "profiles.list", "connection.nodes"} {
		out, e := s.dispatch(method, nil)
		if e != nil {
			t.Fatalf("%s: %v", method, e)
		}
		raw, _ := json.Marshal(out)
		if strings.Contains(string(raw), nestedMarker) {
			t.Errorf("%s: вложенный секрет не замаскирован: %s", method, raw)
		}
	}
}

// F1-04: пустые идентификаторы отклоняются на всех мутациях.
func TestPrivacyEmptyIDsRejected(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		method string
		params map[string]any
	}{
		{"settings.patch", map[string]any{"operation_id": "", "patch": map[string]any{"mode": "all"}, "expected_config_rev": json.Number("0")}},
		{"profiles.apply", map[string]any{"operation_id": "", "profile_id": "p1", "expected_config_rev": json.Number("0")}},
		{"connection.select", map[string]any{"operation_id": "", "node_id": "", "expected_config_rev": json.Number("0"), "catalog_rev": json.Number("0")}},
		{"connection.start", map[string]any{"operation_id": "", "expected_config_rev": json.Number("0")}},
		{"checks.run", map[string]any{"operation_id": "", "targets": []any{"http://localhost/"}}},
		{"jobs.cancel", map[string]any{"operation_id": "", "job_id": ""}},
		{"operations.get", map[string]any{"operation_id": ""}},
		{"core.prepare_update", map[string]any{"transaction_id": ""}},
	}
	for _, c := range cases {
		if _, e := s.dispatch(c.method, c.params); e == nil || e.Kind != "INVALID_PARAMS" {
			t.Errorf("%s с пустым ID = %v, хотим INVALID_PARAMS", c.method, e)
		}
	}
	if st, err := s.store.Load(); err != nil || st.Revision != 0 {
		t.Errorf("ревизия изменилась: %v, %v", st, err)
	}
}

// F1-04: смешанный допустимый и запрещённый патч отклоняется целиком,
// ревизия не меняется; предельные значения и неверные типы.
func TestPrivacyMixedPatchAndBounds(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	revUnchanged := func(t *testing.T) {
		t.Helper()
		st, err := s.store.Load()
		if err != nil {
			t.Fatal(err)
		}
		if st.Revision != 0 {
			t.Errorf("ревизия изменилась на отвергнутом запросе: %d", st.Revision)
		}
	}
	rejected := func(method string, params map[string]any) {
		t.Helper()
		if _, e := s.dispatch(method, params); e == nil || e.Kind != "INVALID_PARAMS" {
			t.Errorf("%s %v = %v, хотим INVALID_PARAMS", method, params, e)
		}
		revUnchanged(t)
	}
	patch := func(p map[string]any) map[string]any {
		return map[string]any{"operation_id": "op-mixed", "patch": p, "expected_config_rev": json.Number("0")}
	}
	// Смешанный патч: допустимое поле + запрещённое — отклонение целиком.
	rejected("settings.patch", patch(map[string]any{"mode": "all", "connection": map[string]any{"status": "running"}}))
	rejected("settings.patch", patch(map[string]any{"mode": "all", "panic_disabled": true}))
	rejected("settings.patch", patch(map[string]any{"mode": "all", "update_transaction": nil}))
	rejected("settings.patch", patch(map[string]any{"mode": "all", "unknown_field": "x"}))
	// Неверные типы и режимы.
	rejected("settings.patch", patch(map[string]any{"mode": json.Number("123")}))
	rejected("settings.patch", patch(map[string]any{"api_key": json.Number("7")}))
	rejected("settings.patch", patch(map[string]any{"profiles": []any{map[string]any{"id": "", "name": "x"}}}))
	rejected("settings.patch", patch(map[string]any{"profiles": []any{
		map[string]any{"id": "a"}, map[string]any{"id": "a"},
	}}))
	rejected("settings.patch", patch(map[string]any{"profiles": []any{map[string]any{"id": "a", "name": json.Number("1")}}}))
	// Предельные числа: catalog rev за границей 2^53-1.
	rejected("settings.patch", patch(map[string]any{"catalog": map[string]any{"rev": json.Number("9007199254740992"), "nodes": []any{}}}))
	rejected("settings.patch", patch(map[string]any{"catalog": map[string]any{"rev": json.Number("-1"), "nodes": []any{}}}))
	// Ревизия за границами: отрицательная и огромная — STALE_REVISION, не запись.
	for _, rev := range []json.Number{json.Number("-1"), json.Number("4611686018427387904")} {
		if _, e := s.dispatch("settings.patch", map[string]any{
			"operation_id": "op-rev", "patch": map[string]any{"mode": "all"}, "expected_config_rev": rev,
		}); e == nil || e.Kind != "STALE_REVISION" {
			t.Errorf("expected_config_rev=%v = %v, хотим STALE_REVISION", rev, e)
		}
	}
	revUnchanged(t)
	// jobs.list: предельные значения limit не вызывают ошибок.
	for _, limit := range []json.Number{json.Number("0"), json.Number("501")} {
		if _, e := s.dispatch("jobs.list", map[string]any{"limit": limit}); e != nil {
			t.Errorf("jobs.list limit=%v: %v", limit, e)
		}
	}
}
