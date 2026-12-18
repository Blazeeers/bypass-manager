package daemon

import (
	"context"
	"fmt"
	"testing"
	"time"
)

// F1-03: восьмая и девятая заявки одного класса; повтор после BUSY без
// ложного OUTCOME_UNKNOWN; отказ очереди не оставляет намерения в журнале.
func TestChecksRunBusyRetryAfterQueueFrees(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	gate := make(chan struct{})
	s.SetChecksRun(func(ctx context.Context, id string, task map[string]any) (map[string]any, error) {
		<-gate
		return nil, nil
	})
	// Лимит класса checks = 8: первые восемь принимаются, девятая — BUSY.
	for i := range 8 {
		params := map[string]any{"operation_id": fmt.Sprintf("op-fill-%d", i), "targets": []any{"http://localhost/"}}
		if _, e := s.dispatch("checks.run", params); e != nil {
			t.Fatalf("заявка %d: %v", i, e)
		}
	}
	ninth := map[string]any{"operation_id": "op-ninth", "targets": []any{"http://localhost/"}}
	if _, e := s.dispatch("checks.run", ninth); e == nil || e.Kind != "BUSY" {
		t.Fatalf("девятая заявка = %v, хотим BUSY", e)
	}
	// Повтор с тем же ключом при занятой очереди: BUSY, не OUTCOME_UNKNOWN.
	if _, e := s.dispatch("checks.run", ninth); e == nil || e.Kind != "BUSY" {
		t.Fatalf("повтор при занятой очереди = %v, хотим BUSY", e)
	}
	if rec, err := s.journal.FindOperation("op-ninth"); err != nil || rec != nil {
		t.Errorf("отказ очереди оставил намерение: %v, %v", rec, err)
	}
	// Очередь освобождена: повтор с тем же ключом принимается.
	close(gate)
	deadline := time.Now().Add(3 * time.Second)
	var accepted bool
	for time.Now().Before(deadline) {
		if _, e := s.dispatch("checks.run", ninth); e == nil {
			accepted = true
			break
		}
		time.Sleep(time.Millisecond)
	}
	if !accepted {
		t.Fatal("повтор после освобождения очереди не принят")
	}
	rec, err := s.journal.FindOperation("op-ninth")
	if err != nil || rec == nil {
		t.Fatalf("итог не записан: %v, %v", rec, err)
	}
	if rec["status"] != "completed" {
		t.Errorf("статус = %v, хотим completed (вечного pending нет)", rec["status"])
	}
}

// F1-03: перезапуск демона во время работы — старый job_id не даёт чужого
// результата; журнал хранит итог операции; очистка по сроку хранения.
func TestChecksRunRestartOldJobID(t *testing.T) {
	dir := t.TempDir()
	s1, err := NewServer(dir)
	if err != nil {
		t.Fatal(err)
	}
	gate := make(chan struct{})
	s1.SetChecksRun(func(ctx context.Context, id string, task map[string]any) (map[string]any, error) {
		<-gate
		return nil, nil
	})
	out, e := s1.dispatch("checks.run", map[string]any{"operation_id": "op-before", "targets": []any{"http://localhost/"}})
	if e != nil {
		t.Fatal(e)
	}
	oldJobID, _ := out["job_id"].(string)
	if oldJobID == "" {
		t.Fatal("job_id пуст")
	}
	close(gate)
	// Перезапуск: новый экземпляр в том же каталоге.
	s2, err := NewServer(dir)
	if err != nil {
		t.Fatal(err)
	}
	// Старый job_id неизвестен новому экземпляру — чужого результата нет.
	if _, e := s2.dispatch("jobs.get", map[string]any{"job_id": oldJobID}); e == nil {
		t.Error("старый job_id принят новым экземпляром")
	} else if e.Kind != "INVALID_PARAMS" {
		t.Errorf("старый job_id = %v, хотим INVALID_PARAMS", e)
	}
	// Итог операции прежнего экземпляра виден по operation_id.
	rec, e := s2.dispatch("operations.get", map[string]any{"operation_id": "op-before"})
	if e != nil {
		t.Fatal(e)
	}
	if rec["status"] != "completed" {
		t.Errorf("operations.get status = %v, хотим completed", rec["status"])
	}
	// Очистка журнала по сроку хранения (A3): известный финал сохраняется до
	// утверждения политики идемпотентности; намерение без итога сохраняется;
	// у истёкшей подтверждённой цепочки удаляется намерение, итог остаётся.
	older := time.Now().Add(-8 * 24 * time.Hour).UnixNano()
	if err := s2.journal.Append(map[string]any{"operation_id": "op-old", "method": "settings.patch", "status": "completed", "ts": older}); err != nil {
		t.Fatal(err)
	}
	if err := s2.journal.Append(map[string]any{"operation_id": "op-pending", "method": "settings.patch", "status": "pending"}); err != nil {
		t.Fatal(err)
	}
	if err := s2.journal.Append(map[string]any{"operation_id": "op-chain", "method": "settings.patch", "status": "pending", "ts": older}); err != nil {
		t.Fatal(err)
	}
	if err := s2.journal.Append(map[string]any{"operation_id": "op-chain", "method": "settings.patch", "status": "completed", "ts": older}); err != nil {
		t.Fatal(err)
	}
	if _, err := s2.journal.Compact(journalRetention); err != nil {
		t.Fatal(err)
	}
	if rec, err := s2.journal.FindOperation("op-old"); err != nil || rec == nil {
		t.Errorf("известный финал удалён: %v, %v", rec, err)
	}
	if rec, err := s2.journal.FindOperation("op-pending"); err != nil || rec == nil {
		t.Errorf("намерение без итога удалено: %v, %v", rec, err)
	}
	if rec, err := s2.journal.FindOperation("op-chain"); err != nil || rec == nil || rec["status"] != "completed" {
		t.Errorf("итог истёкшей цепочки: %v, %v (хотим completed)", rec, err)
	}
	entries, err := s2.journal.ReadLast(10)
	if err != nil {
		t.Fatal(err)
	}
	chainRecords := 0
	for _, e := range entries {
		if id, _ := e["operation_id"].(string); id == "op-chain" {
			chainRecords++
		}
	}
	if chainRecords != 1 {
		t.Errorf("op-chain: записей = %d, хотим 1 (только итог)", chainRecords)
	}
}
