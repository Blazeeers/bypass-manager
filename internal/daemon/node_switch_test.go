package daemon

import (
	"encoding/json"
	"testing"
)

func nodeState(t *testing.T, s *Server) (active, applied, pending any) {
	t.Helper()
	st, err := s.store.Load()
	if err != nil {
		t.Fatal(err)
	}
	return st.Data["active_node"], st.Data["applied_node"], st.Data["pending_node"]
}

// TestNodeSwitchDeferredWhileRunning — DS2-03: выбор узла во время активного
// сеанса не подменяет применённый узел; он виден как pending_node/active_node,
// а applied_node остаётся прежним до перезапуска (нового поколения worker).
func TestNodeSwitchDeferredWhileRunning(t *testing.T) {
	s, _ := startDaemonWithFakeWorker(t)
	rev := seedValidProfile(t, s) // active_node=node-a, rev=3
	out, e := s.dispatch("settings.patch", map[string]any{
		"operation_id": "ns-catalog2",
		"patch": map[string]any{"catalog": map[string]any{"rev": json.Number("2"), "nodes": []any{
			map[string]any{"id": "node-a", "name": "Node A"}, map[string]any{"id": "node-b", "name": "Node B"},
		}}},
		"expected_config_rev": json.Number(fmtRev(rev)),
	})
	if e != nil {
		t.Fatalf("catalog2: %v", e)
	}
	rev = revOf(t, out)
	start, e := s.dispatch("connection.start", map[string]any{"operation_id": "ns-start", "expected_config_rev": json.Number(fmtRev(rev))})
	if e != nil {
		t.Fatalf("start: %v", e)
	}
	rev = revOf(t, start)
	if active, applied, pending := nodeState(t, s); active != "node-a" || applied != "node-a" || pending != nil {
		t.Fatalf("после старта: active=%v applied=%v pending=%v", active, applied, pending)
	}
	// Выбор node-b при активном сеансе: откладывается.
	sel, e := s.dispatch("connection.select", map[string]any{
		"operation_id": "ns-select-b", "node_id": "node-b", "expected_config_rev": json.Number(fmtRev(rev)), "catalog_rev": json.Number("2"),
	})
	if e != nil {
		t.Fatalf("select node-b: %v", e)
	}
	if sel["deferred"] != true || sel["node_id"] != "node-b" || sel["applied_node"] != "node-a" || sel["pending_node"] != "node-b" || sel["previous_node"] != "node-a" {
		t.Fatalf("deferred select = %v", sel)
	}
	rev = revOf(t, sel)
	if active, applied, pending := nodeState(t, s); active != "node-b" || applied != "node-a" || pending != "node-b" {
		t.Fatalf("после deferred: active=%v applied=%v pending=%v", active, applied, pending)
	}
	// Клиент видит расхождение через state.get.
	snap, e := s.dispatch("state.get", nil)
	if e != nil {
		t.Fatal(e)
	}
	data, _ := snap["data"].(map[string]any)
	if data["active_node"] != "node-b" || data["applied_node"] != "node-a" || data["pending_node"] != "node-b" {
		t.Fatalf("state.get: active=%v applied=%v pending=%v", data["active_node"], data["applied_node"], data["pending_node"])
	}
	// Перезапуск применяет выбранный узел к новому поколению.
	restart, e := s.dispatch("connection.restart", map[string]any{"operation_id": "ns-restart", "expected_config_rev": json.Number(fmtRev(rev))})
	if e != nil {
		t.Fatalf("restart: %v", e)
	}
	if intFromValue(restart["generation"]) != 2 {
		t.Errorf("generation = %v, хотим 2", restart["generation"])
	}
	if active, applied, pending := nodeState(t, s); active != "node-b" || applied != "node-b" || pending != nil {
		t.Fatalf("после restart: active=%v applied=%v pending=%v", active, applied, pending)
	}
}

// TestNodeSwitchPendingGoneBeforeRestart — DS2-03: если отложенный узел
// исчез из каталога до перезапуска, он не применяется; выбор откатывается к
// applied_node без расхождения между active_node и применённым узлом.
func TestNodeSwitchPendingGoneBeforeRestart(t *testing.T) {
	s, _ := startDaemonWithFakeWorker(t)
	rev := seedValidProfile(t, s)
	out, e := s.dispatch("settings.patch", map[string]any{
		"operation_id": "ng-catalog2",
		"patch": map[string]any{"catalog": map[string]any{"rev": json.Number("2"), "nodes": []any{
			map[string]any{"id": "node-a", "name": "Node A"}, map[string]any{"id": "node-b", "name": "Node B"},
		}}},
		"expected_config_rev": json.Number(fmtRev(rev)),
	})
	if e != nil {
		t.Fatalf("catalog2: %v", e)
	}
	rev = revOf(t, out)
	start, e := s.dispatch("connection.start", map[string]any{"operation_id": "ng-start", "expected_config_rev": json.Number(fmtRev(rev))})
	if e != nil {
		t.Fatalf("start: %v", e)
	}
	rev = revOf(t, start)
	sel, e := s.dispatch("connection.select", map[string]any{
		"operation_id": "ng-select-b", "node_id": "node-b", "expected_config_rev": json.Number(fmtRev(rev)), "catalog_rev": json.Number("2"),
	})
	if e != nil {
		t.Fatalf("select node-b: %v", e)
	}
	rev = revOf(t, sel)
	// Каталог обновлён без node-b, пока сеанс ещё работает на node-a.
	out, e = s.dispatch("settings.patch", map[string]any{
		"operation_id": "ng-catalog3",
		"patch": map[string]any{"catalog": map[string]any{"rev": json.Number("3"), "nodes": []any{
			map[string]any{"id": "node-a", "name": "Node A"}, map[string]any{"id": "node-c", "name": "Node C"},
		}}},
		"expected_config_rev": json.Number(fmtRev(rev)),
	})
	if e != nil {
		t.Fatalf("catalog3: %v", e)
	}
	rev = revOf(t, out)
	if _, e := s.dispatch("connection.restart", map[string]any{"operation_id": "ng-restart", "expected_config_rev": json.Number(fmtRev(rev))}); e != nil {
		t.Fatalf("restart: %v", e)
	}
	if active, applied, pending := nodeState(t, s); active != "node-a" || applied != "node-a" || pending != nil {
		t.Fatalf("после исчезновения узла: active=%v applied=%v pending=%v", active, applied, pending)
	}
	snap, e := s.dispatch("state.get", nil)
	if e != nil {
		t.Fatal(e)
	}
	data, _ := snap["data"].(map[string]any)
	if data["active_node"] != "node-a" || data["applied_node"] != "node-a" {
		t.Errorf("state.get: active=%v applied=%v", data["active_node"], data["applied_node"])
	}
}
