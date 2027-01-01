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

// TestNodeConfigInboundType — инбаунд-вход: sing-box — mixed (SOCKS5+HTTP,
// порт становится системным прокси Windows), xray — socks.
func TestNodeConfigInboundType(t *testing.T) {
	sb := Node{Engine: "sing-box", Outbound: json.RawMessage(`{"type":"direct"}`)}
	cfg := sb.Config(1089).(map[string]any)
	in := cfg["inbounds"].([]any)[0].(map[string]any)
	if in["type"] != "mixed" {
		t.Errorf("sing-box type = %v, хотим mixed", in["type"])
	}
	if in["listen_port"] != 1089 {
		t.Errorf("sing-box listen_port = %v, хотим 1089", in["listen_port"])
	}
	if in["listen"] != "127.0.0.1" {
		t.Errorf("sing-box listen = %v, хотим 127.0.0.1", in["listen"])
	}
	xr := Node{Engine: "xray", Outbound: json.RawMessage(`{"protocol":"freedom"}`)}
	cfg = xr.Config(1080).(map[string]any)
	in = cfg["inbounds"].([]any)[0].(map[string]any)
	if in["protocol"] != "socks" {
		t.Errorf("xray protocol = %v, хотим socks", in["protocol"])
	}
	if in["port"] != 1080 {
		t.Errorf("xray port = %v, хотим 1080", in["port"])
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
	// Отрицательный тест SHA-256 не зависит от архитектуры хоста.
	if _, err := startForArch("amd64", runtime.GOOS, dir, "xray", nil); err == nil || !strings.Contains(err.Error(), "SHA-256") {
		t.Fatal(err)
	}
}

func TestLinuxARM64RejectUnknownBinary(t *testing.T) {
	dir := t.TempDir()
	for _, engine := range []string{"xray", "sing-box"} {
		if err := os.WriteFile(filepath.Join(dir, engine), []byte("invalid"), 0755); err != nil {
			t.Fatal(err)
		}
		if _, err := startForArch("arm64", "linux", dir, engine, nil); err == nil || !strings.Contains(err.Error(), "SHA-256") {
			t.Fatalf("%s: %v", engine, err)
		}
	}
}

func TestRejectUnsupportedArch(t *testing.T) {
	// Проверка архитектуры — до файла/хеша: файл можно не создавать.
	_, err := startForArch("arm64", "windows", t.TempDir(), "xray", nil)
	if err == nil || !strings.Contains(err.Error(), "unsupported") {
		t.Fatalf("arm64: %v, хотим отказ по архитектуре/component", err)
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
