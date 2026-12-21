package storage

import (
	"os"
	"path/filepath"
	"testing"
)

// FuzzCacheLoad — декодер кеша reachability не паникует на произвольных байтах
// (план §9.9); битый/чужой формат — ошибка, не паника.
func FuzzCacheLoad(f *testing.F) {
	f.Add([]byte(`{"version":1,"entries":[]}`))
	f.Add([]byte(`{"version":999}`))
	f.Add([]byte(`{битый`))
	f.Add([]byte(`{"version":1,"entries":[{"key_hmac":"a","state":"direct_ok","last_good_ms":1}]}`))
	f.Fuzz(func(t *testing.T, data []byte) {
		dir := t.TempDir()
		c := NewReachabilityCache(dir, []byte("k"))
		path := filepath.Join(dir, "reachability.v1.json")
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
		_, _ = c.Load() // не паникует; ошибки допустимы
	})
}
