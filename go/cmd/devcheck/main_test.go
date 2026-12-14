package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRun_NoArgs(t *testing.T) {
	var out, errb bytes.Buffer
	if code := run(nil, &out, &errb); code != 2 {
		t.Fatalf("ожидался код 2, получен %d", code)
	}
}

func TestRun_UnknownCommand(t *testing.T) {
	var out, errb bytes.Buffer
	if code := run([]string{"netsh"}, &out, &errb); code != 2 {
		t.Fatalf("ожидался код 2, получен %d", code)
	}
	if !strings.Contains(errb.String(), "неизвестная команда") {
		t.Errorf("ошибка не пояснена: %q", errb.String())
	}
}

func TestRun_PlannedNotImplemented(t *testing.T) {
	var out, errb bytes.Buffer
	if code := run([]string{"contracts"}, &out, &errb); code != 2 {
		t.Fatalf("ожидался код 2 для нереализованной подкоманды, получен %d", code)
	}
	if !strings.Contains(errb.String(), "C01") {
		t.Errorf("сообщение не ссылается на карточку: %q", errb.String())
	}
}

func TestRun_Arch_RealModule(t *testing.T) {
	// Реальный модуль go/ должен проходить границы (каркас не нарушает).
	var out, errb bytes.Buffer
	code := run([]string{"arch", "-C", ".."}, &out, &errb)
	if code != 0 {
		t.Fatalf("arch по реальному модулю: код %d, вывод %q, ошибка %q", code, out.String(), errb.String())
	}
	if !strings.Contains(out.String(), "result=pass") {
		t.Errorf("отчёт не pass: %q", out.String())
	}
}

func TestRun_Arch_TemporaryForbiddenLink(t *testing.T) {
	// Приёмка B02/B03: специально созданная связь domain -> storage на
	// временном графе должна ловиться проверкой.
	root := t.TempDir()
	mod := filepath.Join(root, "internal", "domain")
	if err := os.MkdirAll(mod, 0o700); err != nil {
		t.Fatal(err)
	}
	stor := filepath.Join(root, "internal", "storage")
	if err := os.MkdirAll(stor, 0o700); err != nil {
		t.Fatal(err)
	}
	write := func(path, content string) {
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(root, "go.mod"), "module github.com/Blazeeers/bypass-manager/go\n\ngo 1.27\n")
	write(filepath.Join(mod, "domain.go"),
		"package domain\n\nimport (\n\t_ \"github.com/Blazeeers/bypass-manager/go/internal/storage\"\n)\n")
	write(filepath.Join(stor, "storage.go"), "package storage\n")

	var out, errb bytes.Buffer
	code := run([]string{"arch", "-C", root}, &out, &errb)
	if code != 1 {
		t.Fatalf("ожидался код 1 (нарушение), получен %d, вывод %q", code, out.String())
	}
	if !strings.Contains(out.String(), "internal/storage") {
		t.Errorf("отчёт не указывает на запрещённый импорт: %q", out.String())
	}
}
