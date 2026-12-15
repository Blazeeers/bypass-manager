package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

// TestGoldenXrayConfigs — дифференциальная сверка с Python-эталоном
// (fixtures/legacy/gen_xray_goldens.py): структуры JSON совпадают, порядок
// ключей не значим, значим порядок списков (правила, outbounds, DNS).
func TestGoldenXrayConfigs(t *testing.T) {
	dir := filepath.Join("..", "..", "..", "..", "fixtures", "legacy", "expected", "xray")
	// Вход точно как в gen_xray_goldens.py (SERVER).
	server := Server{
		Name: "test", Host: "example.invalid", Port: 443,
		Outbound: map[string]any{"protocol": "vless", "settings": map[string]any{"vnext": []any{}}},
	}
	scenarios := map[string]Input{
		"xray-basic":    {Server: server, Port: 10810},
		"xray-all":      {Server: server, Port: 10810, RoutingMode: "all", DirectDomains: []string{"audit.example"}},
		"xray-tun":      {Server: server, Port: 10810, TunEnabled: true, UserRoutes: map[string]any{"direct.example": "direct"}},
		"xray-fallback": {Server: server, Port: 10810, StreamFallback: true, GameViaProxy: true},
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("золота нет (%s): %v", dir, err)
	}
	for _, entry := range entries {
		name := entry.Name()[:len(entry.Name())-len(".json")]
		input, ok := scenarios[name]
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
		built, err := BuildConfig(input)
		if err != nil {
			t.Fatalf("%s: BuildConfig: %v", name, err)
		}
		gotBytes, err := json.Marshal(built.Config)
		if err != nil {
			t.Fatal(err)
		}
		var got any
		if err := json.Unmarshal(gotBytes, &got); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s: структура расходится с Python-эталоном", name)
		}
	}
}
