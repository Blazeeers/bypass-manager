package packaging

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// TestWritePackageQR16 — артефакты выпуска: файлы, манифест и контрольные
// суммы согласованы; манифест валиден для текущей платформы.
func TestWritePackageQR16(t *testing.T) {
	dir := t.TempDir()
	files := map[string][]byte{
		"bin/bypass-manager": []byte("core-binary"),
		"bin/bypass-ctl":     []byte("ctl-binary"),
		"bin/bypass-updater": []byte("updater-binary"),
	}
	m, err := WritePackage(dir, "1.2.3", "build-qr16", files)
	if err != nil {
		t.Fatal(err)
	}
	if m.Platform != runtime.GOOS || m.Arch != runtime.GOARCH {
		t.Fatalf("платформа манифеста = %s/%s", m.Platform, m.Arch)
	}
	if m.Version != "1.2.3" || m.BuildID != "build-qr16" {
		t.Fatalf("манифест = %+v", m)
	}
	// Файлы записаны.
	for path, data := range files {
		got, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(path)))
		if err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		if string(got) != string(data) {
			t.Fatalf("%s: содержимое изменено", path)
		}
	}
	// checksums.txt совпадает с sha256 файлов (ValidateManifest рассчитан на
	// каталог только с payload; здесь метаданные лежат рядом с файлами).
	sums, err := os.ReadFile(filepath.Join(dir, "checksums.txt"))
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range m.Files {
		data := files[entry.Path]
		sum := sha256.Sum256(data)
		want := hex.EncodeToString(sum[:])
		if entry.SHA256 != want {
			t.Fatalf("%s: манифест sha256 %s != %s", entry.Path, entry.SHA256, want)
		}
		line := want + "  " + entry.Path + "\n"
		if !strings.Contains(string(sums), line) {
			t.Fatalf("checksums.txt не содержит %q", line)
		}
	}
	// manifest.json читается и совпадает с манифестом.
	raw, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	var decoded Manifest
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.Version != m.Version || len(decoded.Files) != len(m.Files) {
		t.Fatalf("manifest.json не совпадает: %+v", decoded)
	}
}
