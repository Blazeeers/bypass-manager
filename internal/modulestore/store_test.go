package modulestore

// Тесты локального реестра модулей (M04.6): установка с проверкой digest,
// отклонение подмены/битого манифеста/переустановки, удаление, включение/
// отключение, список.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	mod "github.com/Blazeeers/bypass-manager/contracts/modules/v1"
)

// makePackage — валидный пакет модуля в dir: файл bin/<id> + manifest.json.
func makePackage(t *testing.T, dir, id string) {
	t.Helper()
	content := []byte("module binary content for " + id)
	sum := sha256.Sum256(content)
	digest := hex.EncodeToString(sum[:])
	if err := os.MkdirAll(filepath.Join(dir, "bin"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "bin", id), content, 0o700); err != nil {
		t.Fatal(err)
	}
	m := mod.Manifest{
		Schema: 1, ID: id, Version: "1.0.0", Kind: mod.KindOneshot,
		OS: runtime.GOOS, Arch: runtime.GOARCH, HostAPI: mod.APIRange{Min: 1, Max: 1},
		ModuleAPI: 1, Entry: "bin/" + id,
		Provides: []string{id + ".feat"},
		Files:    []mod.FileEntry{{Path: "bin/" + id, SHA256: digest, Size: int64(len(content))}},
	}
	raw, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "manifest.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestInstallRemove(t *testing.T) {
	pkg := t.TempDir()
	makePackage(t, pkg, "diag")
	store := New(t.TempDir())
	e, err := store.Install(pkg)
	if err != nil {
		t.Fatal(err)
	}
	if e.State != StateInstalled || e.Manifest.ID != "diag" {
		t.Errorf("entry = %+v", e)
	}
	// Повторная установка того же ID отклоняется.
	if _, err := store.Install(pkg); err == nil {
		t.Error("переустановка без remove должна отклоняться")
	}
	if err := store.Remove("diag"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Get("diag"); err == nil {
		t.Error("после remove модуль должен отсутствовать")
	}
}

func TestInstallDigestMismatch(t *testing.T) {
	pkg := t.TempDir()
	makePackage(t, pkg, "diag")
	// Подмена файла пакета (digest не совпадёт с манифестом).
	if err := os.WriteFile(filepath.Join(pkg, "bin", "diag"), []byte("tampered"), 0o700); err != nil {
		t.Fatal(err)
	}
	store := New(t.TempDir())
	if _, err := store.Install(pkg); err == nil {
		t.Error("подмена файла (digest) должна отклоняться")
	}
}

func TestInstallBadManifest(t *testing.T) {
	pkg := t.TempDir()
	makePackage(t, pkg, "diag")
	// Битый манифест (невалидная версия).
	raw, _ := os.ReadFile(filepath.Join(pkg, "manifest.json"))
	var m map[string]any
	json.Unmarshal(raw, &m)
	m["version"] = "1.0"
	bad, _ := json.Marshal(m)
	os.WriteFile(filepath.Join(pkg, "manifest.json"), bad, 0o600)
	store := New(t.TempDir())
	if _, err := store.Install(pkg); err == nil {
		t.Error("битый манифест должен отклоняться")
	}
}

func TestEnableDisable(t *testing.T) {
	pkg := t.TempDir()
	makePackage(t, pkg, "diag")
	store := New(t.TempDir())
	if _, err := store.Install(pkg); err != nil {
		t.Fatal(err)
	}
	if err := store.Disable("diag"); err != nil {
		t.Fatal(err)
	}
	e, _ := store.Get("diag")
	if e.State != StateDisabled {
		t.Errorf("state = %q, хотим disabled", e.State)
	}
	if err := store.Enable("diag"); err != nil {
		t.Fatal(err)
	}
	e, _ = store.Get("diag")
	if e.State != StateInstalled {
		t.Errorf("state = %q, хотим installed", e.State)
	}
	// Отключение отсутствующего модуля — ошибка.
	if err := store.Disable("ghost"); err == nil {
		t.Error("отключение отсутствующего модуля должно давать ошибку")
	}
}

func TestList(t *testing.T) {
	store := New(t.TempDir())
	for _, id := range []string{"b", "a"} {
		pkg := t.TempDir()
		makePackage(t, pkg, id)
		if _, err := store.Install(pkg); err != nil {
			t.Fatal(err)
		}
	}
	entries, err := store.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 || entries[0].Manifest.ID != "a" || entries[1].Manifest.ID != "b" {
		t.Errorf("list = %+v, хотим [a b] (сортировка)", entries)
	}
}

func TestRunnable(t *testing.T) {
	pkg := t.TempDir()
	makePackage(t, pkg, "diag")
	store := New(t.TempDir())
	if _, err := store.Install(pkg); err != nil {
		t.Fatal(err)
	}
	entry, err := store.Runnable("diag")
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Base(entry) != "diag" {
		t.Errorf("entry = %q, хотим bin/diag", entry)
	}
	// Отключён → ошибка.
	if err := store.Disable("diag"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Runnable("diag"); err == nil {
		t.Error("Runnable отключённого модуля должен давать ошибку")
	}
	// Не установлен → ошибка.
	if _, err := store.Runnable("ghost"); err == nil {
		t.Error("Runnable отсутствующего модуля должен давать ошибку")
	}
}
