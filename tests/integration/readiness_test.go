package integration

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/Blazeeers/bypass-manager/internal/protocol"
)

// TestReadinessKindsAndValidProfileStart — DS4-01 через настоящий IPC-клиент:
// пустой профиль при готовом worker'е не создаёт ложный сеанс (BUSY + missing,
// ревизия не меняется), диагностика остаётся доступной; после настройки
// профиля (mode, профиль, каталог, узел) старт подтверждается состоянием
// running с поколением и источником наблюдения; остановка возвращает stopped.
func TestReadinessKindsAndValidProfileStart(t *testing.T) {
	_, dir := startServer(t)
	c := dial(t, dir)
	if _, perr := c.Hello("integration", "1.0", protocol.ChannelCommands, c.Token(dir)); perr != nil {
		t.Fatalf("hello: %v", perr)
	}
	health, perr := c.Call("core.health", nil)
	if perr != nil {
		t.Fatal(perr)
	}
	rd, _ := health["readiness"].(map[string]any)
	if health["status"] != "ok" || rd["api"] != true || rd["diagnostics_worker"] != true || rd["config"] != false || rd["session"] != false {
		t.Fatalf("health пустого профиля = %v", health)
	}
	if sess, _ := health["session"].(map[string]any); sess["state"] != "stopped" {
		t.Fatalf("session пустого профиля = %v", health["session"])
	}
	// Пустой профиль: старт отклоняется до эффекта.
	_, perr = c.Call("connection.start", map[string]any{"operation_id": "ds401-empty", "expected_config_rev": json.Number("0")})
	if perr == nil || perr.Kind != protocol.KindBusy {
		t.Fatalf("connection.start на пустом профиле = %v, хотим BUSY", perr)
	}
	data, _ := perr.Data.(map[string]any)
	detail, _ := data["detail"].(map[string]any)
	missing, _ := detail["missing"].([]any)
	if len(missing) < 3 {
		t.Fatalf("missing = %v", perr.Data)
	}
	snap, perr := c.Call("state.get", nil)
	if perr != nil || fmt.Sprint(snap["revision"]) != "0" {
		t.Fatalf("state.get после отказа = %v %v", snap, perr)
	}
	// Настраиваем валидный профиль публичными мутациями.
	if out, e := c.Call("settings.patch", map[string]any{
		"operation_id":        "ds401-settings",
		"expected_config_rev": json.Number("0"),
		"patch": map[string]any{
			"mode":     "all",
			"profiles": []any{map[string]any{"id": "default", "name": "Default"}},
			"catalog":  map[string]any{"rev": 1, "nodes": []any{map[string]any{"id": "node-a", "name": "Node A"}}},
		},
	}); e != nil || fmt.Sprint(out["config_rev"]) != "1" {
		t.Fatalf("settings.patch = %v %v", out, e)
	}
	if out, e := c.Call("profiles.apply", map[string]any{"operation_id": "ds401-profile", "profile_id": "default", "expected_config_rev": json.Number("1")}); e != nil || fmt.Sprint(out["config_rev"]) != "2" {
		t.Fatalf("profiles.apply = %v %v", out, e)
	}
	if out, e := c.Call("connection.select", map[string]any{"operation_id": "ds401-node", "node_id": "node-a", "expected_config_rev": json.Number("2"), "catalog_rev": json.Number("1")}); e != nil || fmt.Sprint(out["config_rev"]) != "3" {
		t.Fatalf("connection.select = %v %v", out, e)
	}
	health, perr = c.Call("core.health", nil)
	if perr != nil {
		t.Fatal(perr)
	}
	rd, _ = health["readiness"].(map[string]any)
	if rd["config"] != true || rd["session"] != false {
		t.Fatalf("health настроенного профиля без сеанса = %v", health)
	}
	// Положительный старт: running подтверждён worker'ом надзора.
	out, perr := c.Call("connection.start", map[string]any{"operation_id": "ds401-start", "expected_config_rev": json.Number("3")})
	if perr != nil {
		t.Fatalf("connection.start: %v", perr)
	}
	if out["status"] != "running" || fmt.Sprint(out["config_rev"]) != "5" || fmt.Sprint(out["generation"]) != "1" || out["observation"] != "supervisor_worker" {
		t.Fatalf("старт = %v", out)
	}
	snap, perr = c.Call("state.get", nil)
	if perr != nil {
		t.Fatal(perr)
	}
	stData, _ := snap["data"].(map[string]any)
	conn, _ := stData["connection"].(map[string]any)
	if conn["status"] != "running" || fmt.Sprint(conn["generation"]) != "1" || conn["observation"] != "supervisor_worker" {
		t.Fatalf("state.get connection = %v", conn)
	}
	health, perr = c.Call("core.health", nil)
	if perr != nil {
		t.Fatal(perr)
	}
	rd, _ = health["readiness"].(map[string]any)
	if rd["session"] != true || rd["config"] != true || rd["worker"] != true {
		t.Fatalf("health с сеансом = %v", health)
	}
	if sess, _ := health["session"].(map[string]any); sess["state"] != "running" {
		t.Fatalf("session с сеансом = %v", health["session"])
	}
	// Остановка: stopping -> stopped; поколение сохраняется.
	stop, perr := c.Call("connection.stop", map[string]any{"operation_id": "ds401-stop", "expected_config_rev": json.Number("5")})
	if perr != nil {
		t.Fatalf("connection.stop: %v", perr)
	}
	if stop["status"] != "stopped" || fmt.Sprint(stop["config_rev"]) != "7" || fmt.Sprint(stop["generation"]) != "1" {
		t.Fatalf("остановка = %v", stop)
	}
	health, perr = c.Call("core.health", nil)
	if perr != nil {
		t.Fatal(perr)
	}
	rd, _ = health["readiness"].(map[string]any)
	if rd["session"] != false || rd["config"] != true || rd["diagnostics_worker"] != true {
		t.Fatalf("health после остановки = %v", health)
	}
	if sess, _ := health["session"].(map[string]any); sess["state"] != "stopped" {
		t.Fatalf("session после остановки = %v", health["session"])
	}
}
