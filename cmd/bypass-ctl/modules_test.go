package main

// Тесты CLI-группы modules (M04.6): install/list/enable/disable/remove
// над локальным файловым реестром (-modules-dir), без RPC демона.

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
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
		"os": runtime.GOOS, "arch": runtime.GOARCH, "host_api": map[string]int{"min": 1, "max": 1},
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

// TestModulesCLICancelStop — cancel/stop: нет pid-файла → exitRefused;
// некорректный pid-файл → ошибка + удаление. Реальный kill процесса покрыт
// тестами modulehost (Process.Stop); здесь не убиваем реальные процессы.
func TestModulesCLICancelStop(t *testing.T) {
	store := t.TempDir()
	var out, errb bytes.Buffer
	// Нет pid-файла → exitRefused.
	if code := run([]string{"modules", "cancel", "-modules-dir", store, "diag"}, &out, &errb); code != exitRefused {
		t.Errorf("cancel без pid-файла code=%d, хотим exitRefused", code)
	}
	// Некорректный pid-файл → exitRefused + удаление.
	pidFile := filepath.Join(store, "diag.pid")
	if err := os.WriteFile(pidFile, []byte("not-a-pid"), 0o600); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	errb.Reset()
	if code := run([]string{"modules", "stop", "-modules-dir", store, "diag"}, &out, &errb); code != exitRefused {
		t.Errorf("stop с некорректным pid code=%d, хотим exitRefused", code)
	}
	if _, err := os.Stat(pidFile); !os.IsNotExist(err) {
		t.Error("некорректный pid-файл должен удаляться")
	}
	// cancel/stop без ID → exitArgs.
	out.Reset()
	errb.Reset()
	if code := run([]string{"modules", "cancel", "-modules-dir", store}, &out, &errb); code != exitArgs {
		t.Errorf("cancel без ID code=%d, хотим exitArgs", code)
	}
}

// TestModulesCLITimeoutLinux — M05.1: предел времени жизни процесса. Модуль
// (shell-скрипт, sleep 30) при -timeout 1s должен быть остановлен по превышению
// (exitRefused), а не ждать 30s. Только Linux (shell-скрипт с абсолютным путём).
func TestModulesCLITimeoutLinux(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("предел времени e2e с shell-скриптом — только Linux")
	}
	pkg := t.TempDir()
	if err := os.MkdirAll(filepath.Join(pkg, "bin"), 0o700); err != nil {
		t.Fatal(err)
	}
	script := []byte("#!/bin/sh\nexec /bin/sleep 30\n")
	if err := os.WriteFile(filepath.Join(pkg, "bin", "sleeper"), script, 0o700); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(script)
	m := map[string]any{
		"schema": 1, "id": "sleeper", "version": "1.0.0", "kind": "service",
		"os": runtime.GOOS, "arch": runtime.GOARCH, "host_api": map[string]int{"min": 1, "max": 1},
		"module_api": 1, "entry": "bin/sleeper", "provides": []string{"sleeper.feat"},
		"files": []map[string]any{{"path": "bin/sleeper", "sha256": hex.EncodeToString(sum[:]), "size": len(script)}},
	}
	raw, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pkg, "manifest.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	store := t.TempDir()
	var out, errb bytes.Buffer
	if code := run([]string{"modules", "install", "-modules-dir", store, pkg}, &out, &errb); code != exitOK {
		t.Fatalf("install code=%d stderr=%s", code, errb.String())
	}
	if err := os.WriteFile(filepath.Join(store, "sleeper.pid"), bytes.Repeat([]byte("a"), 48), 0600); err != nil {
		t.Fatal(err)
	}
	reader, writer := io.Pipe()
	defer reader.Close()
	result := make(chan int, 1)
	go func() { result <- ownModule(store, "sleeper", "6s", writer); writer.Close() }()
	var pid int
	if _, err := fmt.Fscanln(reader, &pid); err != nil || pid <= 0 {
		t.Fatal(err)
	}
	if code := stopOwned(store, "sleeper", &out, &errb); code != exitOK {
		t.Fatal(code, errb.String())
	}
	if code := <-result; code != exitOK {
		t.Fatal(code)
	}
	if err := os.WriteFile(filepath.Join(store, "sleeper.pid"), []byte(strconv.Itoa(pid)), 0600); err != nil {
		t.Fatal(err)
	}
	if code := stopOwned(store, "sleeper", &out, &errb); code != exitRefused {
		t.Fatal("unverified PID accepted")
	}
	start := time.Now()
	out.Reset()
	errb.Reset()
	code := run([]string{"modules", "run", "-timeout", "1s", "-modules-dir", store, "sleeper"}, &out, &errb)
	elapsed := time.Since(start)
	if code != exitRefused {
		t.Errorf("run -timeout code=%d stderr=%s, хотим exitRefused (предел)", code, errb.String())
	}
	if elapsed > 10*time.Second {
		t.Errorf("предел не остановил процесс вовремя: %s", elapsed)
	}
}

// TestModulesCLIRPCMode — RPC-режим каталога (-data-dir): маршрутизация
// подкоманд и ошибки без живого демона. Живой RPC-путь покрыт
// tests/integration/modules_e2e_test.go.
func TestModulesCLIRPCMode(t *testing.T) {
	var out, errb bytes.Buffer
	// RPC list без демона → exitDaemonDown.
	if code := run([]string{"modules", "list", "-data-dir", t.TempDir()}, &out, &errb); code != exitDaemonDown {
		t.Errorf("RPC list без демона code=%d, хотим exitDaemonDown (stderr=%s)", code, errb.String())
	}
	// RPC get без ID → exitArgs.
	out.Reset()
	errb.Reset()
	if code := run([]string{"modules", "get", "-data-dir", t.TempDir()}, &out, &errb); code != exitArgs {
		t.Errorf("RPC get без ID code=%d, хотим exitArgs", code)
	}
	// RPC install (локальная подкоманда) → exitArgs.
	out.Reset()
	errb.Reset()
	if code := run([]string{"modules", "install", "-data-dir", t.TempDir(), t.TempDir()}, &out, &errb); code != exitArgs {
		t.Errorf("RPC install code=%d, хотим exitArgs", code)
	}
	// Ни -modules-dir, ни -data-dir → exitArgs.
	out.Reset()
	errb.Reset()
	if code := run([]string{"modules", "list"}, &out, &errb); code != exitArgs {
		t.Errorf("list без каталога code=%d, хотим exitArgs", code)
	}
}
