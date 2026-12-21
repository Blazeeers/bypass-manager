package main

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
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

// TestConnectionsQualityArgs — разбор аргументов connections list и quality
// nodes/history: без -data-dir и с неверным -limit — exitArgs до обращения к
// демону; справка документирует новые команды.
func TestConnectionsQualityArgs(t *testing.T) {
	bad := [][]string{
		{"connections"},
		{"connections", "list"},
		{"connections", "list", "-data-dir", "x", "-limit", "0"},
		{"connections", "list", "-data-dir", "x", "-limit", "501"},
		{"connections", "nope", "-data-dir", "x"},
		{"quality"},
		{"quality", "nodes"},
		{"quality", "history"},
		{"quality", "history", "-data-dir", "x", "-limit", "0"},
		{"quality", "history", "-data-dir", "x", "-limit", "501"},
		{"quality", "nope", "-data-dir", "x"},
		{"quality", "test", "-data-dir", "x"},
		{"quality", "test", "-data-dir", "x", "-operation-id", "o", "-action", "bogus"},
		{"quality", "test", "-data-dir", "x", "-operation-id", "o", "-mode", "huge"},
		{"quality", "test", "-data-dir", "x", "-operation-id", "o", "-bytes", "0"},
	}
	for _, args := range bad {
		var out, errb bytes.Buffer
		if code := run(args, &out, &errb); code != exitArgs {
			t.Errorf("%v: код %d, хотим %d (stderr %q)", args, code, exitArgs, errb.String())
		}
	}
	for _, want := range []string{"connections list", "quality nodes", "quality history", "quality test"} {
		if !strings.Contains(usageText, want) {
			t.Errorf("справка не документирует %q", want)
		}
	}
	// Корректные аргументы проходят разбор и упираются в недоступный демон.
	for _, args := range [][]string{
		{"connections", "list", "-data-dir", t.TempDir()},
		{"connections", "list", "-data-dir", t.TempDir(), "-limit", "5"},
		{"quality", "nodes", "-data-dir", t.TempDir()},
		{"quality", "history", "-data-dir", t.TempDir(), "-node", "direct", "-limit", "5"},
		{"quality", "test", "-data-dir", t.TempDir(), "-operation-id", "op-1", "-action", "status"},
		{"quality", "test", "-data-dir", t.TempDir(), "-operation-id", "op-2", "-action", "start", "-mode", "small"},
		{"quality", "test", "-data-dir", t.TempDir(), "-operation-id", "op-3", "-action", "cancel"},
	} {
		var out, errb bytes.Buffer
		if code := run(args, &out, &errb); code != exitDaemonDown {
			t.Errorf("%v: код %d, хотим %d (stderr %q)", args, code, exitDaemonDown, errb.String())
		}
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

// TestRoutingRespondArgs — разбор `routing respond` (routing.respond):
// неверные аргументы — exitArgs до обращения к демону; allow_once несёт
// token, change_profile — patch и expected_config_rev.
func TestRoutingRespondArgs(t *testing.T) {
	bad := [][]string{
		{"routing", "respond"},
		{"routing", "respond", "-data-dir", "x"},
		{"routing", "respond", "-data-dir", "x", "-operation-id", "o"},
		{"routing", "respond", "-data-dir", "x", "-operation-id", "o", "-action", "allow_once"},
		{"routing", "respond", "-data-dir", "x", "-operation-id", "o", "-action", "ignore"},
		{"routing", "respond", "-data-dir", "x", "-operation-id", "o", "-action", "bogus", "-token", "t"},
		{"routing", "respond", "-data-dir", "x", "-operation-id", "o", "-action", "allow_once", "-token", "t", "-patch-file", "p"},
		{"routing", "respond", "-data-dir", "x", "-operation-id", "o", "-action", "change_profile"},
		{"routing", "respond", "-data-dir", "x", "-operation-id", "o", "-action", "change_profile", "-patch-file", "missing.json", "-expected-rev", "1"},
	}
	for _, args := range bad {
		var out, errb bytes.Buffer
		if code := run(args, &out, &errb); code != exitArgs {
			t.Errorf("%v: код %d, хотим %d (stderr %q)", args, code, exitArgs, errb.String())
		}
	}
	if !strings.Contains(usageText, "routing respond") || !strings.Contains(usageText, "change_profile") {
		t.Error("справка не документирует routing respond")
	}
	_, _, params, code := parseRoutingRespondArgs([]string{
		"-data-dir", "x", "-operation-id", "op1", "-token", "tok", "-action", "allow_once",
	}, io.Discard)
	if code != exitOK || params["operation_id"] != "op1" || params["token"] != "tok" || params["action"] != "allow_once" {
		t.Fatalf("allow_once params = %v (код %d)", params, code)
	}
	if _, has := params["patch"]; has {
		t.Fatalf("allow_once не должен нести patch: %v", params)
	}
	patch := filepath.Join(t.TempDir(), "patch.json")
	if err := os.WriteFile(patch, []byte(`{"mode":"blocked"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	_, _, params, code = parseRoutingRespondArgs([]string{
		"-data-dir", "x", "-operation-id", "op2", "-token", "tok", "-action", "change_profile",
		"-patch-file", patch, "-expected-rev", "7",
	}, io.Discard)
	if code != exitOK || params["action"] != "change_profile" || params["token"] != "tok" {
		t.Fatalf("change_profile params = %v (код %d)", params, code)
	}
	if rev, ok := params["expected_config_rev"].(json.Number); !ok || rev.String() != "7" {
		t.Fatalf("expected_config_rev = %#v, хотим json.Number(7)", params["expected_config_rev"])
	}
	if obj, ok := params["patch"].(map[string]any); !ok || obj["mode"] != "blocked" {
		t.Fatalf("patch = %#v", params["patch"])
	}
	var out, errb bytes.Buffer
	if code := run([]string{"routing", "respond", "-data-dir", t.TempDir(), "-operation-id", "o", "-token", "t", "-action", "ignore"}, &out, &errb); code != exitDaemonDown {
		t.Errorf("валидный routing respond без демона: код %d, хотим %d", code, exitDaemonDown)
	}
}
