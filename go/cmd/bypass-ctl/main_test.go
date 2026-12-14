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
	for _, code := range []string{"0", "1", "2", "3", "4"} {
		if !strings.Contains(usageText, code) {
			t.Errorf("справка не документирует код %s", code)
		}
	}
}
