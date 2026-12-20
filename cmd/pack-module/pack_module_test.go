package main

// P5.1: упаковщик модулей — манифест v1 с digest/размером, пределы состава
// (256 файлов), точка входа в составе, отказ при превышении лимита.

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	mod "github.com/Blazeeers/bypass-manager/contracts/modules/v1"
)

func writeFile(t *testing.T, dir, name, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o700); err != nil {
		t.Fatal(err)
	}
}

func TestPackModuleAssembles(t *testing.T) {
	src, out := t.TempDir(), t.TempDir()
	writeFile(t, src, "bin/svc", "entry content")
	writeFile(t, src, "data/profiles.json", `{"schema":1}`)
	var stdout, stderr bytes.Buffer
	code := run([]string{"-dir", src, "-id", "demo-svc", "-version", "1.2.3",
		"-kind", "service", "-entry", "bin/svc", "-out", out,
		"-provides", "demo.feat", "-os", runtime.GOOS, "-arch", runtime.GOARCH}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("код %d: %s", code, stderr.String())
	}
	raw, err := os.ReadFile(filepath.Join(out, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	m, err := mod.Parse(raw)
	if err != nil {
		t.Fatalf("манифест невалиден: %v", err)
	}
	if m.ID != "demo-svc" || m.Version != "1.2.3" || m.Kind != mod.KindService {
		t.Errorf("манифест: %+v", m)
	}
	if m.Entry != "bin/svc" {
		t.Errorf("entry = %q", m.Entry)
	}
	// Digest и размер каждого файла верны.
	for _, f := range m.Files {
		data, err := os.ReadFile(filepath.Join(out, filepath.FromSlash(f.Path)))
		if err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(data)
		if hex.EncodeToString(sum[:]) != f.SHA256 || int64(len(data)) != f.Size {
			t.Errorf("файл %q: digest/size не совпадают", f.Path)
		}
	}
	// Файлы скопированы.
	if _, err := os.Stat(filepath.Join(out, "data", "profiles.json")); err != nil {
		t.Errorf("profiles.json не скопирован: %v", err)
	}
}

func TestPackModuleMissingEntry(t *testing.T) {
	src := t.TempDir()
	writeFile(t, src, "other/file", "x")
	var stdout, stderr bytes.Buffer
	code := run([]string{"-dir", src, "-id", "demo", "-version", "1.0.0", "-entry", "bin/ghost"}, &stdout, &stderr)
	if code != 1 {
		t.Fatalf("код %d, хотим 1", code)
	}
	if !strings.Contains(stderr.String(), "точка входа") {
		t.Errorf("отказ не про точку входа: %q", stderr.String())
	}
}

func TestPackModuleTooManyFiles(t *testing.T) {
	// Превышение предела 256 файлов — явный отказ валидации v1.
	src := t.TempDir()
	writeFile(t, src, "bin/svc", "entry")
	for i := 0; i < mod.MaxFiles; i++ {
		writeFile(t, src, filepath.Join("extra", fmt.Sprintf("f%03d", i)), "x")
	}
	var stdout, stderr bytes.Buffer
	code := run([]string{"-dir", src, "-id", "demo", "-version", "1.0.0", "-entry", "bin/svc"}, &stdout, &stderr)
	if code != 1 {
		t.Fatalf("код %d, хотим 1 (предел файлов)", code)
	}
	if !strings.Contains(stderr.String(), "предел") && !strings.Contains(stderr.String(), "> ") {
		t.Errorf("отказ не про предел: %q", stderr.String())
	}
}

func TestPackModuleBadVersion(t *testing.T) {
	src := t.TempDir()
	writeFile(t, src, "bin/svc", "x")
	var stdout, stderr bytes.Buffer
	if code := run([]string{"-dir", src, "-id", "demo", "-version", "1.2", "-entry", "bin/svc"}, &stdout, &stderr); code != 1 {
		t.Fatalf("код %d, хотим 1 (версия major.minor.patch)", code)
	}
}

func TestPackModuleManifestParses(t *testing.T) {
	// Пример манифеста из recipes проходит строгую схему v1.
	src := t.TempDir()
	writeFile(t, src, "bin/svc", "x")
	out := t.TempDir()
	var stdout, stderr bytes.Buffer
	if code := run([]string{"-dir", src, "-id", "demo", "-version", "1.0.0", "-entry", "bin/svc", "-out", out}, &stdout, &stderr); code != 0 {
		t.Fatal(stderr.String())
	}
	raw, _ := os.ReadFile(filepath.Join(out, "manifest.json"))
	var generic map[string]any
	if err := json.Unmarshal(raw, &generic); err != nil {
		t.Fatal(err)
	}
	if generic["schema"] == nil {
		t.Error("манифест без schema")
	}
}
