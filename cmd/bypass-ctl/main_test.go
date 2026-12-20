package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestVersion(t *testing.T) {
	var out, errb bytes.Buffer
	if code := run([]string{"version"}, &out, &errb); code != exitOK {
		t.Fatalf("version: код %d, stderr %q", code, errb.String())
	}
	for _, want := range []string{"bypass-manager", "api v1", "dev"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("version = %q, хотим содержать %q", out.String(), want)
		}
	}
}

func TestHelp(t *testing.T) {
	var out, errb bytes.Buffer
	if code := run([]string{"help"}, &out, &errb); code != exitOK {
		t.Fatalf("help: код %d", code)
	}
	if !strings.Contains(out.String(), "Коды выхода") {
		t.Error("справка не документирует коды выхода")
	}
}

func TestUnknownCommand(t *testing.T) {
	var out, errb bytes.Buffer
	if code := run([]string{"netsh"}, &out, &errb); code != exitArgs {
		t.Fatalf("неизвестная команда: код %d, хотим %d", code, exitArgs)
	}
}

func TestNoArgs(t *testing.T) {
	var out, errb bytes.Buffer
	if code := run(nil, &out, &errb); code != exitArgs {
		t.Fatalf("без аргументов: код %d", code)
	}
}

func TestStatusMissingDataDir(t *testing.T) {
	var out, errb bytes.Buffer
	if code := run([]string{"status"}, &out, &errb); code != exitArgs {
		t.Fatalf("status без -data-dir: код %d, хотим %d", code, exitArgs)
	}
}

func TestStatusDaemonDown(t *testing.T) {
	// Пустой каталог: endpoint.json отсутствует → демон не запущен (код 1).
	dir := t.TempDir()
	var out, errb bytes.Buffer
	code := run([]string{"status", "-data-dir", dir}, &out, &errb)
	if code != exitDaemonDown {
		t.Fatalf("демон недоступен: код %d, хотим %d, stderr %q", code, exitDaemonDown, errb.String())
	}
	if !strings.Contains(errb.String(), "демон недоступен") {
		t.Errorf("пояснение не в stderr: %q", errb.String())
	}
	if out.Len() != 0 {
		t.Errorf("машинный результат при отказе должен быть пуст: %q", out.String())
	}
}

func TestUsageDocumentsExitCodes(t *testing.T) {
	// Документированные коды покрывают классы отказа из приёмки C03.
	for _, code := range []string{"0", "1", "2", "3", "4", "5"} {
		if !strings.Contains(usageText, code) {
			t.Errorf("справка не документирует код %s", code)
		}
	}
}

// TestUsageDocumentsAllCommands — все команды dispatch(run) присутствуют в
// usageText (ловит drift справки при добавлении команды).
func TestUsageDocumentsAllCommands(t *testing.T) {
	commands := []string{
		"version", "help", "status", "doctor", "check", "jobs", "job", "cancel", "operation", "explain",
		"state", "settings", "set", "profiles", "apply", "nodes", "select",
		"start", "stop", "restart", "panic", "resume", "elevated", "events",
		"catalog", "transfer-analyze", "transfer-export", "transfer-import",
		"transfer-restore", "updater-status", "updater-check", "updater-policy",
		"routing", "health",
	}
	for _, cmd := range commands {
		if !strings.Contains(usageText, "  "+cmd+" ") && !strings.Contains(usageText, "  "+cmd+"\n") {
			t.Errorf("команда %q отсутствует в usageText", cmd)
		}
	}
}

// TestCommandsArgValidation — новые команды (Q4-R06) проверяют аргументы
// до обращения к демону.
func TestCommandsArgValidation(t *testing.T) {
	tests := []struct {
		name string
		args []string
	}{
		{"check без аргументов", []string{"check"}},
		{"check без целей", []string{"check", "-data-dir", "x", "-operation-id", "o", "-targets", " , "}},
		{"jobs без data-dir", []string{"jobs"}},
		{"job без job-id", []string{"job", "-data-dir", "x"}},
		{"cancel без operation-id", []string{"cancel", "-data-dir", "x", "-job-id", "j"}},
		{"operation без operation-id", []string{"operation", "-data-dir", "x"}},
		{"routing без data-dir", []string{"routing"}},
		{"health без data-dir", []string{"health"}},
		{"health run без operation-id", []string{"health", "run", "-data-dir", "x"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var out, errb bytes.Buffer
			if code := run(tt.args, &out, &errb); code != exitArgs {
				t.Errorf("код %d, хотим %d (stderr %q)", code, exitArgs, errb.String())
			}
		})
	}
}

// TestCheckDaemonDown — при недоступном демоне команда check возвращает
// код 1 и пустой машинный результат.
func TestCheckDaemonDown(t *testing.T) {
	dir := t.TempDir()
	var out, errb bytes.Buffer
	code := run([]string{"check", "-data-dir", dir, "-operation-id", "o", "-targets", "http://127.0.0.1:1"}, &out, &errb)
	if code != exitDaemonDown {
		t.Fatalf("код %d, хотим %d (stderr %q)", code, exitDaemonDown, errb.String())
	}
	if out.Len() != 0 {
		t.Errorf("машинный результат при отказе должен быть пуст: %q", out.String())
	}
}
