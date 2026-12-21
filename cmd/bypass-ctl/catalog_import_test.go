package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCatalogImportRollbackArgs(t *testing.T) {
	bad := [][]string{
		{"catalog", "import"},
		{"catalog", "import", "-data-dir", "x"},
		{"catalog", "import", "-data-dir", "x", "-operation-id", "o"},
		{"catalog", "import", "-data-dir", "x", "-operation-id", "o", "-file", filepath.Join(t.TempDir(), "missing.json")},
		{"catalog", "rollback"},
		{"catalog", "rollback", "-data-dir", "x"},
		{"catalog", "rollback", "-data-dir", "x", "-operation-id", "o", "лишнее"},
	}
	for _, args := range bad {
		var out, errb bytes.Buffer
		if code := run(args, &out, &errb); code != exitArgs {
			t.Errorf("%v: код %d, хотим %d (stderr %q)", args, code, exitArgs, errb.String())
		}
	}
	for _, want := range []string{"catalog import", "catalog rollback", "service_catalog.import"} {
		if !strings.Contains(usageText, want) {
			t.Errorf("справка не документирует %q", want)
		}
	}

	// Корректный `catalog import` разбирает пакет из файла и упирается в
	// недоступный демон (значит, аргументы приняты до dial).
	dir := t.TempDir()
	pkgFile := filepath.Join(dir, "pkg.json")
	pkgJSON := `{"format_version":1,"catalog_version":2,"publisher":"p","revision":"r","key_id":"k","payload":{"version":1,"groups":[]},"sha256":"00","signature":"00"}`
	if err := os.WriteFile(pkgFile, []byte(pkgJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	dataDir, _, params, code := parseCatalogImportArgs("import", []string{
		"-data-dir", "x", "-operation-id", "op-imp", "-file", pkgFile, "-expected-rev", "4",
	}, &bytes.Buffer{})
	if code != exitOK || dataDir != "x" || params["operation_id"] != "op-imp" || params["action"] != "import" {
		t.Fatalf("import params = %v (код %d)", params, code)
	}
	pkg, ok := params["package"].(map[string]any)
	if !ok || pkg["catalog_version"] == nil {
		t.Fatalf("package = %#v", params["package"])
	}
	if rev, ok := params["expected_config_rev"].(json.Number); !ok || rev.String() != "4" {
		t.Fatalf("expected_config_rev = %#v", params["expected_config_rev"])
	}

	_, _, params, code = parseCatalogImportArgs("rollback", []string{"-data-dir", "x", "-operation-id", "op-rb"}, &bytes.Buffer{})
	if code != exitOK || params["action"] != "rollback" || params["operation_id"] != "op-rb" {
		t.Fatalf("rollback params = %v (код %d)", params, code)
	}
	if _, has := params["package"]; has {
		t.Fatalf("rollback не должен нести package: %v", params)
	}
	if _, has := params["expected_config_rev"]; has {
		t.Fatalf("без -expected-rev ревизия не передаётся: %v", params)
	}
	var out, errb bytes.Buffer
	if code := run([]string{"catalog", "import", "-data-dir", t.TempDir(), "-operation-id", "o", "-file", pkgFile}, &out, &errb); code != exitDaemonDown {
		t.Errorf("валидный catalog import без демона: код %d, хотим %d (stderr %q)", code, exitDaemonDown, errb.String())
	}
	if code := run([]string{"catalog", "rollback", "-data-dir", t.TempDir(), "-operation-id", "o"}, &out, &errb); code != exitDaemonDown {
		t.Errorf("валидный catalog rollback без демона: код %d, хотим %d", code, exitDaemonDown)
	}
}
