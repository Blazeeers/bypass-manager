package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestUpdaterStatusEmpty(t *testing.T) {
	dir := t.TempDir()
	var stdout, stderr bytes.Buffer
	code := run([]string{"status", "-data-dir", dir}, &stdout, &stderr)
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
	code := run([]string{"install", "-data-dir", dir, "-install-id", "inst-1", "-version", "2.0.0"}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("install: код = %d, stderr = %s", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), `"phase":"committed"`) {
		t.Errorf("install = %s", stdout.String())
	}
	// Повтор старой операции: идемпотентность по install_id — без повторного запуска.
	stdout.Reset()
	stderr.Reset()
	code = run([]string{"install", "-data-dir", dir, "-install-id", "inst-1", "-version", "2.0.0"}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("replay: код = %d, stderr = %s", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), `"replayed":true`) {
		t.Errorf("replay = %s", stdout.String())
	}
	// Status отражает журнал.
	stdout.Reset()
	run([]string{"status", "-data-dir", dir}, &stdout, &stderr)
	if !strings.Contains(stdout.String(), `"phase":"committed"`) {
		t.Errorf("status после установки = %s", stdout.String())
	}
}

func TestUpdaterRollback(t *testing.T) {
	dir := t.TempDir()
	var stdout, stderr bytes.Buffer
	run([]string{"install", "-data-dir", dir, "-install-id", "inst-9", "-version", "3.0.0"}, &stdout, &stderr)
	stdout.Reset()
	stderr.Reset()
	code := run([]string{"rollback", "-data-dir", dir, "-install-id", "inst-9"}, &stdout, &stderr)
	if code != 0 || !strings.Contains(stdout.String(), `"rolled_back":true`) {
		t.Errorf("rollback = %d %s %s", code, stdout.String(), stderr.String())
	}
	// Возврат неизвестной установки — отказ.
	stdout.Reset()
	stderr.Reset()
	code = run([]string{"rollback", "-data-dir", dir, "-install-id", "нет-такой"}, &stdout, &stderr)
	if code != 1 {
		t.Errorf("неизвестная установка: код = %d", code)
	}
}

func TestUpdaterLockBusy(t *testing.T) {
	dir := t.TempDir()
	updDir := filepath.Join(dir, "updates")
	os.MkdirAll(updDir, 0o755)
	// Живой владелец блокировки — этот процесс.
	os.WriteFile(filepath.Join(updDir, "install.lock"),
		[]byte(strconv.Itoa(os.Getpid())+"\n"), 0o644)
	var stdout, stderr bytes.Buffer
	code := run([]string{"install", "-data-dir", dir, "-install-id", "inst-1", "-version", "2.0.0"}, &stdout, &stderr)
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
	if code := run([]string{"install", "-data-dir", dir}, &stdout, &stderr); code != 2 {
		t.Errorf("install без id/version: код = %d", code)
	}
}