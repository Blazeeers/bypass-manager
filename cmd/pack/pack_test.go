package main

// M15.1: комплекты поставки — состав точен (невыбранные бинарники, DLL и
// файлы данных не входят), неподдерживаемая конфигурация отклоняется явно.

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/Blazeeers/bypass-manager/packaging"
)

func writeFake(t *testing.T, dir, name string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(name), 0o755); err != nil {
		t.Fatal(err)
	}
}

func suffix() string {
	if runtime.GOOS == "windows" {
		return ".exe"
	}
	return ""
}

func manifestOf(t *testing.T, out string) packaging.Manifest {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(out, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	m, err := packaging.Decode(raw)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func pathsOf(m packaging.Manifest) []string {
	out := make([]string, 0, len(m.Files))
	for _, f := range m.Files {
		out = append(out, f.Path)
	}
	return out
}

// TestPackCoreOnlyKit — core-only: только ядро/CLI/updater; wintun.dll и
// движки не входят даже при наличии в src.
func TestPackCoreOnlyKit(t *testing.T) {
	src := t.TempDir()
	out := t.TempDir()
	for _, name := range []string{"bypass-manager", "bypass-ctl", "bypass-updater"} {
		writeFake(t, src, name+suffix())
	}
	// Лишние файлы в src не должны попасть в комплект.
	writeFake(t, src, "xray"+suffix())
	if runtime.GOOS == "windows" {
		writeFake(t, src, "wintun.dll")
	}
	var stdout, stderr bytes.Buffer
	if code := run([]string{"-src", src, "-out", out, "-kit", "core-only"}, &stdout, &stderr); code != 0 {
		t.Fatalf("код %d: %s", code, stderr.String())
	}
	m := manifestOf(t, out)
	got := pathsOf(m)
	want := []string{"bin/bypass-ctl" + suffix(), "bin/bypass-manager" + suffix(), "bin/bypass-updater" + suffix()}
	if len(got) != len(want) {
		t.Fatalf("состав = %v, хотим %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("файл %d = %q, хотим %q", i, got[i], want[i])
		}
	}
}

// TestPackDesktopWindowsKit — desktop-windows (Windows): ядро + движок +
// wintun.dll с лицензией.
func TestPackDesktopWindowsKit(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("комплект desktop-windows предназначен для Windows")
	}
	src := t.TempDir()
	out := t.TempDir()
	lic := filepath.Join(t.TempDir(), "LICENSE.txt")
	writeFake(t, src, "LICENSE.txt")
	if err := os.WriteFile(lic, []byte("license"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"bypass-manager", "bypass-ctl", "bypass-updater", "xray"} {
		writeFake(t, src, name+".exe")
	}
	writeFake(t, src, "wintun.dll")
	var stdout, stderr bytes.Buffer
	code := run([]string{"-src", src, "-out", out, "-kit", "desktop-windows", "-wintun-license", lic}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("код %d: %s", code, stderr.String())
	}
	got := pathsOf(manifestOf(t, out))
	for _, want := range []string{"bin/wintun.dll", "bin/wintun.LICENSE.txt", "bin/xray.exe"} {
		found := false
		for _, p := range got {
			if p == want {
				found = true
			}
		}
		if !found {
			t.Errorf("в комплекте нет %q: %v", want, got)
		}
	}
}

// TestPackKitPlatformRefusal — неподдерживаемая конфигурация отклоняется
// явно: linux-комплект на Windows-хосте (негативный контроль).
func TestPackKitPlatformRefusal(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("негативный контроль рассчитан на Windows-хост")
	}
	src := t.TempDir()
	out := t.TempDir()
	for _, name := range []string{"bypass-manager", "bypass-ctl", "bypass-updater", "xray"} {
		writeFake(t, src, name+".exe")
	}
	var stdout, stderr bytes.Buffer
	if code := run([]string{"-src", src, "-out", out, "-kit", "minimal-linux"}, &stdout, &stderr); code != 1 {
		t.Fatalf("код %d, хотим 1 (явный отказ)", code)
	}
	if !strings.Contains(stderr.String(), "linux") {
		t.Errorf("отказ не указывает целевую ОС: %q", stderr.String())
	}
}

// TestPackMissingEngine — отсутствующий движок: явный отказ с указанием
// способа загрузки.
func TestPackMissingEngine(t *testing.T) {
	src := t.TempDir()
	out := t.TempDir()
	for _, name := range []string{"bypass-manager", "bypass-ctl", "bypass-updater"} {
		writeFake(t, src, name+suffix())
	}
	var stdout, stderr bytes.Buffer
	code := run([]string{"-src", src, "-out", out, "-kit", "minimal-linux"}, &stdout, &stderr)
	// На Windows-хосте сначала срабатывает отказ платформы; на linux —
	// отсутствие движка. Проверяем, что комплект всё равно не собран.
	if code == 0 {
		t.Fatal("комплект не должен собираться без движка")
	}
	if _, err := os.Stat(filepath.Join(out, "manifest.json")); err == nil {
		t.Error("пакет не должен создаваться при отказе")
	}
}

// TestPackUnknownKit — неизвестный комплект: код 2 со списком доступных.
func TestPackUnknownKit(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := run([]string{"-kit", "нет-такого"}, &stdout, &stderr); code != 2 {
		t.Fatalf("код %d, хотим 2", code)
	}
	if !strings.Contains(stderr.String(), "core-only") {
		t.Errorf("справка не перечисляет комплекты: %q", stderr.String())
	}
}
func TestPackHeadlessSelection(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux kit")
	}
	src, out := t.TempDir(), t.TempDir()
	for _, bin := range []string{"bypass-manager", "bypass-updater", "bypass-ctl", "bypass-import", "xray", "sing-box"} {
		writeFake(t, src, bin)
	}
	var b bytes.Buffer
	if run([]string{"-kit", "headless", "-engine", "sing-box", "-with-import", "-src", src, "-out", out}, &b, &b) != 0 {
		t.Fatal(b.String())
	}
	data, err := os.ReadFile(filepath.Join(out, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(data, []byte("xray")) || !bytes.Contains(data, []byte("sing-box")) || !bytes.Contains(data, []byte("bypass-import")) {
		t.Fatal(string(data))
	}
	if run([]string{"-kit", "core-only", "-with-import"}, &b, &b) != 2 {
		t.Fatal("minimal kit accepted extra program")
	}
}
