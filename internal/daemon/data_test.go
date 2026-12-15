package daemon

import (
	"encoding/json"
	"strconv"
	"testing"

	"github.com/Blazeeers/bypass-manager/internal/protocol"
)

func seedProfiles(t *testing.T, s *Server) {
	t.Helper()
	if _, e := s.dispatch("settings.patch", map[string]any{
		"operation_id": "op-seed-profiles",
		"patch": map[string]any{
			"mode":     "all",
			"profiles": []any{map[string]any{"id": "main", "name": "Main"}},
			"catalog":  map[string]any{"rev": json.Number("1"), "nodes": []any{map[string]any{"id": "node-a", "name": "Node A"}}},
		},
		"expected_config_rev": json.Number("0"),
	}); e != nil {
		t.Fatal(e)
	}
}

// TestProfilesListApply — profiles.list/apply (Q4-G03): список, выбор с
// ревизией, STALE_REVISION, неизвестный профиль, повтор без дубля.
func TestProfilesListApply(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	// Пустой список до засева.
	out, e := s.dispatch("profiles.list", map[string]any{})
	if e != nil {
		t.Fatal(e)
	}
	if list, _ := out["profiles"].([]any); len(list) != 0 {
		t.Errorf("profiles = %v, хотим пусто", out["profiles"])
	}
	seedProfiles(t, s)
	out, e = s.dispatch("profiles.list", map[string]any{})
	if e != nil {
		t.Fatal(e)
	}
	list, _ := out["profiles"].([]any)
	if len(list) != 1 {
		t.Fatalf("profiles = %v", out["profiles"])
	}
	configRev := revOf(t, out)

	// Выбор профиля с верной ревизией.
	out, e = s.dispatch("profiles.apply", map[string]any{
		"operation_id":        "op-apply-1",
		"profile_id":          "main",
		"expected_config_rev": json.Number(fmtInt(configRev)),
	})
	if e != nil {
		t.Fatal(e)
	}
	if out["profile_id"] != "main" {
		t.Errorf("результат = %v", out)
	}
	out, _ = s.dispatch("profiles.list", map[string]any{})
	if out["active_profile"] != "main" {
		t.Errorf("active_profile = %v", out["active_profile"])
	}

	// Устаревшая ревизия.
	if _, e := s.dispatch("profiles.apply", map[string]any{
		"operation_id":        "op-apply-2",
		"profile_id":          "main",
		"expected_config_rev": json.Number("0"),
	}); e == nil || e.Kind != protocol.KindStaleRevision {
		t.Errorf("ожидался STALE_REVISION: %v", e)
	}

	// Неизвестный профиль.
	if _, e := s.dispatch("profiles.apply", map[string]any{
		"operation_id":        "op-apply-3",
		"profile_id":          "ghost",
		"expected_config_rev": json.Number(fmtInt(revOf(t, out))),
	}); e == nil || e.Kind != protocol.KindInvalidParams {
		t.Errorf("ожидался INVALID_PARAMS: %v", e)
	}

	// Повтор с тем же ключом: тот же результат, без повторного эффекта.
	out2, e := s.dispatch("profiles.apply", map[string]any{
		"operation_id":        "op-apply-1",
		"profile_id":          "main",
		"expected_config_rev": json.Number(fmtInt(configRev)),
	})
	if e != nil {
		t.Fatal(e)
	}
	if revOf(t, out2) != revOf(t, out) {
		t.Errorf("повтор: %v vs %v", out2, out)
	}
}

// TestConnectionNodesSelect — connection.nodes/select (Q4-G04): каталог,
// ревизии, неизвестный узел, повтор.
func TestConnectionNodesSelect(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	// Пустой каталог.
	out, e := s.dispatch("connection.nodes", map[string]any{})
	if e != nil {
		t.Fatal(e)
	}
	if nodes, _ := out["nodes"].([]any); len(nodes) != 0 || out["catalog_rev"] != 0 {
		t.Errorf("каталог = %v", out)
	}
	// Засев каталога через settings.patch.
	if _, e := s.dispatch("settings.patch", map[string]any{
		"operation_id": "op-seed-catalog",
		"patch": map[string]any{"catalog": map[string]any{
			"rev":   json.Number("3"),
			"nodes": []any{map[string]any{"id": "node-1", "name": "Node 1"}},
		}},
		"expected_config_rev": json.Number("0"),
	}); e != nil {
		t.Fatal(e)
	}
	out, e = s.dispatch("connection.nodes", map[string]any{})
	if e != nil {
		t.Fatal(e)
	}
	nodes, _ := out["nodes"].([]any)
	if len(nodes) != 1 || out["catalog_rev"] != 3 {
		t.Fatalf("каталог = %v", out)
	}
	configRev := revOf(t, out)

	// Выбор узла: верные ревизии.
	selectOut, e := s.dispatch("connection.select", map[string]any{
		"operation_id":        "op-select-1",
		"node_id":             "node-1",
		"expected_config_rev": json.Number(fmtInt(configRev)),
		"catalog_rev":         json.Number("3"),
	})
	if e != nil {
		t.Fatal(e)
	}
	if selectOut["node_id"] != "node-1" {
		t.Errorf("результат = %v", selectOut)
	}
	out, _ = s.dispatch("connection.nodes", map[string]any{})
	if out["active_node"] != "node-1" {
		t.Errorf("active_node = %v", out["active_node"])
	}

	// Неизвестный узел: INVALID_REQUEST.
	if _, e := s.dispatch("connection.select", map[string]any{
		"operation_id":        "op-select-2",
		"node_id":             "ghost",
		"expected_config_rev": json.Number(fmtInt(revOf(t, out))),
		"catalog_rev":         json.Number("3"),
	}); e == nil || e.Kind != protocol.KindInvalidRequest {
		t.Errorf("ожидался INVALID_REQUEST: %v", e)
	}

	// Устаревшая ревизия каталога.
	if _, e := s.dispatch("connection.select", map[string]any{
		"operation_id":        "op-select-3",
		"node_id":             "node-1",
		"expected_config_rev": json.Number(fmtInt(revOf(t, out))),
		"catalog_rev":         json.Number("2"),
	}); e == nil || e.Kind != protocol.KindStaleRevision {
		t.Errorf("ожидался STALE_REVISION: %v", e)
	}

	// Повтор op-select-1: тот же результат.
	out2, e := s.dispatch("connection.select", map[string]any{
		"operation_id":        "op-select-1",
		"node_id":             "node-1",
		"expected_config_rev": json.Number(fmtInt(configRev)),
		"catalog_rev":         json.Number("3"),
	})
	if e != nil {
		t.Fatal(e)
	}
	if out2["node_id"] != "node-1" || revOf(t, out2) != revOf(t, selectOut) {
		t.Errorf("повтор: %v vs %v", out2, selectOut)
	}
}

func fmtInt(n int) string {
	return strconv.Itoa(n)
}
