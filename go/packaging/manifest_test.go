package packaging

import (
	"os"
	"path/filepath"
	"testing"
)

func TestBuildAndValidate(t *testing.T) {
	files := map[string][]byte{
		"bin/bypass-manager.exe": []byte("core-binary"),
		"bin/bypass-updater.exe": []byte("updater-binary"),
		"data/manifest.json":     []byte("{}"),
	}
	m := BuildManifest("windows", "amd64", "2.0.0", "build-42",
		[]int{1}, []int{2}, files)
	if len(m.Files) != 3 {
		t.Fatalf("файлов = %d", len(m.Files))
	}
	// Детерминизм: пути отсортированы.
	if m.Files[0].Path != "bin/bypass-manager.exe" || m.Files[1].Path != "bin/bypass-updater.exe" {
		t.Errorf("порядок файлов: %v", m.Files)
	}
	root := t.TempDir()
	for path, data := range files {
		full := filepath.Join(root, filepath.FromSlash(path))
		os.MkdirAll(filepath.Dir(full), 0o755)
		os.WriteFile(full, data, 0o644)
	}
	if err := ValidateManifest(m, root); err != nil {
		t.Errorf("валидный комплект: %v", err)
	}
	// Round-trip JSON.
	raw, err := m.Encode()
	if err != nil {
		t.Fatal(err)
	}
	got, err := Decode(raw)
	if err != nil {
		t.Fatal(err)
	}
	if got.Version != m.Version || len(got.Files) != len(m.Files) {
		t.Errorf("round-trip: %+v", got)
	}
}

func TestValidateTampered(t *testing.T) {
	files := map[string][]byte{"bin/app.exe": []byte("original")}
	m := BuildManifest("windows", "amd64", "2.0.0", "build-1", []int{1}, []int{2}, files)
	root := t.TempDir()
	os.MkdirAll(filepath.Join(root, "bin"), 0o755)
	os.WriteFile(filepath.Join(root, "bin", "app.exe"), []byte("tampered!"), 0o644)
	if err := ValidateManifest(m, root); err == nil {
		t.Error("подмена файла должна отвергаться")
	}
}

func TestValidateExtraFile(t *testing.T) {
	files := map[string][]byte{"bin/app.exe": []byte("x")}
	m := BuildManifest("windows", "amd64", "2.0.0", "build-1", []int{1}, []int{2}, files)
	root := t.TempDir()
	os.MkdirAll(filepath.Join(root, "bin"), 0o755)
	os.WriteFile(filepath.Join(root, "bin", "app.exe"), []byte("x"), 0o644)
	os.WriteFile(filepath.Join(root, "bin", "extra.dll"), []byte("y"), 0o644)
	if err := ValidateManifest(m, root); err == nil {
		t.Error("лишний файл должен отвергаться (состав точен)")
	}
}

func TestValidateIncomplete(t *testing.T) {
	m := Manifest{}
	if err := ValidateManifest(m, t.TempDir()); err == nil {
		t.Error("неполный манифест должен отвергаться")
	}
	m2 := BuildManifest("windows", "amd64", "2.0.0", "b", []int{1}, []int{2}, nil)
	if err := ValidateManifest(m2, t.TempDir()); err == nil {
		t.Error("пустой список файлов должен отвергаться")
	}
}
