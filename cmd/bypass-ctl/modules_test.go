package main

// Тесты CLI-группы modules (M04.6): install/list/enable/disable/remove
// над локальным файловым реестром (-modules-dir), без RPC демона.

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// makeCLIPackage — валидный пакет модуля в dir.
func makeCLIPackage(t *testing.T, dir, id string) {
	t.Helper()
	content := []byte("cli module content " + id)
	sum := sha256.Sum256(content)
	if err := os.MkdirAll(filepath.Join(dir, "bin"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "bin", id), content, 0o700); err != nil {
		t.Fatal(err)
	}
	m := map[string]any{
		"schema": 1, "id": id, "version": "1.0.0", "kind": "oneshot",
		"os": "linux", "arch": "amd64", "host_api": map[string]int{"min": 1, "max": 1},
		"module_api": 1, "entry": "bin/" + id, "provides": []string{id + ".feat"},
		"files": []map[string]any{{"path": "bin/" + id, "sha256": hex.EncodeToString(sum[:]), "size": len(content)}},
	}
	raw, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "manifest.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestModulesCLIInstallListRemove(t *testing.T) {
	pkg := t.TempDir()
	makeCLIPackage(t, pkg, "diag")
	store := t.TempDir()

	var out, errb bytes.Buffer
	if code := run([]string{"modules", "install", "-modules-dir", store, pkg}, &out, &errb); code != exitOK {
		t.Fatalf("install code=%d stderr=%s", code, errb.String())
	}
	if !strings.Contains(out.String(), "установлен diag") {
		t.Errorf("install output = %q", out.String())
	}

	out.Reset()
	errb.Reset()
	if code := run([]string{"modules", "list", "-modules-dir", store}, &out, &errb); code != exitOK {
		t.Fatalf("list code=%d stderr=%s", code, errb.String())
	}
	if !strings.Contains(out.String(), `"id": "diag"`) {
		t.Errorf("list output = %q", out.String())
	}

	out.Reset()
	errb.Reset()
	if code := run([]string{"modules", "disable", "-modules-dir", store, "diag"}, &out, &errb); code != exitOK {
		t.Fatalf("disable code=%d stderr=%s", code, errb.String())
	}

	out.Reset()
	errb.Reset()
	if code := run([]string{"modules", "remove", "-modules-dir", store, "diag"}, &out, &errb); code != exitOK {
		t.Fatalf("remove code=%d stderr=%s", code, errb.String())
	}
}

func TestModulesCLIErrors(t *testing.T) {
	var out, errb bytes.Buffer
	// Без -modules-dir.
	if code := run([]string{"modules", "list"}, &out, &errb); code != exitArgs {
		t.Errorf("без -modules-dir code=%d, хотим exitArgs", code)
	}
	// Неизвестная подкоманда.
	out.Reset()
	errb.Reset()
	if code := run([]string{"modules", "frobnicate", "-modules-dir", t.TempDir()}, &out, &errb); code != exitArgs {
		t.Errorf("неизвестная подкоманда code=%d, хотим exitArgs", code)
	}
	// Подкоманда без аргумента.
	out.Reset()
	errb.Reset()
	if code := run([]string{"modules", "remove", "-modules-dir", t.TempDir()}, &out, &errb); code != exitArgs {
		t.Errorf("remove без ID code=%d, хотим exitArgs", code)
	}
}

func TestModulesCLIReinstall(t *testing.T) {
	pkg := t.TempDir()
	makeCLIPackage(t, pkg, "diag")
	store := t.TempDir()
	var out, errb bytes.Buffer
	if code := run([]string{"modules", "install", "-modules-dir", store, pkg}, &out, &errb); code != exitOK {
		t.Fatalf("install code=%d stderr=%s", code, errb.String())
	}
	out.Reset()
	errb.Reset()
	if code := run([]string{"modules", "reinstall", "-modules-dir", store, "diag", pkg}, &out, &errb); code != exitOK {
		t.Fatalf("reinstall code=%d stderr=%s", code, errb.String())
	}
	if !strings.Contains(out.String(), "переустановлен diag") {
		t.Errorf("reinstall output = %q", out.String())
	}
	// Реустановка без пакета — ошибка аргументов.
	out.Reset()
	errb.Reset()
	if code := run([]string{"modules", "reinstall", "-modules-dir", store, "diag"}, &out, &errb); code != exitArgs {
		t.Errorf("reinstall без пакета code=%d, хотим exitArgs", code)
	}
}

func TestModulesCLIRunValidation(t *testing.T) {
	store := t.TempDir()
	var out, errb bytes.Buffer
	// run отсутствующего модуля → exitRefused (Runnable: не установлен).
	if code := run([]string{"modules", "run", "-modules-dir", store, "ghost"}, &out, &errb); code != exitRefused {
		t.Errorf("run отсутствующего code=%d, хотим exitRefused", code)
	}
	// run без ID → exitArgs.
	out.Reset()
	errb.Reset()
	if code := run([]string{"modules", "run", "-modules-dir", store}, &out, &errb); code != exitArgs {
		t.Errorf("run без ID code=%d, хотим exitArgs", code)
	}
}
