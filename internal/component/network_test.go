package component

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestBridgeLimits(t *testing.T) {
	for _, bad := range []string{"127.0.0.1", "0.0.0.0/0", "198.18.0.1", "169.254.1.1", "224.0.0.1", "::1", "not-an-ip", "10.0.0.1/24"} {
		if _, err := BridgeConfig("bypass-tun-demo", "192.0.2.1", 1080, []string{bad}); err == nil {
			t.Fatalf("accepted %q", bad)
		}
	}
	cfg, err := BridgeConfig("bypass-tun-demo", "192.0.2.1", 1080, []string{"192.0.2.2", "192.0.2.1"})
	if err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(cfg)
	if !strings.Contains(string(data), `"route_address":["192.0.2.1/32","192.0.2.2/32"]`) {
		t.Fatal(string(data))
	}
}

func TestRejectUnknownBinary(t *testing.T) {
	dir := t.TempDir()
	file := "xray"
	if runtime.GOOS == "windows" {
		file += ".exe"
	}
	if err := os.WriteFile(filepath.Join(dir, file), []byte("not the pinned binary"), 0755); err != nil {
		t.Fatal(err)
	}
	if _, err := Start(dir, "xray", nil); err == nil || !strings.Contains(err.Error(), "SHA-256") {
		t.Fatal(err)
	}
}
func TestRejectInvalidNode(t *testing.T) {
	dir := t.TempDir()
	for _, raw := range []string{
		`{"a":{"engine":"xray","probe":"http://user:pass@example.com","outbound":{"protocol":"freedom"}}}`,
		`{"a":{"engine":"sing-box","probe":"http://192.0.2.2","outbound":{"type":"direct"},"routes":["192.0.2.3"]}}`,
		`{"a":{"engine":"xray","probe":"http://192.0.2.1","outbound":{},"binary":"alt"}}`,
		`{"a":{"engine":"xray","probe":"http://192.0.2.1","outbound":{"protocol":"freedom"}}}{}`,
	} {
		if err := os.WriteFile(filepath.Join(dir, "nodes.json"), []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := Load(dir, "a"); err == nil {
			t.Fatal("expected invalid configuration")
		}
	}
}
