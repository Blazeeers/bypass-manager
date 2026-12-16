package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestRun(t *testing.T) {
	tests := []struct {
		name       string
		args       []string
		wantCode   int
		wantStdout string // подстрока
		wantStderr string // подстрока
	}{
		{name: "нет аргументов", args: nil, wantCode: 2, wantStderr: "Использование"},
		{name: "version", args: []string{"version"}, wantCode: 0, wantStdout: "bypass-manager"},
		{name: "help", args: []string{"help"}, wantCode: 0, wantStdout: "Использование"},
		{name: "help -h", args: []string{"-h"}, wantCode: 0, wantStdout: "Использование"},
		{name: "help --help", args: []string{"--help"}, wantCode: 0, wantStdout: "Использование"},
		{name: "неизвестная команда", args: []string{"connect"}, wantCode: 2,
			wantStderr: `неизвестная команда "connect"`},
		{name: "version с лишними аргументами игнорируется", args: []string{"version", "extra"},
			wantCode: 0, wantStdout: "bypass-manager"},
		{name: "serve без data-dir", args: []string{"serve"}, wantCode: 2,
			wantStderr: "укажите -data-dir"},
		{name: "serve с неизвестным флагом", args: []string{"serve", "-nope"}, wantCode: 2},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := run(tt.args, &stdout, &stderr)
			if code != tt.wantCode {
				t.Errorf("код выхода = %d, хотим %d", code, tt.wantCode)
			}
			if tt.wantStdout != "" && !strings.Contains(stdout.String(), tt.wantStdout) {
				t.Errorf("stdout = %q, хотим содержать %q", stdout.String(), tt.wantStdout)
			}
			if tt.wantStderr != "" && !strings.Contains(stderr.String(), tt.wantStderr) {
				t.Errorf("stderr = %q, хотим содержать %q", stderr.String(), tt.wantStderr)
			}
		})
	}
}

func TestVersionOutputHasBuildInfo(t *testing.T) {
	var stdout bytes.Buffer
	if code := run([]string{"version"}, &stdout, &bytes.Buffer{}); code != 0 {
		t.Fatalf("код выхода = %d, хотим 0", code)
	}
	out := stdout.String()
	for _, want := range []string{"dev", "api v1", "go1."} {
		if !strings.Contains(out, want) {
			t.Errorf("вывод version = %q, хотим содержать %q", out, want)
		}
	}
}

// TestOldHelperParamsExit2 — воспроизведение старого набора параметров
// UAC-запуска (без роли helper первым аргументом): диспетчер ролей уходит
// в default-ветку и возвращает код 2 — хэлпер не подключается (корневая
// причина живого сбоя W2, W2-ELEVATED-STATUS.md). Исправленный формирователь
// (windows.HelperParams) передаёт роль первой — см. helper_windows_test.go.
func TestOldHelperParamsExit2(t *testing.T) {
	var stderr bytes.Buffer
	if code := run([]string{"-socket", "127.0.0.1:9", "-token", "tok"}, &bytes.Buffer{}, &stderr); code != 2 {
		t.Errorf("старый набор параметров: код выхода = %d, хотим 2", code)
	}
}
