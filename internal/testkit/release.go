package testkit

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/update/verify"
	"github.com/Blazeeers/bypass-manager/packaging"
)

// SignedRelease creates a fresh trust root for a disposable test profile.
func SignedRelease(t *testing.T, profile, active, candidate, release, from, to string) string {
	t.Helper()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	for dir, v := range map[string]string{active: from, candidate: to} {
		files := map[string][]byte{}
		entries, err := os.ReadDir(dir)
		must(err)
		for _, e := range entries {
			if e.Name() == "manifest.json" || e.Name() == "checksums.txt" {
				continue
			}
			data, err := os.ReadFile(filepath.Join(dir, e.Name()))
			must(err)
			files[e.Name()] = data
		}
		_, err = packaging.WritePackage(dir, v, "fixture", files)
		must(err)
	}
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	must(err)
	updates := filepath.Join(profile, "updates")
	must(os.MkdirAll(updates, 0700))
	root, err := json.Marshal(map[string]string{verify.KeyID(pub): base64.StdEncoding.EncodeToString(pub)})
	must(err)
	must(os.WriteFile(filepath.Join(updates, "root.json"), root, 0600))
	payload, err := os.ReadFile(filepath.Join(candidate, "manifest.json"))
	must(err)
	signed, err := verify.Sign(priv, verify.Metadata{Version: to, MinAPI: 1, PayloadHash: verify.Checksum(payload), PayloadSize: int64(len(payload)), Nonce: release, Timestamp: time.Now().Unix(), KeyID: verify.KeyID(pub)})
	must(err)
	path := filepath.Join(updates, "metadata.json")
	must(os.WriteFile(path, signed, 0600))
	return path
}
