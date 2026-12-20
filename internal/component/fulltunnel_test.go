package component

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// TestFullBridgeGolden — конфигурация полного туннеля сверяется с
// эталонным JSON (порядок ключей не значим, значим порядок списков).
func TestFullBridgeGolden(t *testing.T) {
	dir := filepath.Join("..", "..", "testdata", "component")
	scenarios := map[string]FullTunnel{
		"fulltunnel": {Name: "bypass-tun-full", ProxyPort: 1080,
			Exclude: []string{"10.0.0.0/8", "192.168.0.0/16", "127.0.0.0/8", "172.16.0.0/12", "198.18.0.0/30", "203.0.113.7"}},
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("золота нет (%s): %v", dir, err)
	}
	for _, entry := range entries {
		name := strings.TrimSuffix(strings.TrimSuffix(entry.Name(), ".json"), ".golden")
		f, ok := scenarios[name]
		if !ok {
			t.Errorf("нет Go-сценария для золота %s", name)
			continue
		}
		raw, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		var want any
		if err := json.Unmarshal(raw, &want); err != nil {
			t.Fatalf("%s: не разобрался: %v", name, err)
		}
		got, err := FullBridgeConfig(f)
		if err != nil {
			t.Fatalf("%s: FullBridgeConfig: %v", name, err)
		}
		gotBytes, err := json.Marshal(got)
		if err != nil {
			t.Fatal(err)
		}
		var gotAny any
		if err := json.Unmarshal(gotBytes, &gotAny); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(gotAny, want) {
			t.Errorf("%s: структура расходится с эталонным JSON", name)
		}
	}
}

// TestFullBridgeValidation — порт 1..65535, exclude — валидные CIDR/IP,
// имя как в BridgeConfig; голый адрес нормализуется в /32.
func TestFullBridgeValidation(t *testing.T) {
	base := FullTunnel{Name: "bypass-tun-x", ProxyPort: 1080}
	withPort := func(p int) FullTunnel { return FullTunnel{Name: base.Name, ProxyPort: p} }
	if _, err := FullBridgeConfig(withPort(0)); err == nil {
		t.Error("порт 0 принят")
	}
	if _, err := FullBridgeConfig(withPort(70000)); err == nil {
		t.Error("порт 70000 принят")
	}
	if _, err := FullBridgeConfig(FullTunnel{Name: "bad-name", ProxyPort: 1080}); err == nil {
		t.Error("невалидное имя принято")
	}
	if _, err := FullBridgeConfig(FullTunnel{Name: base.Name, ProxyPort: 1080, Exclude: []string{"not-an-ip"}}); err == nil {
		t.Error("невалидный exclude принят")
	}
	if _, err := FullBridgeConfig(FullTunnel{Name: base.Name, ProxyPort: 1080, Exclude: []string{"10.0.0.1/24"}}); err == nil {
		t.Error("незамаскированный CIDR принят")
	}
	cfg, err := FullBridgeConfig(FullTunnel{Name: base.Name, ProxyPort: 1080, Exclude: []string{"203.0.113.7", "203.0.113.7"}})
	if err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(cfg)
	if !strings.Contains(string(data), `"route_exclude_address":["203.0.113.7/32"]`) {
		t.Fatalf("голый адрес не нормализован в /32 и не продублирован: %s", data)
	}
}
