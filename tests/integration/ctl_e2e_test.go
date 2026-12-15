//go:build integration

package integration

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// runCtlQR04 запускает собранный бинарник CLI и возвращает разобранный JSON.
func runCtlQR04(t *testing.T, bin string, args ...string) map[string]any {
	t.Helper()
	cmd := exec.Command(bin, args...)
	out, err := cmd.Output()
	if err != nil {
		var ee *exec.ExitError
		stderr := ""
		if ok := asExitError(err, &ee); ok {
			stderr = string(ee.Stderr)
		}
		t.Fatalf("bypass-ctl %v: %v\nstderr: %s", args, err, stderr)
	}
	var res map[string]any
	if err := json.Unmarshal(out, &res); err != nil {
		t.Fatalf("bypass-ctl %v: вывод не JSON: %v\n%s", args, err, out)
	}
	return res
}

func asExitError(err error, target **exec.ExitError) bool {
	ee, ok := err.(*exec.ExitError)
	if ok {
		*target = ee
	}
	return ok
}

// TestCtlScenarioEmptyProfileToStop — QR04: сценарий от пустого профиля до
// остановки исполняется внешним процессом CLI без ручной правки JSON:
// set → apply → select → start → state → stop. Каждый шаг проверяет
// ревизию и итоговое состояние сеанса.
func TestCtlScenarioEmptyProfileToStop(t *testing.T) {
	bin := buildCtl(t)
	_, dir := startServer(t)

	// Пустой профиль: health готов, конфигурации нет, сеанс остановлен.
	status := runCtlQR04(t, bin, "status", "-data-dir", dir)
	health, _ := status["health"].(map[string]any)
	if health == nil || health["status"] != "ok" {
		t.Fatalf("status health = %v", status["health"])
	}
	rd, _ := health["readiness"].(map[string]any)
	if rd["config"] != false || rd["session"] != false {
		t.Fatalf("readiness пустого профиля = %v", rd)
	}

	// Старт на пустом профиле отклоняется (BUSY) — код 5, состояние не меняется.
	cmd := exec.Command(bin, "start", "-data-dir", dir, "-expected-rev", "0", "-operation-id", "qr04-empty-start")
	err := cmd.Run()
	ee, ok := err.(*exec.ExitError)
	if !ok || ee.ExitCode() != 5 {
		t.Fatalf("start на пустом профиле: %v (хотим код 5)", err)
	}
	state := runCtlQR04(t, bin, "state", "-data-dir", dir)
	if fmt.Sprint(state["revision"]) != "0" {
		t.Fatalf("ревизия после отказа = %v", state["revision"])
	}

	// Настройка профиля публичными мутациями через CLI.
	patchFile := filepath.Join(t.TempDir(), "patch.json")
	patch := map[string]any{
		"mode":     "all",
		"profiles": []any{map[string]any{"id": "default", "name": "Default"}},
		"catalog":  map[string]any{"rev": 1, "nodes": []any{map[string]any{"id": "node-a", "name": "Node A"}}},
	}
	raw, err := json.Marshal(patch)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(patchFile, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	out := runCtlQR04(t, bin, "set", "-data-dir", dir, "-patch-file", patchFile, "-expected-rev", "0", "-operation-id", "qr04-settings")
	if fmt.Sprint(out["config_rev"]) != "1" {
		t.Fatalf("set config_rev = %v", out)
	}
	out = runCtlQR04(t, bin, "apply", "-data-dir", dir, "-profile-id", "default", "-expected-rev", "1", "-operation-id", "qr04-apply")
	if fmt.Sprint(out["config_rev"]) != "2" {
		t.Fatalf("apply config_rev = %v", out)
	}
	out = runCtlQR04(t, bin, "select", "-data-dir", dir, "-node-id", "node-a", "-expected-rev", "2", "-catalog-rev", "1", "-operation-id", "qr04-select")
	if fmt.Sprint(out["config_rev"]) != "3" {
		t.Fatalf("select config_rev = %v", out)
	}

	// Старт: running, поколение 1, наблюдение worker'а.
	out = runCtlQR04(t, bin, "start", "-data-dir", dir, "-expected-rev", "3", "-operation-id", "qr04-start")
	if out["status"] != "running" || fmt.Sprint(out["config_rev"]) != "5" || fmt.Sprint(out["generation"]) != "1" {
		t.Fatalf("start = %v", out)
	}
	state = runCtlQR04(t, bin, "state", "-data-dir", dir)
	stData, _ := state["data"].(map[string]any)
	conn, _ := stData["connection"].(map[string]any)
	if conn["status"] != "running" || fmt.Sprint(conn["generation"]) != "1" {
		t.Fatalf("state connection = %v", conn)
	}

	// Остановка: stopped, поколение сохранено.
	out = runCtlQR04(t, bin, "stop", "-data-dir", dir, "-expected-rev", "5", "-operation-id", "qr04-stop")
	if out["status"] != "stopped" || fmt.Sprint(out["config_rev"]) != "7" || fmt.Sprint(out["generation"]) != "1" {
		t.Fatalf("stop = %v", out)
	}
	status = runCtlQR04(t, bin, "status", "-data-dir", dir)
	health, _ = status["health"].(map[string]any)
	rd, _ = health["readiness"].(map[string]any)
	if rd["session"] != false || rd["config"] != true {
		t.Fatalf("readiness после остановки = %v", rd)
	}
}

// TestCtlArgValidationQR04 — новые команды проверяют аргументы до обращения
// к демону (код 2) и не принимают секреты в аргументах.
func TestCtlArgValidationQR04(t *testing.T) {
	bin := buildCtl(t)
	tests := []struct {
		name string
		args []string
	}{
		{"state без data-dir", []string{"state"}},
		{"settings без data-dir", []string{"settings"}},
		{"set без patch-file", []string{"set", "-data-dir", "x", "-expected-rev", "1", "-operation-id", "o"}},
		{"set без expected-rev", []string{"set", "-data-dir", "x", "-patch-file", "x", "-operation-id", "o"}},
		{"apply без profile-id", []string{"apply", "-data-dir", "x", "-expected-rev", "1", "-operation-id", "o"}},
		{"select без node-id", []string{"select", "-data-dir", "x", "-expected-rev", "1", "-catalog-rev", "1", "-operation-id", "o"}},
		{"select mode вне перечня", []string{"select", "-data-dir", "x", "-node-id", "n", "-expected-rev", "1", "-catalog-rev", "1", "-operation-id", "o", "-mode", "other"}},
		{"start без expected-rev", []string{"start", "-data-dir", "x", "-operation-id", "o"}},
		{"stop без operation-id", []string{"stop", "-data-dir", "x", "-expected-rev", "1"}},
		{"restart без data-dir", []string{"restart"}},
		{"panic без operation-id", []string{"panic", "-data-dir", "x"}},
		{"events без data-dir", []string{"events"}},
		{"catalog без source", []string{"catalog", "-data-dir", "x", "-expected-rev", "1", "-operation-id", "o"}},
		{"transfer-analyze без path", []string{"transfer-analyze", "-data-dir", "x"}},
		{"transfer-export без expected-rev", []string{"transfer-export", "-data-dir", "x", "-path", "p", "-operation-id", "o"}},
		{"transfer-import без operation-id", []string{"transfer-import", "-data-dir", "x", "-path", "p", "-expected-rev", "1"}},
		{"transfer-restore без import-id", []string{"transfer-restore", "-data-dir", "x", "-expected-rev", "1", "-operation-id", "o"}},
		{"updater-status без data-dir", []string{"updater-status"}},
		{"updater-policy -set без файла", []string{"updater-policy", "-data-dir", "x", "-set"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cmd := exec.Command(bin, tt.args...)
			err := cmd.Run()
			ee, ok := err.(*exec.ExitError)
			if !ok || ee.ExitCode() != 2 {
				t.Errorf("код = %v, хотим 2 (stderr: %s)", err, string(ee.Stderr))
			}
		})
	}
}
