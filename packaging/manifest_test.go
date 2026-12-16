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

// TestPackageAB — две различающиеся сборки A и B с манифестами; чтение
// пакета из чистого каталога без исходников (Q4-U01).
func TestPackageAB(t *testing.T) {
	// Пакет: содержимое в каталоге pkg, манифест рядом (состав точен —
	// манифест не входит в проверяемый каталог).
	build := func(version, buildID string, payload []byte) string {
		dir := t.TempDir()
		pkg := filepath.Join(dir, "pkg")
		files := map[string][]byte{
			"bin/bypass-manager.exe": payload,
			"data/defaults.json":     []byte(`{"schema":1}`),
		}
		m := BuildManifest("windows", "amd64", version, buildID, []int{1}, []int{1}, files)
		for path, data := range files {
			full := filepath.Join(pkg, filepath.FromSlash(path))
			os.MkdirAll(filepath.Dir(full), 0o755)
			if err := os.WriteFile(full, data, 0o644); err != nil {
				t.Fatal(err)
			}
		}
		raw, err := m.Encode()
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "manifest.json"), raw, 0o644); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	dirA := build("1.0.0", "build-a", []byte("core-build-A"))
	dirB := build("1.1.0", "build-b", []byte("core-build-B-longer"))

	// Чтение из чистого каталога: манифест + валидация состава.
	var versions []string
	for _, dir := range []string{dirA, dirB} {
		raw, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
		if err != nil {
			t.Fatal(err)
		}
		m, err := Decode(raw)
		if err != nil {
			t.Fatal(err)
		}
		if err := ValidateManifest(m, filepath.Join(dir, "pkg")); err != nil {
			t.Errorf("%s: %v", dir, err)
		}
		versions = append(versions, m.Version)
		if m.BuildID == "" || len(m.Files) != 2 {
			t.Errorf("%s: неполный манифест: %+v", dir, m)
		}
	}
	// Сборки различаются: версии и манифесты.
	if versions[0] == versions[1] {
		t.Errorf("сборки не различаются: %v", versions)
	}
	rawA, _ := os.ReadFile(filepath.Join(dirA, "manifest.json"))
	rawB, _ := os.ReadFile(filepath.Join(dirB, "manifest.json"))
	if string(rawA) == string(rawB) {
		t.Error("манифесты A и B совпадают")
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
