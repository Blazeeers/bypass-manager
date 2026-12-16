//go:build windows

package windows

import "testing"

// TestLaunchHelperElevatedParams — UAC-запуск передаёт "runas" + путь хэлпера
// + аргументы канала (-socket/-token); успех при коде > 32.
func TestLaunchHelperElevatedParams(t *testing.T) {
	orig := shellExecuteW
	defer func() { shellExecuteW = orig }()
	var gotVerb, gotFile, gotParams string
	shellExecuteW = func(verb, file, params string) uintptr {
		gotVerb, gotFile, gotParams = verb, file, params
		return 42 // > 32 — успех
	}
	if err := LaunchHelperElevated(`C:\kit\bypass-manager.exe`, "127.0.0.1:9", "tok123"); err != nil {
		t.Fatal(err)
	}
	if gotVerb != "runas" {
		t.Errorf("verb = %q, хотим runas", gotVerb)
	}
	if gotFile != `C:\kit\bypass-manager.exe` {
		t.Errorf("file = %q", gotFile)
	}
	if gotParams != "-socket 127.0.0.1:9 -token tok123" {
		t.Errorf("params = %q", gotParams)
	}
}

// TestLaunchHelperElevatedDenied — отказ UAC (код <= 32, включая отказ
// владельца в prompt) — ошибка, без ложного успеха.
func TestLaunchHelperElevatedDenied(t *testing.T) {
	orig := shellExecuteW
	defer func() { shellExecuteW = orig }()
	shellExecuteW = func(verb, file, params string) uintptr { return 5 } // <= 32 — отказ
	if err := LaunchHelperElevated("helper.exe", "127.0.0.1:9", "tok"); err == nil {
		t.Error("отказ UAC должен возвращать ошибку")
	}
}

// TestLaunchHelperElevatedValidation — пустые аргументы — ошибка до запуска.
func TestLaunchHelperElevatedValidation(t *testing.T) {
	orig := shellExecuteW
	defer func() { shellExecuteW = orig }()
	called := false
	shellExecuteW = func(verb, file, params string) uintptr { called = true; return 42 }
	if err := LaunchHelperElevated("", "127.0.0.1:9", "tok"); err == nil {
		t.Error("пустой путь — ошибка")
	}
	if err := LaunchHelperElevated("helper.exe", "", "tok"); err == nil {
		t.Error("пустой адрес — ошибка")
	}
	if err := LaunchHelperElevated("helper.exe", "127.0.0.1:9", ""); err == nil {
		t.Error("пустой токен — ошибка")
	}
	if called {
		t.Error("запуск не должен вызываться при невалидных аргументах")
	}
}
