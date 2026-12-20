package modulestore

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	mod "github.com/Blazeeers/bypass-manager/contracts/modules/v1"
	"os"
	"path/filepath"
	"testing"
)

func BenchmarkVerify16MiB(b *testing.B) {
	dir := b.TempDir()
	data := make([]byte, 16<<20)
	m := mod.Manifest{Schema: 1, ID: "diag", Version: "1.0.0", Kind: mod.KindOneshot, OS: "linux", Arch: "amd64", HostAPI: mod.APIRange{Min: 1, Max: 1}, ModuleAPI: 1, Entry: "diag", Provides: []string{"diag.feat"}, Files: []mod.FileEntry{{Path: "diag", Size: int64(len(data)), SHA256: fmt.Sprintf("%x", sha256.Sum256(data))}}}
	raw, err := json.Marshal(m)
	if err != nil {
		b.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(dir, "diag"), data, 0700); err != nil {
		b.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(dir, "manifest.json"), raw, 0600); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.SetBytes(int64(len(data)))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if err := ValidatePackage(dir); err != nil {
			b.Fatal(err)
		}
	}
}
func TestCopySizeChange(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "input")
	if err := os.WriteFile(src, []byte("abc"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, size := range []int64{2, 4} {
		if copyFile(src, filepath.Join(dir, fmt.Sprint(size)), size) == nil {
			t.Fatal("size mismatch")
		}
	}
}
