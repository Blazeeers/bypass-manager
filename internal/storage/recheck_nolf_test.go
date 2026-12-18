package storage

// TestRecheckNoLF — J02: валидный JSON последней записи без завершающего
// перевода строки. Compact не переписывает файл, следующий Append склеивал
// два объекта в одну строку, и FindOperation переставал читать журнал.
// Разделитель обеспечивается до новой записи под синхронизацией журнала,
// включая прямой Append без Compact; невалидный хвост изолируется с
// сохранением исходных байтов отдельно; при ошибке запись не подтверждается.

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeJournalRaw(t *testing.T, dir, content string) string {
	t.Helper()
	path := filepath.Join(dir, "operations.jsonl")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func findStatus(t *testing.T, j *Journal, id string) string {
	t.Helper()
	rec, err := j.FindOperation(id)
	if err != nil {
		t.Fatalf("FindOperation(%s): %v", id, err)
	}
	if rec == nil {
		t.Fatalf("FindOperation(%s): запись не найдена", id)
	}
	status, _ := rec["status"].(string)
	return status
}

// TestRecheckNoLFValidTail — валидный хвост без LF: Compact и прямой Append;
// оба ID читаются после повторного открытия журнала.
func TestRecheckNoLFValidTail(t *testing.T) {
	const raw = `{"operation_id":"first","status":"completed"}`
	for _, withCompact := range []bool{true, false} {
		name := "без Compact"
		if withCompact {
			name = "с Compact"
		}
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			writeJournalRaw(t, dir, raw)
			j := NewJournal(dir)
			if withCompact {
				if _, err := j.Compact(time.Hour); err != nil {
					t.Fatalf("Compact: %v", err)
				}
			}
			if err := j.Append(map[string]any{"operation_id": "next", "status": "pending"}); err != nil {
				t.Fatalf("Append: %v", err)
			}
			// Повторное открытие журнала.
			j2 := NewJournal(dir)
			if st := findStatus(t, j2, "first"); st != "completed" {
				t.Errorf("first = %q, хотим completed", st)
			}
			if st := findStatus(t, j2, "next"); st != "pending" {
				t.Errorf("next = %q, хотим pending", st)
			}
		})
	}
}

// TestRecheckNoLFBrokenTail — обрыв JSON в хвосте (последняя строка без LF
// невалидна): исходные байты сохраняются отдельно до восстановления, оба
// ID сохраняются; при ошибке восстановления запись не подтверждается.
func TestRecheckNoLFBrokenTail(t *testing.T) {
	dir := t.TempDir()
	const raw = `{"operation_id":"first","status":"completed"}` + "\n" + `{"operation_id":"bad"`
	writeJournalRaw(t, dir, raw)
	j := NewJournal(dir)
	if err := j.Append(map[string]any{"operation_id": "next", "status": "pending"}); err != nil {
		t.Fatalf("Append: %v", err)
	}
	// Исходные байты сохранены отдельно.
	matches, err := filepath.Glob(filepath.Join(dir, "operations.jsonl.corrupt-*"))
	if err != nil || len(matches) == 0 {
		t.Fatalf("резервная копия исходных байтов не создана: %v", err)
	}
	backup, err := os.ReadFile(matches[0])
	if err != nil || string(backup) != raw {
		t.Errorf("резервная копия ≠ исходных байтов: %q, %v", string(backup), err)
	}
	j2 := NewJournal(dir)
	if st := findStatus(t, j2, "first"); st != "completed" {
		t.Errorf("first = %q, хотим completed", st)
	}
	if st := findStatus(t, j2, "next"); st != "pending" {
		t.Errorf("next = %q, хотим pending", st)
	}
}

// TestRecheckNoLFSyncFailure — ошибка восстановления (sync/rename): запись
// не подтверждается, исходный журнал и резервная копия целы.
func TestRecheckNoLFSyncFailure(t *testing.T) {
	dir := t.TempDir()
	const raw = `{"operation_id":"first","status":"completed"}` + "\n" + `{"operation_id":"bad"`
	writeJournalRaw(t, dir, raw)
	j := NewJournal(dir)
	j.syncFn = func(f *os.File) error { return errors.New("сбой синхронизации") }
	if err := j.Append(map[string]any{"operation_id": "next", "status": "pending"}); err == nil {
		t.Fatal("Append при сбое восстановления = nil, хотим ошибку (запись не подтверждена)")
	}
	j.syncFn = nil
	j.renameFn = func(string, string) error { return errors.New("сбой замены") }
	if err := j.Append(map[string]any{"operation_id": "next", "status": "pending"}); err == nil {
		t.Fatal("Append при сбое замены = nil, хотим ошибку (запись не подтверждена)")
	}
	j.renameFn = nil
	// Восстановление после снятия шва.
	if err := j.Append(map[string]any{"operation_id": "next", "status": "pending"}); err != nil {
		t.Fatalf("Append после восстановления: %v", err)
	}
	j2 := NewJournal(dir)
	if st := findStatus(t, j2, "first"); st != "completed" {
		t.Errorf("first = %q, хотим completed", st)
	}
	if st := findStatus(t, j2, "next"); st != "pending" {
		t.Errorf("next = %q, хотим pending", st)
	}
}

// TestRecheckNoLFMidCorruption — повреждение середины журнала с завершающим
// LF: Append не склеивает (новая запись отдельной строкой); явный отказ при
// повреждении даёт путь чтения — эффекты с ненадёжной историей блокируются.
func TestRecheckNoLFMidCorruption(t *testing.T) {
	dir := t.TempDir()
	const raw = `{"operation_id":"bad"` + "\n" + `{"operation_id":"next","status":"pending"}` + "\n"
	path := writeJournalRaw(t, dir, raw)
	j := NewJournal(dir)
	if err := j.Append(map[string]any{"operation_id": "third", "status": "pending"}); err != nil {
		t.Fatalf("Append при повреждении середины (хвост с LF): %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	// Новая запись на отдельной строке (не склеена с повреждённой).
	lines := splitLines(string(data))
	if len(lines) != 3 {
		t.Errorf("строк = %d, хотим 3 (bad, next, third): %q", len(lines), string(data))
	}
	if !strings.HasPrefix(string(data), raw) {
		t.Errorf("исходные байты изменены: %q", string(data))
	}
	// Чтение при повреждении середины — явный отказ (эффекты блокируются).
	if _, err := j.FindOperation("next"); err == nil {
		t.Fatal("FindOperation при повреждении середины = nil, хотим отказ")
	}
}

// TestRecheckNoLFNoGlue — прямая проверка: после Append с невалидным хвостом
// файл остаётся построчным JSONL (каждая строка — валидный JSON).
func TestRecheckNoLFNoGlue(t *testing.T) {
	dir := t.TempDir()
	writeJournalRaw(t, dir, `{"operation_id":"first","status":"completed"}`)
	j := NewJournal(dir)
	if err := j.Append(map[string]any{"operation_id": "next", "status": "pending"}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(dir, "operations.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	lines := 0
	for _, line := range splitLines(string(data)) {
		var obj map[string]any
		if err := json.Unmarshal([]byte(line), &obj); err != nil {
			t.Fatalf("строка %d невалидна: %q: %v", lines, line, err)
		}
		lines++
	}
	if lines != 2 {
		t.Fatalf("строк = %d, хотим 2", lines)
	}
}

func splitLines(s string) []string {
	var out []string
	start := 0
	for i := 0; i < len(s); i++ {
		if s[i] == '\n' {
			out = append(out, s[start:i])
			start = i + 1
		}
	}
	if start < len(s) {
		out = append(out, s[start:])
	}
	return out
}
