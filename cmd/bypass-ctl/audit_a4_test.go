package main

// Аудит A4 (INV-005/021): публичный result explain по списку полей метода;
// неизвестный метод — ID, итог и безопасное пояснение; сверка instance_id
// в doctor с неопределённостью при несовпадении; диагностика не меняет
// профиль и не вызывает Start; отсутствие IPC, остановленный сеанс и
// panic_disabled проверяются отдельно.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/client"
	"github.com/Blazeeers/bypass-manager/internal/daemon"
	"github.com/Blazeeers/bypass-manager/internal/supervisor"
)

// TestAuditExplainPublicResult — result формируется по списку полей метода;
// системные строки и вложенные произвольные объекты не копируются.
func TestAuditExplainPublicResult(t *testing.T) {
	const secret = "SEC" + "RET-A4-NESTED-MARKER"
	out := explainOperation(map[string]any{
		"operation_id": "op-a4", "method": "connection.start", "status": "failed",
		"result": map[string]any{
			"operation_id": "op-a4", "status": "degraded", "config_rev": 5,
			"reason_code": "WORKER_RESTART_FAILED", "reason": "не удалось перезапустить worker",
			"raw_error": "spawn failed: " + secret,
			"nested":    map[string]any{"detail": secret, "deep": map[string]any{"token": secret}},
		},
	})
	res, _ := out["result"].(map[string]any)
	for _, f := range []string{"operation_id", "status", "config_rev", "reason_code", "reason"} {
		if _, ok := res[f]; !ok {
			t.Errorf("result: поле %s отсутствует: %v", f, out["result"])
		}
	}
	if _, has := res["raw_error"]; has {
		t.Errorf("raw_error скопирован: %v", out["result"])
	}
	if _, has := res["nested"]; has {
		t.Errorf("nested скопирован: %v", out["result"])
	}
	raw, err := json.Marshal(out)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), secret) {
		t.Errorf("маркер попал в вывод: %s", raw)
	}
	// Неизвестный метод: ID, итог и безопасное пояснение, без result.
	unknown := explainOperation(map[string]any{
		"operation_id": "op-x", "method": "unknown.method", "status": "failed",
		"result": map[string]any{"raw_error": secret, "anything": map[string]any{"k": secret}},
	})
	if _, has := unknown["result"]; has {
		t.Errorf("result неизвестного метода скопирован: %v", unknown)
	}
	if unknown["operation_id"] != "op-x" || unknown["status"] != "failed" {
		t.Errorf("ID/итог неизвестного метода: %v", unknown)
	}
	if exp, _ := unknown["explanation"].(string); exp == "" {
		t.Error("пустое пояснение неизвестного метода")
	}
	raw, _ = json.Marshal(unknown)
	if strings.Contains(string(raw), secret) {
		t.Errorf("маркер в выводе неизвестного метода: %s", raw)
	}
}

// TestAuditDoctorInstanceMismatch — сверка instance_id: несовпадение —
// неопределённость; совпадение — обычный отчёт без instance-проверки.
func TestAuditDoctorInstanceMismatch(t *testing.T) {
	health, state := healthyDoctorInputs()
	health["instance_id"] = "inst-1"
	state["instance_id"] = "inst-2"
	report := doctorReport(health, state)
	if report["status"] != "degraded" {
		t.Errorf("status = %v, хотим degraded (неопределённость)", report["status"])
	}
	c := checkByName(t, report, "instance")
	if c["status"] != "bad" {
		t.Errorf("instance check = %v", c)
	}
	if next, _ := report["next_action"].(string); !strings.Contains(next, "повторите doctor") {
		t.Errorf("next_action = %q", next)
	}
	health["instance_id"] = "inst-1"
	state["instance_id"] = "inst-1"
	report = doctorReport(health, state)
	if report["status"] != "ok" {
		t.Errorf("status при совпадении = %v, хотим ok", report["status"])
	}
	for _, item := range report["checks"].([]any) {
		m, _ := item.(map[string]any)
		if m["name"] == "instance" {
			t.Error("instance check при совпадении instance_id")
		}
	}
}

// TestAuditDoctorSeparateCases — отсутствие IPC, остановленный сеанс и
// panic_disabled проверяются отдельно.
func TestAuditDoctorSeparateCases(t *testing.T) {
	// Отсутствие IPC: явный код, пустой машинный результат.
	var out, errb bytes.Buffer
	if code := run([]string{"doctor", "-data-dir", t.TempDir()}, &out, &errb); code != exitDaemonDown {
		t.Errorf("код без IPC = %d, хотим %d", code, exitDaemonDown)
	}
	if out.Len() != 0 {
		t.Errorf("машинный результат без IPC: %q", out.String())
	}
	// Остановленный сеанс: ok.
	health, state := healthyDoctorInputs()
	health["session"] = map[string]any{"state": "stopped", "generation": 0, "observation": "client_stop"}
	report := doctorReport(health, state)
	if report["status"] != "ok" {
		t.Errorf("status при stopped = %v, хотим ok", report["status"])
	}
	if c := checkByName(t, report, "session"); c["status"] != "ok" {
		t.Errorf("session check = %v", c)
	}
	// panic_disabled: blocked; остальные проверки не затронуты.
	health2, state2 := healthyDoctorInputs()
	state2["data"] = map[string]any{"panic_disabled": true}
	report2 := doctorReport(health2, state2)
	if report2["status"] != "blocked" {
		t.Errorf("status при panic_disabled = %v, хотим blocked", report2["status"])
	}
	if c := checkByName(t, report2, "daemon"); c["status"] != "ok" {
		t.Errorf("daemon check при panic_disabled = %v", c)
	}
}

// auditCtlHandle — worker с мгновенной готовностью (шов SetWorkerSpawn).
type auditCtlHandle struct {
	ready    chan struct{}
	done     chan error
	killOnce sync.Once
}

func (h *auditCtlHandle) Ready() <-chan struct{} { return h.ready }
func (h *auditCtlHandle) Wait() error            { return <-h.done }
func (h *auditCtlHandle) Kill() error {
	h.killOnce.Do(func() { close(h.done) })
	return nil
}

// TestAuditDoctorReadOnly — диагностика не меняет профиль и не вызывает
// Start: ревизия состояния и счётчик запусков worker неизменны.
func TestAuditDoctorReadOnly(t *testing.T) {
	dir := t.TempDir()
	var spawns atomic.Int32
	s, err := daemon.NewServer(dir)
	if err != nil {
		t.Fatal(err)
	}
	s.SetWorkerSpawn(func(ctx context.Context) (supervisor.Handle, error) {
		spawns.Add(1)
		h := &auditCtlHandle{ready: make(chan struct{}), done: make(chan error, 1)}
		close(h.ready)
		return h, nil
	})
	if err := s.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Stop)
	c, err := client.Dial(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(5 * time.Second))
	if _, e := c.Hello("audit", "1", "commands", c.Token(dir)); e != nil {
		t.Fatal(e)
	}
	time.Sleep(200 * time.Millisecond) // надзор стабилен
	revBefore, e := c.Call("state.get", nil)
	if e != nil {
		t.Fatal(e)
	}
	spawnBefore := spawns.Load()
	var out, errb bytes.Buffer
	if code := run([]string{"doctor", "-data-dir", dir}, &out, &errb); code != exitOK {
		t.Fatalf("doctor: код %d (stderr %q)", code, errb.String())
	}
	var report map[string]any
	if err := json.Unmarshal(out.Bytes(), &report); err != nil {
		t.Fatal(err)
	}
	if report["read_only"] != true {
		t.Errorf("read_only = %v", report["read_only"])
	}
	revAfter, e := c.Call("state.get", nil)
	if e != nil {
		t.Fatal(e)
	}
	if fmt.Sprint(revBefore["revision"]) != fmt.Sprint(revAfter["revision"]) {
		t.Errorf("диагностика изменила профиль: revision %v -> %v", revBefore["revision"], revAfter["revision"])
	}
	if spawns.Load() != spawnBefore {
		t.Errorf("диагностика вызвала Start: spawn %d -> %d", spawnBefore, spawns.Load())
	}
}
