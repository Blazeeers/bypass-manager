package main

import (
	"bytes"
	"os"
	"path/filepath"

	"strings"
	"testing"
)

func TestUpdaterStatusEmpty(t *testing.T) {
	dir := t.TempDir()
	var stdout, stderr bytes.Buffer
	code := run([]string{"status", "-simulate", "-data-dir", dir}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("код = %d, stderr = %s", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), `"journal_empty":true`) {
		t.Errorf("status = %s", stdout.String())
	}
}

func TestUpdaterInstallAndReplay(t *testing.T) {
	dir := t.TempDir()
	var stdout, stderr bytes.Buffer
	code := run([]string{"install", "-simulate", "-data-dir", dir, "-install-id", "inst-1", "-version", "2.0.0"}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("install: код = %d, stderr = %s", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), `"phase":"committed"`) {
		t.Errorf("install = %s", stdout.String())
	}
	// Повтор старой операции: идемпотентность по install_id — без повторного запуска.
	stdout.Reset()
	stderr.Reset()
	code = run([]string{"install", "-simulate", "-data-dir", dir, "-install-id", "inst-1", "-version", "2.0.0"}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("replay: код = %d, stderr = %s", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), `"replayed":true`) {
		t.Errorf("replay = %s", stdout.String())
	}
	// Status отражает журнал.
	stdout.Reset()
	run([]string{"status", "-simulate", "-data-dir", dir}, &stdout, &stderr)
	if !strings.Contains(stdout.String(), `"phase":"committed"`) {
		t.Errorf("status после установки = %s", stdout.String())
	}
}

func TestUpdaterRollback(t *testing.T) {
	dir := t.TempDir()
	var stdout, stderr bytes.Buffer
	run([]string{"install", "-simulate", "-data-dir", dir, "-install-id", "inst-9", "-version", "3.0.0"}, &stdout, &stderr)
	stdout.Reset()
	stderr.Reset()
	code := run([]string{"rollback", "-simulate", "-data-dir", dir, "-install-id", "inst-9"}, &stdout, &stderr)
	if code != 0 || !strings.Contains(stdout.String(), `"record_found":true`) {
		t.Errorf("rollback = %d %s %s", code, stdout.String(), stderr.String())
	}
	// Возврат неизвестной установки — отказ.
	stdout.Reset()
	stderr.Reset()
	code = run([]string{"rollback", "-simulate", "-data-dir", dir, "-install-id", "нет-такой"}, &stdout, &stderr)
	if code != 1 {
		t.Errorf("неизвестная установка: код = %d", code)
	}
}

func TestUpdaterLockBusy(t *testing.T) {
	dir := t.TempDir()
	updDir := filepath.Join(dir, "updates-simulation")
	os.MkdirAll(updDir, 0o755)
	// Живой владелец блокировки — этот процесс.
	unlock, err := acquireLock(updDir)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	var stdout, stderr bytes.Buffer
	code := run([]string{"install", "-simulate", "-data-dir", dir, "-install-id", "inst-1", "-version", "2.0.0"}, &stdout, &stderr)
	if code != 1 {
		t.Errorf("занятая блокировка: код = %d, stderr = %s", code, stderr.String())
	}
	if !strings.Contains(stderr.String(), "блокировк") {
		t.Errorf("отказ про блокировку: %s", stderr.String())
	}
}

func TestUpdaterArgs(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := run(nil, &stdout, &stderr); code != 2 {
		t.Errorf("без аргументов: код = %d", code)
	}
	if code := run([]string{"нет-такой"}, &stdout, &stderr); code != 2 {
		t.Errorf("неизвестная команда: код = %d", code)
	}
	dir := t.TempDir()
	if code := run([]string{"install", "-simulate", "-data-dir", dir}, &stdout, &stderr); code != 2 {
		t.Errorf("install без id/version: код = %d", code)
	}
}
func TestJournalIntegrity(t *testing.T) {
	d := t.TempDir()
	var out, err bytes.Buffer
	args := []string{"install", "-simulate", "-data-dir", d, "-install-id", "a", "-version", "1"}
	if run(args, &out, &err) != 0 {
		t.Fatal(err.String())
	}
	out.Reset()
	if run(args, &out, &err) != 0 || !strings.Contains(out.String(), `"phase":"committed"`) {
		t.Error("wrong replay", out.String())
	}
	args[7] = "2"
	if run(args, &out, &err) == 0 {
		t.Error("accepted conflicting version")
	}
	if e := os.WriteFile(filepath.Join(d, "updates-simulation", "journal.jsonl"), []byte("{"), 0600); e != nil {
		t.Fatal(e)
	}
	if run([]string{"status", "-simulate", "-data-dir", d}, &out, &err) == 0 {
		t.Error("corrupt journal reported as empty")
	}
}

func TestNoFalseInstallation(t *testing.T) {
	d := t.TempDir()
	for _, verb := range []string{"install", "rollback"} {
		var out, err bytes.Buffer
		if run([]string{verb, "-data-dir", d, "-install-id", "a", "-version", "1"}, &out, &err) != 1 || out.Len() != 0 {
			t.Fatalf("unexpected success: %s", out.String())
		}
	}
	if entries, err := os.ReadDir(d); err != nil || len(entries) != 0 {
		t.Fatal("unexpected profile changes")
	}
}
