//go:build integration

package integration

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// goBinary resolves the go toolchain binary (GOROOT first, PATH fallback).
func goBinary(t *testing.T) string {
	t.Helper()
	if root := runtime.GOROOT(); root != "" {
		suffix := ""
		if runtime.GOOS == "windows" {
			suffix = ".exe"
		}
		candidate := filepath.Join(root, "bin", "go"+suffix)
		if _, err := os.Stat(candidate); err == nil {
			return candidate
		}
	}
	return "go"
}

// moduleRoot walks up from the test working directory to the go.mod dir.
func moduleRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("go.mod не найден выше тестового каталога")
		}
		dir = parent
	}
}

func buildCtl(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "bypass-ctl")
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	cmd := exec.Command(goBinary(t), "build", "-o", bin, "./cmd/bypass-ctl")
	cmd.Dir = moduleRoot(t)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("сборка bypass-ctl: %v\n%s", err, out)
	}
	return bin
}

// TestCtlStatusRealBinary — приёмка C03: настоящий процесс CLI читает данные
// демона (hello + health) из каталога профиля.
func TestCtlStatusRealBinary(t *testing.T) {
	bin := buildCtl(t)
	server, dir := startServer(t)

	cmd := exec.Command(bin, "status", "-data-dir", dir)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("bypass-ctl status: %v", err)
	}
	var res map[string]any
	if err := json.Unmarshal(out, &res); err != nil {
		t.Fatalf("вывод не JSON: %v\n%s", err, out)
	}
	hello, _ := res["hello"].(map[string]any)
	if hello == nil || hello["instance_id"] != server.InstanceID() {
		t.Errorf("hello.instance_id рассогласован: %v", res["hello"])
	}
	health, _ := res["health"].(map[string]any)
	if health == nil || health["status"] != "ok" {
		t.Errorf("health = %v", res["health"])
	}
}

// TestCtlStatusDaemonDown — настоящий процесс CLI при отсутствии службы.
func TestCtlStatusDaemonDown(t *testing.T) {
	bin := buildCtl(t)
	cmd := exec.Command(bin, "status", "-data-dir", t.TempDir())
	err := cmd.Run()
	if err == nil {
		t.Fatal("ожидался ненулевой код при отсутствии демона")
	}
	if ee, ok := err.(*exec.ExitError); !ok || ee.ExitCode() != 1 {
		t.Errorf("код = %v, хотим 1 (демон недоступен)", err)
	}
}

// TestCtlVersionNoDaemon — version не требует службы и сети.
func TestCtlVersionNoDaemon(t *testing.T) {
	bin := buildCtl(t)
	out, err := exec.Command(bin, "version").Output()
	if err != nil {
		t.Fatalf("version: %v", err)
	}
	if !strings.Contains(string(out), "bypass-manager") {
		t.Errorf("version = %q", out)
	}
}
