package storage

// Аудит A3 (J01–J03, INV-003/019): судьба цепочки журнала по operation_id
// и последней достоверной записи; срок хранения 7 суток ±1 с; подтверждённые
// цепочки (completed/failed/conflict с исходным pending); реальный pending;
// два Compact; сбой между записью и заменой; чтение прежней версией; откат
// на копии каталога; изоляция оборванного хвоста; блокировка эффектов при
// повреждении середины; метка времени записи без мутации карты вызывающей
// стороны.

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

const auditRetention = 7 * 24 * time.Hour

func auditWrite(t *testing.T, j *Journal, entries ...map[string]any) {
	t.Helper()
	for _, e := range entries {
		if err := j.Append(e); err != nil {
			t.Fatal(err)
		}
	}
}

// TestAuditJournalChainFate — судьба цепочек и сроки хранения.
func TestAuditJournalChainFate(t *testing.T) {
	dir := t.TempDir()
	j := NewJournal(dir)
	now := time.Now()
	// Часы Compact фиксированы на момент теста: классификация ±1 с не
	// зависит от длительности прогона (нагруженный раннер не сдвигает срок).
	j.nowFn = func() time.Time { return now }
	expired := now.Add(-auditRetention - time.Second).UnixNano() // вне срока
	fresh := now.Add(-auditRetention + time.Second).UnixNano()   // внутри срока
	auditWrite(t, j,
		// completed с исходным pending, вне срока: намерение удаляется, итог остаётся.
		map[string]any{"operation_id": "done-old", "status": "pending", "ts": expired},
		map[string]any{"operation_id": "done-old", "status": "completed", "ts": expired},
		// failed с исходным pending, вне срока.
		map[string]any{"operation_id": "fail-old", "status": "pending", "ts": expired},
		map[string]any{"operation_id": "fail-old", "status": "failed", "ts": expired},
		// conflict (итог jobs.cancel) с исходным pending, вне срока.
		map[string]any{"operation_id": "conf-old", "status": "pending", "ts": expired},
		map[string]any{"operation_id": "conf-old", "status": "conflict", "ts": expired},
		// Подтверждённая цепочка внутри срока сохраняется целиком.
		map[string]any{"operation_id": "done-fresh", "status": "pending", "ts": fresh},
		map[string]any{"operation_id": "done-fresh", "status": "completed", "ts": fresh},
		// Реальный pending (осиротевший) сохраняется; успех по возрасту не выводится.
		map[string]any{"operation_id": "real-pending", "status": "pending", "ts": expired},
		// Легаси без метки времени сохраняется.
		map[string]any{"operation_id": "legacy", "status": "completed"},
	)
	removed, err := j.Compact(auditRetention)
	if err != nil {
		t.Fatal(err)
	}
	if removed != 3 {
		t.Fatalf("удалено = %d, хотим 3 (намерения трёх истёкших подтверждённых цепочек)", removed)
	}
	entries, err := j.ReadLast(20)
	if err != nil {
		t.Fatal(err)
	}
	counts := map[string]int{}
	for _, e := range entries {
		id, _ := e["operation_id"].(string)
		counts[id]++
	}
	want := map[string]int{
		"done-old": 1, "fail-old": 1, "conf-old": 1, // только итоги
		"done-fresh": 2, "real-pending": 1, "legacy": 1,
	}
	for id, n := range want {
		if counts[id] != n {
			t.Errorf("%s: записей = %d, хотим %d (всего %v)", id, counts[id], n, counts)
		}
	}
	// Итоги доступны: повтор не переигрывает операцию (молчаливый повтор
	// старого эффекта невозможен).
	for id, status := range map[string]string{"done-old": "completed", "fail-old": "failed", "conf-old": "conflict"} {
		rec, err := j.FindOperation(id)
		if err != nil || rec == nil || rec["status"] != status {
			t.Errorf("%s после Compact: %v, %v (хотим %s)", id, rec, err, status)
		}
	}
	// Два Compact: второй идемпотентен.
	removed2, err := j.Compact(auditRetention)
	if err != nil || removed2 != 0 {
		t.Errorf("второй Compact: removed=%d err=%v", removed2, err)
	}
	// Чтение прежней версией: формат не менялся, свежий экземпляр читает тот же файл.
	j2 := NewJournal(dir)
	entries2, err := j2.ReadLast(20)
	if err != nil || len(entries2) != len(entries) {
		t.Errorf("чтение прежней версией: %v, %v", err, len(entries2))
	}
}

// TestAuditJournalCompactFailure — сбой между записью и заменой: старый
// журнал остаётся читаемым; повтор после восстановления удаляет намерение.
func TestAuditJournalCompactFailure(t *testing.T) {
	dir := t.TempDir()
	j := NewJournal(dir)
	expired := time.Now().Add(-auditRetention - time.Second).UnixNano()
	auditWrite(t, j,
		map[string]any{"operation_id": "op", "status": "pending", "ts": expired},
		map[string]any{"operation_id": "op", "status": "completed", "ts": expired},
	)
	// Откат проверяется на копии каталога: копия до Compact читается всегда.
	before, err := os.ReadFile(filepath.Join(dir, "operations.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	copyDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(copyDir, "operations.jsonl"), before, 0o600); err != nil {
		t.Fatal(err)
	}
	jc := NewJournal(copyDir)
	if _, err := jc.ReadLast(5); err != nil {
		t.Fatalf("копия каталога: %v", err)
	}
	// Сбой замены: ошибка, старый журнал не тронут и читаем.
	j.renameFn = func(string, string) error { return errors.New("сбой замены") }
	if _, err := j.Compact(auditRetention); err == nil {
		t.Fatal("ожидалась ошибка Compact при сбое замены")
	}
	rec, err := j.FindOperation("op")
	if err != nil || rec == nil || rec["status"] != "completed" {
		t.Fatalf("журнал после сбоя замены: %v, %v", rec, err)
	}
	// Сбой синхронизации: ошибка, старый журнал цел.
	j.renameFn = nil
	j.syncFn = func(f *os.File) error { return errors.New("сбой синхронизации") }
	if _, err := j.Compact(auditRetention); err == nil {
		t.Fatal("ожидалась ошибка Compact при сбое синхронизации")
	}
	j.syncFn = nil
	if _, err := j.ReadLast(5); err != nil {
		t.Fatalf("журнал после сбоя синхронизации: %v", err)
	}
	// Повтор после восстановления: намерение удалено, итог на месте.
	removed, err := j.Compact(auditRetention)
	if err != nil || removed != 1 {
		t.Fatalf("повтор Compact: removed=%d err=%v", removed, err)
	}
}

// TestAuditJournalTruncatedTail — чтение при оборванном хвосте даёт явный
// отказ; Compact изолирует хвост при перезаписи, исходник сохраняется до
// замены; повреждение середины блокирует чтение и Compact.
func TestAuditJournalTruncatedTail(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "operations.jsonl")
	good := `{"operation_id":"a","status":"completed","ts":1}` + "\n"
	tail := `{"operation_id":"b","sta`
	if err := os.WriteFile(path, []byte(good+tail), 0o600); err != nil {
		t.Fatal(err)
	}
	j := NewJournal(dir)
	// Чтение при оборванном хвосте — явный отказ (ненадёжная история).
	if _, err := j.ReadLast(5); err == nil {
		t.Error("оборванный хвост должен давать явный отказ чтения")
	}
	if _, err := j.FindOperation("b"); err == nil {
		t.Error("FindOperation при оборванном хвосте должен давать явный отказ")
	}
	// Сбой замены: исходник (с хвостом) сохраняется.
	j.renameFn = func(string, string) error { return errors.New("сбой замены") }
	if _, err := j.Compact(auditRetention); err == nil {
		t.Fatal("ожидалась ошибка Compact при сбое замены")
	}
	raw, _ := os.ReadFile(path)
	if string(raw) != good+tail {
		t.Errorf("исходник изменён при сбое Compact: %q", raw)
	}
	// Повторный Compact изолирует хвост при перезаписи.
	j.renameFn = nil
	if _, err := j.Compact(auditRetention); err != nil {
		t.Fatal(err)
	}
	raw, _ = os.ReadFile(path)
	if string(raw) != good {
		t.Errorf("хвост не изолирован: %q", raw)
	}
	entries, err := j.ReadLast(5)
	if err != nil || len(entries) != 1 || entries[0]["operation_id"] != "a" {
		t.Errorf("журнал после изоляции: %v, %v", entries, err)
	}
	// Повреждение середины: битая полная строка — ошибка.
	if err := os.WriteFile(path, []byte(good+"битая\n"+good), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := j.ReadLast(5); err == nil {
		t.Error("повреждение середины должно блокировать чтение")
	}
	if _, err := j.Compact(auditRetention); err == nil {
		t.Error("повреждение середины должно блокировать Compact")
	}
}

// TestAuditJournalAppendTimestamp — метка времени ставится при записи и не
// мутирует карту вызывающей стороны: повторное использование записи не
// переносит время намерения на итог (долгая операция).
func TestAuditJournalAppendTimestamp(t *testing.T) {
	dir := t.TempDir()
	j := NewJournal(dir)
	entry := map[string]any{"operation_id": "long-op", "status": "pending"}
	if err := j.Append(entry); err != nil {
		t.Fatal(err)
	}
	if _, ok := entry["ts"]; ok {
		t.Error("Append мутирует карту вызывающей стороны")
	}
	time.Sleep(5 * time.Millisecond)
	entry["status"] = "completed"
	if err := j.Append(entry); err != nil {
		t.Fatal(err)
	}
	entries, err := j.ReadLast(5)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 {
		t.Fatalf("записей = %d, хотим 2", len(entries))
	}
	i, _ := entries[0]["ts"].(float64)
	f, _ := entries[1]["ts"].(float64)
	if f <= i {
		t.Errorf("итог не получил время записи: intent=%v final=%v", i, f)
	}
}

// TestAuditStoreWriteFailure — сбой записи состояния (синхронизация, замена
// файла): ошибка явная, прежнее состояние не изменено и читаемо.
func TestAuditStoreWriteFailure(t *testing.T) {
	dir := t.TempDir()
	s := NewStore(dir)
	if _, err := s.Save(func(st *State) { st.Data["k"] = "v1" }); err != nil {
		t.Fatal(err)
	}
	s.syncFn = func(f *os.File) error { return errors.New("сбой синхронизации") }
	if _, err := s.Save(func(st *State) { st.Data["k"] = "v2" }); err == nil {
		t.Fatal("ожидалась ошибка при сбое синхронизации")
	}
	s.syncFn = nil
	s.renameFn = func(string, string) error { return errors.New("сбой замены") }
	if _, err := s.Save(func(st *State) { st.Data["k"] = "v3" }); err == nil {
		t.Fatal("ожидалась ошибка при сбое замены")
	}
	s.renameFn = nil
	st, err := s.Load()
	if err != nil {
		t.Fatal(err)
	}
	if st.Data["k"] != "v1" || st.Revision != 1 {
		t.Errorf("состояние после сбоев: %+v (хотим v1/rev1)", st)
	}
	if _, err := s.Save(func(st *State) { st.Data["k"] = "v4" }); err != nil {
		t.Fatalf("восстановление записи: %v", err)
	}
}
