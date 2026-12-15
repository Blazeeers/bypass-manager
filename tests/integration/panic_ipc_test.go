package integration

import (
	"encoding/json"
	"testing"

	"github.com/Blazeeers/bypass-manager/internal/protocol"
)

// TestPanicDisableAllOverIPC — DS4-04 через настоящий IPC-клиент: результат
// panic.disable_all содержит массивы строк completed (включая "session"),
// которые не должны ложно считаться дублями ключей ответа; состояние
// подтверждается state.get, повтор безопасен.
func TestPanicDisableAllOverIPC(t *testing.T) {
	_, dir := startServer(t)
	c := dial(t, dir)
	if _, e := c.Hello("integration", "1.0", protocol.ChannelCommands, c.Token(dir)); e != nil {
		t.Fatalf("hello: %v", e)
	}
	call := func(method string, params map[string]any, rev string) map[string]any {
		t.Helper()
		if rev != "" {
			params["expected_config_rev"] = json.Number(rev)
		}
		out, e := c.Call(method, params)
		if e != nil {
			t.Fatalf("%s: %v", method, e)
		}
		return out
	}
	// Настройка валидного профиля и запуск сеанса.
	call("settings.patch", map[string]any{
		"operation_id": "p-settings",
		"patch": map[string]any{
			"mode":     "all",
			"profiles": []any{map[string]any{"id": "default", "name": "Default"}},
			"catalog":  map[string]any{"rev": 1, "nodes": []any{map[string]any{"id": "node-a", "name": "Node A"}}},
		},
	}, "0")
	call("profiles.apply", map[string]any{"operation_id": "p-profile", "profile_id": "default"}, "1")
	call("connection.select", map[string]any{"operation_id": "p-node", "node_id": "node-a", "catalog_rev": json.Number("1")}, "2")
	call("connection.start", map[string]any{"operation_id": "p-start"}, "3")
	// Обслуживание не блокирует аварийную остановку.
	call("core.prepare_update", map[string]any{"transaction_id": "p-maint"}, "")
	out := call("panic.disable_all", map[string]any{"operation_id": "p-panic"}, "")
	if out["supervisor"] != "halted" || out["session"] != "stopped" || out["panic_disabled"] != true {
		t.Fatalf("panic = %v", out)
	}
	completed, _ := out["completed"].([]any)
	got := map[string]bool{}
	for _, item := range completed {
		if s, ok := item.(string); ok {
			got[s] = true
		}
	}
	if !got["worker_supervisor"] || !got["session"] {
		t.Fatalf("completed = %v", out["completed"])
	}
	snap := call("state.get", nil, "")
	data, _ := snap["data"].(map[string]any)
	conn, _ := data["connection"].(map[string]any)
	if conn["status"] != "stopped" || conn["observation"] != "panic" || data["panic_disabled"] != true {
		t.Fatalf("state.get = %v", data)
	}
	tx, _ := data["update_transaction"].(map[string]any)
	if tx["transaction_id"] != "p-maint" || tx["status"] != "pending" {
		t.Fatalf("update_transaction = %v", data["update_transaction"])
	}
	// Повтор того же ID — исторический ответ; новый ID — остаток.
	again := call("panic.disable_all", map[string]any{"operation_id": "p-panic"}, "")
	if again["config_rev"] != out["config_rev"] {
		t.Fatalf("повтор = %v, исходный = %v", again, out)
	}
	rest := call("panic.disable_all", map[string]any{"operation_id": "p-panic-2"}, "")
	skipped, _ := rest["skipped"].([]any)
	found := false
	for _, item := range skipped {
		if item == "session" {
			found = true
		}
	}
	if !found {
		t.Fatalf("skipped = %v", rest["skipped"])
	}
}
