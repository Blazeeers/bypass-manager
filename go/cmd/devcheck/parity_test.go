package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const parityHeader = "id\tcategory\tname\tdescription\tsource_app\tsource_path\tsource_symbol\toses\texpected_behavior\tgo_location\tgo_plan_task\tport_status\ttest_status\tknown_divergences"

func parityRow(id, goLocation, portStatus, testStatus, divergences string) string {
	return strings.Join([]string{
		id, "format", "имя", "описание", "core", "src/x.py", "-", "linux;windows",
		"поведение", goLocation, "E08", portStatus, testStatus, divergences,
	}, "\t")
}

func writeParity(t *testing.T, rows ...string) (path, moduleDir string) {
	t.Helper()
	moduleDir = t.TempDir()
	// Демонстрационный пакет: go_location internal/demo существует.
	pkgDir := filepath.Join(moduleDir, "internal", "demo")
	if err := os.MkdirAll(pkgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pkgDir, "demo.go"), []byte("package demo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	path = filepath.Join(t.TempDir(), "parity.tsv")
	content := "# комментарий\n\n" + parityHeader + "\n" + strings.Join(rows, "\n") + "\n"
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return path, moduleDir
}

func TestParityValid(t *testing.T) {
	path, moduleDir := writeParity(t,
		parityRow("T-1", "internal/demo", "DONE", "TESTED", ""),
		parityRow("T-2", "internal/demo", "NOT_STARTED", "NOT_TESTED", ""),
		parityRow("T-3", "", "DIVERGENCE_OK", "NOT_TESTED", "ADR-017: расхождение согласовано"),
	)
	found, counts, err := checkParityFile(path, moduleDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(found) != 0 {
		t.Errorf("находок нет, хотим 0: %v", found)
	}
	if counts["DONE"] != 1 || counts["NOT_STARTED"] != 1 || counts["DIVERGENCE_OK"] != 1 {
		t.Errorf("счётчики: %v", counts)
	}
}

func TestParityProblemsCarryID(t *testing.T) {
	// Искусственно сломанная регистрация — находка с ID, даже если остальные
	// строки в порядке (приёмка E08).
	path, moduleDir := writeParity(t,
		parityRow("T-1", "internal/demo", "DONE", "TESTED", ""),
		parityRow("T-1", "internal/demo", "DONE", "TESTED", ""),    // повтор ID
		parityRow("T-2", "internal/missing", "DONE", "TESTED", ""), // нет каталога
		"T-3\tformat\tx", // обрезанная строка
		parityRow("T-4", "", "DIVERGENCE_OK", "NOT_TESTED", ""), // расхождение без объяснения
	)
	found, _, err := checkParityFile(path, moduleDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(found) != 4 {
		t.Fatalf("находок = %d, хотим 4: %v", len(found), found)
	}
	ids := map[string]bool{}
	for _, p := range found {
		ids[p.id] = true
	}
	for _, want := range []string{"T-1", "T-2", "T-3", "T-4"} {
		if !ids[want] {
			t.Errorf("находка без ID %s: %v", want, found)
		}
	}
}

func TestParityBadHeader(t *testing.T) {
	path := filepath.Join(t.TempDir(), "parity.tsv")
	if err := os.WriteFile(path, []byte("id\tname\nT-1\tx\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := checkParityFile(path, t.TempDir()); err == nil {
		t.Error("сломанный заголовок — ошибка")
	}
}
