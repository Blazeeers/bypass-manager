package daemon

import (
	"encoding/json"
	"testing"

	"github.com/Blazeeers/bypass-manager/internal/protocol"
)

// F2-06: ограничения парсера каталога — состав объекта, состав узлов,
// дубликаты id; ошибочный патч отклоняется целиком без смены ревизии.
func TestCatalogParserLimits(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	patchCatalog := func(op string, catalog map[string]any) *protocol.Error {
		t.Helper()
		_, e := s.dispatch("settings.patch", map[string]any{
			"operation_id":        op,
			"patch":               map[string]any{"catalog": catalog},
			"expected_config_rev": json.Number("0"),
		})
		return e
	}
	node := func(id, name string) map[string]any {
		return map[string]any{"id": id, "name": name}
	}
	cases := []struct {
		name    string
		catalog map[string]any
	}{
		{"лишний ключ", map[string]any{"rev": json.Number("1"), "nodes": []any{}, "extra": "x"}},
		{"нет nodes", map[string]any{"rev": json.Number("1")}},
		{"nodes не список", map[string]any{"rev": json.Number("1"), "nodes": "x"}},
		{"дубликат id", map[string]any{"rev": json.Number("1"), "nodes": []any{node("a", "A"), node("a", "B")}}},
		{"пустой id", map[string]any{"rev": json.Number("1"), "nodes": []any{node("", "A")}}},
		{"id не строка", map[string]any{"rev": json.Number("1"), "nodes": []any{map[string]any{"id": json.Number("1"), "name": "A"}}}},
		{"лишний ключ узла", map[string]any{"rev": json.Number("1"), "nodes": []any{map[string]any{"id": "a", "name": "A", "extra": "x"}}}},
	}
	for _, c := range cases {
		if e := patchCatalog("op-"+c.name, c.catalog); e == nil || e.Kind != protocol.KindInvalidParams {
			t.Errorf("%s: %v, хотим INVALID_PARAMS", c.name, e)
		}
	}
	st, err := s.store.Load()
	if err != nil {
		t.Fatal(err)
	}
	if st.Revision != 0 {
		t.Errorf("ревизия изменилась на отвергнутом патче: %d", st.Revision)
	}
	// Корректный каталог принимается после серии отказов.
	if e := patchCatalog("op-ok", map[string]any{"rev": json.Number("1"), "nodes": []any{node("a", "A")}}); e != nil {
		t.Fatalf("корректный каталог: %v", e)
	}
}

// F2-06: разделение catalog_rev и expected_config_rev — устаревание каждой
// ревизии даёт свой отказ; выборка не смешивает ревизии.
func TestConnectionSelectStaleRevisionsSeparate(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, e := s.dispatch("settings.patch", map[string]any{
		"operation_id":        "op-seed",
		"patch":               map[string]any{"catalog": map[string]any{"rev": json.Number("3"), "nodes": []any{map[string]any{"id": "n1", "name": "N1"}}}},
		"expected_config_rev": json.Number("0"),
	}); e != nil {
		t.Fatal(e)
	}
	nodes, e := s.dispatch("connection.nodes", nil)
	if e != nil {
		t.Fatal(e)
	}
	configRev := revOf(t, nodes)
	// Устаревшая ревизия настроек (каталог верен) — STALE_REVISION.
	if _, e := s.dispatch("connection.select", map[string]any{
		"operation_id":        "op-stale-cfg",
		"node_id":             "n1",
		"expected_config_rev": json.Number("0"),
		"catalog_rev":         json.Number("3"),
	}); e == nil || e.Kind != protocol.KindStaleRevision {
		t.Errorf("устаревшая ревизия настроек: %v", e)
	}
	// Верные ревизии — выбор succeeds.
	out, e := s.dispatch("connection.select", map[string]any{
		"operation_id":        "op-ok",
		"node_id":             "n1",
		"expected_config_rev": json.Number(fmtRev(configRev)),
		"catalog_rev":         json.Number("3"),
	})
	if e != nil {
		t.Fatal(e)
	}
	if out["node_id"] != "n1" {
		t.Errorf("результат = %v", out)
	}
}

// F4-04: изменение только имени узла в каталоге — не переключение:
// active_node сохраняется; устаревший выбор отклоняется до действия.
func TestCatalogRenameNotSwitch(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, e := s.dispatch("settings.patch", map[string]any{
		"operation_id":        "op-seed-rename",
		"patch":               map[string]any{"catalog": map[string]any{"rev": json.Number("1"), "nodes": []any{map[string]any{"id": "n1", "name": "Old Name"}}}},
		"expected_config_rev": json.Number("0"),
	}); e != nil {
		t.Fatal(e)
	}
	nodes, e := s.dispatch("connection.nodes", nil)
	if e != nil {
		t.Fatal(e)
	}
	if _, e := s.dispatch("connection.select", map[string]any{
		"operation_id":        "op-sel-rename",
		"node_id":             "n1",
		"expected_config_rev": json.Number(fmtRev(revOf(t, nodes))),
		"catalog_rev":         json.Number("1"),
	}); e != nil {
		t.Fatal(e)
	}
	// После выбора конфигурационная ревизия выросла — перечитываем.
	nodes, e = s.dispatch("connection.nodes", nil)
	if e != nil {
		t.Fatal(e)
	}
	// Переименование узла (тот же id) при новой ревизии каталога.
	if _, e := s.dispatch("settings.patch", map[string]any{
		"operation_id":        "op-rename",
		"patch":               map[string]any{"catalog": map[string]any{"rev": json.Number("2"), "nodes": []any{map[string]any{"id": "n1", "name": "New Name"}}}},
		"expected_config_rev": json.Number(fmtRev(revOf(t, nodes))),
	}); e != nil {
		t.Fatal(e)
	}
	nodes, e = s.dispatch("connection.nodes", nil)
	if e != nil {
		t.Fatal(e)
	}
	if nodes["active_node"] != "n1" {
		t.Errorf("active_node = %v, хотим n1 (переименование — не переключение)", nodes["active_node"])
	}
	list, _ := nodes["nodes"].([]any)
	if len(list) != 1 {
		t.Fatalf("узлов = %d", len(list))
	}
	obj, _ := list[0].(map[string]any)
	if obj["name"] != "New Name" {
		t.Errorf("имя не обновлено: %v", obj["name"])
	}
	// Устаревший выбор (catalog_rev=1) отклоняется до действия.
	if _, e := s.dispatch("connection.select", map[string]any{
		"operation_id":        "op-sel-stale",
		"node_id":             "n1",
		"expected_config_rev": json.Number(fmtRev(revOf(t, nodes))),
		"catalog_rev":         json.Number("1"),
	}); e == nil || e.Kind != protocol.KindStaleRevision {
		t.Errorf("устаревший выбор = %v, хотим STALE_REVISION", e)
	}
}

// F2-06: имена узлов, похожие на правила групп N09 (b1/b10/b100), — каталог
// плоский: правила групп применяются только к маршрутам (domain/routes,
// TestN09_GroupNodeSelection); выбор узла не затрагивает групповую логику.
func TestCatalogGroupLikeNodeNames(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, e := s.dispatch("settings.patch", map[string]any{
		"operation_id": "op-seed-groups",
		"patch": map[string]any{"catalog": map[string]any{
			"rev": json.Number("1"),
			"nodes": []any{
				map[string]any{"id": "b1", "name": "b1"},
				map[string]any{"id": "b10", "name": "b10"},
				map[string]any{"id": "b100", "name": "b100"},
			},
		}},
		"expected_config_rev": json.Number("0"),
	}); e != nil {
		t.Fatal(e)
	}
	nodes, e := s.dispatch("connection.nodes", nil)
	if e != nil {
		t.Fatal(e)
	}
	if list, _ := nodes["nodes"].([]any); len(list) != 3 {
		t.Fatalf("узлов = %d, хотим 3", len(list))
	}
	configRev := revOf(t, nodes)
	for _, id := range []string{"b1", "b10", "b100"} {
		out, e := s.dispatch("connection.select", map[string]any{
			"operation_id":        "op-sel-" + id,
			"node_id":             id,
			"expected_config_rev": json.Number(fmtRev(configRev)),
			"catalog_rev":         json.Number("1"),
		})
		if e != nil {
			t.Fatalf("выбор %s: %v", id, e)
		}
		if out["node_id"] != id {
			t.Errorf("выбор %s: %v", id, out)
		}
		// После выбора ревизия настроек выросла — следующий выбор с новой ревизией.
		nodes, e = s.dispatch("connection.nodes", nil)
		if e != nil {
			t.Fatal(e)
		}
		configRev = revOf(t, nodes)
	}
}
