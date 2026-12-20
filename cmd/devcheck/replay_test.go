package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTraceReplay(t *testing.T) {
	raw, err := os.ReadFile("testdata/session.json")
	if err != nil {
		t.Fatal(err)
	}
	for i, data := range []string{string(raw), strings.Replace(string(raw), "starting", "PRIVATE_MARKER", 1), strings.Replace(string(raw), "worker_ready", "PRIVATE_MARKER", 1)} {
		p := filepath.Join(t.TempDir(), "trace.json")
		if err := os.WriteFile(p, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		var b bytes.Buffer
		if code := run([]string{"replay", "-file", p}, &b, &b); code != i || strings.Contains(b.String(), "PRIVATE_MARKER") || (i == 1 && !strings.Contains(b.String(), "step 1 ")) {
			t.Fatalf("%d: %d %s", i, code, b.String())
		}
	}
}
