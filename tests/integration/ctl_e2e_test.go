//go:build integration

package integration

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/Blazeeers/bypass-manager/internal/daemon"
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

// TestCtlTransferChainQR05 — приёмка QR05 через настоящие процессы CLI:
// old → analyze → import → restart → export → clean import → restore.
// Исходный каталог профиля остаётся неизменным, семантика правил и порядка
// сохраняется, возврат новой ревизией очищает принятые данные.
func TestCtlTransferChainQR05(t *testing.T) {
	bin := buildCtl(t)
	dir1 := t.TempDir()
	srv1, err := daemon.NewServer(dir1)
	if err != nil {
		t.Fatal(err)
	}
	srv1.SetWorkerSpawn(fakeSpawn)
	if err := srv1.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(srv1.Stop)

	// «Старый» переносимый файл: кириллица и пробелы в значениях.
	fileA := filepath.Join(t.TempDir(), "old-transfer.json")
	payload := map[string]any{
		"format": 1,
		"settings": map[string]any{
			"mode": "all",
			"profiles": []any{map[string]any{
				"id": "default", "name": "Профиль Тест",
				"domains": []any{"пример.рф", "example.com"}, "path": "C:\\Program Files\\app dir",
			}},
			"catalog": map[string]any{"rev": 1, "nodes": []any{map[string]any{"id": "node-a", "name": "Узел А"}}},
		},
		"routes": map[string]any{"кириллица.рф": "proxy"},
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fileA, raw, 0600); err != nil {
		t.Fatal(err)
	}

	// analyze: валиден, отпечаток получен.
	an := runCtlQR04(t, bin, "transfer-analyze", "-data-dir", dir1, "-path", fileA)
	if an["valid"] != true {
		t.Fatalf("analyze = %v", an)
	}
	sha, _ := an["sha256"].(string)
	if sha == "" {
		t.Fatal("analyze не вернул sha256")
	}

	// import с привязкой отпечатка.
	imp := runCtlQR04(t, bin, "transfer-import", "-data-dir", dir1, "-path", fileA,
		"-expected-rev", "0", "-operation-id", "qr05-imp", "-sha256", sha)
	if fmt.Sprint(imp["config_rev"]) != "1" || imp["already"] != false {
		t.Fatalf("import = %v", imp)
	}

	// Перезапуск демона на том же каталоге: состояние сохранено.
	srv1.Stop()
	srv2, err := daemon.NewServer(dir1)
	if err != nil {
		t.Fatal(err)
	}
	srv2.SetWorkerSpawn(fakeSpawn)
	if err := srv2.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(srv2.Stop)
	state := runCtlQR04(t, bin, "state", "-data-dir", dir1)
	if fmt.Sprint(state["revision"]) != "1" {
		t.Fatalf("ревизия после перезапуска = %v", state["revision"])
	}
	stData, _ := state["data"].(map[string]any)
	if stData["mode"] != "all" {
		t.Fatalf("данные после перезапуска = %v", stData)
	}

	// export из перезапущенного демона: состояние не меняется.
	fileB := filepath.Join(t.TempDir(), "export.json")
	exp := runCtlQR04(t, bin, "transfer-export", "-data-dir", dir1, "-path", fileB,
		"-expected-rev", "1", "-operation-id", "qr05-exp")
	if fmt.Sprint(exp["config_rev"]) != "1" {
		t.Fatalf("export = %v", exp)
	}

	// Чистый профиль: импорт экспорта, затем возврат новой ревизией.
	dir2 := t.TempDir()
	srv3, err := daemon.NewServer(dir2)
	if err != nil {
		t.Fatal(err)
	}
	srv3.SetWorkerSpawn(fakeSpawn)
	if err := srv3.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(srv3.Stop)
	imp2 := runCtlQR04(t, bin, "transfer-import", "-data-dir", dir2, "-path", fileB,
		"-expected-rev", "0", "-operation-id", "qr05-imp2")
	if fmt.Sprint(imp2["config_rev"]) != "1" {
		t.Fatalf("чистый импорт = %v", imp2)
	}
	res := runCtlQR04(t, bin, "transfer-restore", "-data-dir", dir2, "-import-id", "qr05-imp2",
		"-expected-rev", "1", "-operation-id", "qr05-rest")
	if res["restored"] != true || fmt.Sprint(res["config_rev"]) != "2" {
		t.Fatalf("restore = %v", res)
	}
	state2 := runCtlQR04(t, bin, "state", "-data-dir", dir2)
	stData2, _ := state2["data"].(map[string]any)
	if stData2["mode"] != nil {
		t.Fatalf("после возврата данные не очищены: %v", stData2)
	}

	// Исходный каталог неизменен: ревизия 1, данные импорта на месте.
	state1 := runCtlQR04(t, bin, "state", "-data-dir", dir1)
	if fmt.Sprint(state1["revision"]) != "1" {
		t.Fatalf("исходный каталог изменился: %v", state1["revision"])
	}
	stData1, _ := state1["data"].(map[string]any)
	if stData1["mode"] != "all" {
		t.Fatalf("исходные данные изменены: %v", stData1)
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
