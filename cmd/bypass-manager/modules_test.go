package main

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	mod "github.com/Blazeeers/bypass-manager/contracts/modules/v1"
	"github.com/Blazeeers/bypass-manager/internal/modulestore"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestRegistryEngineSelection(t *testing.T) {
	for _, id := range []string{"xray", "sing-box"} {
		dir, pkg := t.TempDir(), t.TempDir()
		name := id
		if runtime.GOOS == "windows" {
			name += ".exe"
		}
		if _, err := engineDir("legacy", dir, id, true); err == nil {
			t.Fatal("managed fallback")
		}
		if got, err := engineDir("legacy", dir, id, false); err != nil || got != "legacy" {
			t.Fatal(got, err)
		}
		raw := []byte("fixture")
		m := mod.Manifest{Schema: 1, ID: id, Version: "1.0.0", Kind: mod.KindService, OS: runtime.GOOS, Arch: runtime.GOARCH, HostAPI: mod.APIRange{Min: 1, Max: 1}, ModuleAPI: 1, Entry: name, Files: []mod.FileEntry{{Path: name, Size: int64(len(raw)), SHA256: fmt.Sprintf("%x", sha256.Sum256(raw))}}}
		data, _ := json.Marshal(m)
		for file, content := range map[string][]byte{name: raw, "manifest.json": data} {
			if err := os.WriteFile(filepath.Join(pkg, file), content, 0600); err != nil {
				t.Fatal(err)
			}
		}
		s := modulestore.New(dir)
		if _, err := s.Install(pkg); err != nil {
			t.Fatal(err)
		}
		bin, err := engineDir("legacy", dir, id, true)
		if err != nil || bin != filepath.Join(dir, id) {
			t.Fatal(bin, err)
		}
		if err = s.Disable(id); err != nil {
			t.Fatal(err)
		}
		if _, err = engineDir("legacy", dir, id, false); err == nil {
			t.Fatal("disabled module bypassed")
		}
		if err = s.Enable(id); err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(filepath.Join(bin, name), []byte("altered"), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err = engineDir("legacy", dir, id, true); err == nil {
			t.Fatal("tampered module accepted")
		}
	}
}
