package testkit

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	mod "github.com/Blazeeers/bypass-manager/contracts/modules/v1"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// ModulePublisher creates a temporary trust anchor only in an isolated test profile.
func ModulePublisher(t *testing.T, profile string) func(string, string) {
	t.Helper()
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	kid := mod.KeyID(pub)
	raw, _ := json.Marshal(mod.RootSet{kid: pub})
	if err = os.WriteFile(filepath.Join(profile, "module-roots.json"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	return func(dir, nonce string) {
		raw, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
		if err != nil {
			t.Fatal(err)
		}
		m, err := mod.Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		e := mod.EntryFor(m, kid)
		for _, f := range m.Files {
			e.Size += f.Size
		}
		raw, err = mod.SignIndex(key, mod.Index{Schema: 1, Entries: []mod.IndexEntry{e}, Timestamp: time.Now().Unix(), KeyID: kid, Nonce: nonce})
		if err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(filepath.Join(dir, "index.json"), raw, 0600); err != nil {
			t.Fatal(err)
		}
	}
}
