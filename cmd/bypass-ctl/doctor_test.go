package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

func healthyDoctorInputs() (map[string]any, map[string]any) {
	health := map[string]any{
		"status": "ok",
		"readiness": map[string]any{
			"api": true, "storage": true, "worker": true,
			"diagnostics_worker": true, "config": true,
			"session": true, "executor": true, "http_path": true,
		},
		"session": map[string]any{
			"state": "running", "generation": 1, "observation": "supervisor_worker",
		},
		"executor":       map[string]any{"ready": true, "path": "verified"},
		"config_missing": []any{},
	}
	state := map[string]any{
		"revision": 3,
		"data":     map[string]any{"panic_disabled": false},
	}
	return health, state
}

func checkByName(t *testing.T, report map[string]any, name string) map[string]any {
	t.Helper()
	checks, _ := report["checks"].([]any)
	for _, item := range checks {
		m, ok := item.(map[string]any)
		if ok && m["name"] == name {
			return m
		}
	}
	t.Fatalf("проверка %q отсутствует в отчёте: %v", name, report["checks"])
	return nil
}

func TestDoctorHealthy(t *testing.T) {
	health, state := healthyDoctorInputs()
	report := doctorReport(health, state)
	if report["status"] != "ok" || report["read_only"] != true {
		t.Fatalf("report = %v", report)
	}
	checks, _ := report["checks"].([]any)
	if len(checks) < 7 {
		t.Fatalf("мало проверок: %v", checks)
	}
	for _, name := range []string{"daemon", "storage", "worker", "config", "session", "executor", "panic_disabled"} {
		c := checkByName(t, report, name)
		if c["status"] != "ok" {
			t.Errorf("%s = %v, хотим ok", name, c)
		}
	}
	if next, _ := report["next_action"].(string); next == "" {
		t.Error("пустой next_action")
	}
}

func TestDoctorPanicDisabledBlocked(t *testing.T) {
	health, state := healthyDoctorInputs()
	state["data"] = map[string]any{"panic_disabled": true}
	report := doctorReport(health, state)
	if report["status"] != "blocked" {
		t.Fatalf("status = %v, хотим blocked", report["status"])
	}
	if c := checkByName(t, report, "panic_disabled"); c["status"] != "bad" {
		t.Errorf("panic_disabled = %v, хотим bad", c)
	}
	next, _ := report["next_action"].(string)
	if !strings.Contains(next, "resume") || !strings.Contains(next, "не выполняется") {
		t.Errorf("next_action = %q, хотим resume и явный отказ от автоповтора", next)
	}
}

func TestDoctorWorkerUnavailable(t *testing.T) {
	health, state := healthyDoctorInputs()
	health["status"] = "degraded"
	health["readiness"].(map[string]any)["worker"] = false
	health["readiness"].(map[string]any)["diagnostics_worker"] = false
	report := doctorReport(health, state)
	if report["status"] != "degraded" {
		t.Fatalf("status = %v, хотим degraded", report["status"])
	}
	if c := checkByName(t, report, "worker"); c["status"] != "bad" {
		t.Errorf("worker = %v, хотим bad", c)
	}
	next, _ := report["next_action"].(string)
	if !strings.Contains(next, "worker") && !strings.Contains(next, "демон") {
		t.Errorf("next_action = %q, хотим про worker/демон", next)
	}
}

func TestDoctorConfigMissing(t *testing.T) {
	health, state := healthyDoctorInputs()
	health["readiness"].(map[string]any)["config"] = false
	health["config_missing"] = []any{"mode", "catalog"}
	report := doctorReport(health, state)
	if report["status"] != "degraded" {
		t.Fatalf("status = %v, хотим degraded", report["status"])
	}
	c := checkByName(t, report, "config")
	if c["status"] != "bad" || !strings.Contains(c["detail"].(string), "mode") || !strings.Contains(c["detail"].(string), "catalog") {
		t.Errorf("config check = %v", c)
	}
	next, _ := report["next_action"].(string)
	if !strings.Contains(next, "настрой") && !strings.Contains(next, "профил") {
		t.Errorf("next_action = %q, хотим про настройки/профиль", next)
	}
}

func TestDoctorSessionStates(t *testing.T) {
	for _, stateName := range []string{"degraded", "recovery", "starting"} {
		t.Run(stateName, func(t *testing.T) {
			health, state := healthyDoctorInputs()
			health["readiness"].(map[string]any)["session"] = false
			health["session"] = map[string]any{
				"state": stateName, "generation": 2, "observation": "pending", "reason": "тестовая причина",
			}
			report := doctorReport(health, state)
			if report["status"] != "degraded" {
				t.Fatalf("status = %v, хотим degraded", report["status"])
			}
			c := checkByName(t, report, "session")
			if c["status"] != "bad" || !strings.Contains(c["detail"].(string), stateName) {
				t.Errorf("session check = %v", c)
			}
			next, _ := report["next_action"].(string)
			if !strings.Contains(next, "сеанс") && !strings.Contains(next, "state") {
				t.Errorf("next_action = %q, хотим про сеанс", next)
			}
		})
	}
}

func TestDoctorExecutorUnavailable(t *testing.T) {
	health, state := healthyDoctorInputs()
	health["readiness"].(map[string]any)["http_path"] = false
	health["executor"] = map[string]any{"ready": false, "path": "unavailable", "reason": "не подтверждён путь"}
	report := doctorReport(health, state)
	if report["status"] != "degraded" {
		t.Fatalf("status = %v, хотим degraded", report["status"])
	}
	c := checkByName(t, report, "executor")
	if c["status"] != "bad" || !strings.Contains(c["detail"].(string), "unavailable") {
		t.Errorf("executor check = %v", c)
	}
	next, _ := report["next_action"].(string)
	if !strings.Contains(next, "компонент") && !strings.Contains(next, "исполнител") {
		t.Errorf("next_action = %q, хотим про компоненты/исполнитель", next)
	}
}

// M01: suspect-путь не выглядит безусловным успехом: executor и network —
// bad, статус degraded, next_action объясняет состояние пути.
func TestDoctorSuspectPathNotSuccess(t *testing.T) {
	health, state := healthyDoctorInputs()
	health["readiness"].(map[string]any)["http_path"] = false
	health["executor"] = map[string]any{"ready": true, "path": "suspect", "path_stale": false}
	report := doctorReport(health, state)
	if report["status"] != "degraded" {
		t.Fatalf("status = %v, хотим degraded (suspect — не безусловный успех)", report["status"])
	}
	if c := checkByName(t, report, "executor"); c["status"] != "bad" {
		t.Errorf("executor check = %v, хотим bad при suspect", c)
	}
	c := checkByName(t, report, "network")
	if c["status"] != "bad" || !strings.Contains(c["detail"].(string), "под вопросом") {
		t.Errorf("network check = %v, хотим bad с объяснением", c)
	}
	next, _ := report["next_action"].(string)
	if !strings.Contains(next, "путь") {
		t.Errorf("next_action = %q, хотим про путь", next)
	}
}

// M01: устаревшее измерение пути — не подтверждение: network bad, путь
// не считается отказом (отказ не подтверждён).
func TestDoctorStalePathMeasurement(t *testing.T) {
	health, state := healthyDoctorInputs()
	health["readiness"].(map[string]any)["http_path"] = false
	health["executor"] = map[string]any{"ready": true, "path": "unknown", "path_stale": true}
	report := doctorReport(health, state)
	if report["status"] != "degraded" {
		t.Fatalf("status = %v, хотим degraded", report["status"])
	}
	c := checkByName(t, report, "network")
	if c["status"] != "bad" || !strings.Contains(c["detail"].(string), "устарело") {
		t.Errorf("network check = %v, хотим bad с объяснением устаревания", c)
	}
	next, _ := report["next_action"].(string)
	if !strings.Contains(next, "устарело") {
		t.Errorf("next_action = %q, хотим про устаревание измерения", next)
	}
}

// M01: подтверждённый путь — отдельная оценка сетевого качества ok.
func TestDoctorNetworkQualityHealthy(t *testing.T) {
	health, state := healthyDoctorInputs()
	health["executor"] = map[string]any{"ready": true, "path": "verified", "path_stale": false}
	report := doctorReport(health, state)
	if report["status"] != "ok" {
		t.Fatalf("status = %v, хотим ok", report["status"])
	}
	c := checkByName(t, report, "network")
	if c["status"] != "ok" {
		t.Errorf("network check = %v, хотим ok при verified", c)
	}
}

func TestDoctorStorageBlocked(t *testing.T) {
	health, state := healthyDoctorInputs()
	health["readiness"].(map[string]any)["storage"] = false
	report := doctorReport(health, state)
	if report["status"] != "blocked" {
		t.Fatalf("status = %v, хотим blocked", report["status"])
	}
	if c := checkByName(t, report, "storage"); c["status"] != "bad" {
		t.Errorf("storage = %v, хотим bad", c)
	}
}

func TestDoctorNoSecretsInJSON(t *testing.T) {
	const secret = "SEC" + "RET-DOCTOR-TOKEN"
	health, state := healthyDoctorInputs()
	health["token"] = secret
	health["endpoint"] = "unix://" + secret
	health["raw_error"] = "raw: " + secret
	health["platform"] = map[string]any{"available": false, "reason": secret}
	state["data"] = map[string]any{
		"panic_disabled": false,
		"token":          secret,
		"endpoint":       "127.0.0.1:" + secret,
		"nodes":          []any{map[string]any{"endpoint": secret}},
	}
	raw, err := json.Marshal(doctorReport(health, state))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), secret) {
		t.Errorf("секрет попал в отчёт doctor: %s", raw)
	}
}

func TestDoctorArgsAndDaemonDown(t *testing.T) {
	for _, args := range [][]string{
		{"doctor"},
		{"doctor", "-operation-id", "x"},
	} {
		var out, errb bytes.Buffer
		if code := run(args, &out, &errb); code != exitArgs {
			t.Errorf("args=%v: код %d, хотим %d (stderr %q)", args, code, exitArgs, errb.String())
		}
	}
	var out, errb bytes.Buffer
	code := run([]string{"doctor", "-data-dir", t.TempDir()}, &out, &errb)
	if code != exitDaemonDown {
		t.Fatalf("doctor при недоступном демоне: код %d, хотим %d (stderr %q)", code, exitDaemonDown, errb.String())
	}
	if out.Len() != 0 {
		t.Errorf("машинный результат при отказе должен быть пуст: %q", out.String())
	}
}
