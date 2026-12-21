package config

import (
	"encoding/json"
	"strings"
	"testing"
)

// Фаза 3: tun_full сохраняет строгий запрет пользовательского direct,
// tun_split оставляет direct по правилам (единый планировщик).
func TestTunSplitKeepsPolicyDirect(t *testing.T) {
	server := Server{
		Name: "test", Host: "example.invalid", Port: 443,
		Outbound: map[string]any{"protocol": "vless", "settings": map[string]any{"vnext": []any{}}},
	}
	build := func(split bool) string {
		built, err := BuildConfig(Input{
			Server: server, Port: 10810, TunEnabled: true, TunSplit: split,
			UserRoutes: map[string]any{"direct.example": "direct"},
		})
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := json.Marshal(built.Config)
		return string(raw)
	}
	if full := build(false); strings.Contains(full, "direct.example") {
		t.Errorf("tun_full добавил пользовательский direct.example")
	}
	if split := build(true); !strings.Contains(split, "direct.example") {
		t.Errorf("tun_split потерял правило direct.example")
	}
}

// Приёмка 4: удалённый из каталога домен не возвращается в Xray через
// legacy geosite-список, когда есть решение каталога (ServiceRoutes).
func TestCatalogDecisionDoesNotReaddRemovedGeosite(t *testing.T) {
	server := Server{
		Name: "test", Host: "example.invalid", Port: 443,
		Outbound: map[string]any{"protocol": "vless", "settings": map[string]any{"vnext": []any{}}},
	}
	built, err := BuildConfig(Input{
		Server: server, Port: 10810,
		ServiceRoutes: []ServiceRoute{{ID: "youtube", Domains: []string{"video.example"}, Path: "proxy"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(built.Config)
	blob := string(raw)
	if strings.Contains(blob, "geosite:youtube") {
		t.Errorf("geosite:youtube вернулся в конфиг после удаления домена")
	}
	if !strings.Contains(blob, "video.example") {
		t.Errorf("новый домен группы не попал в прокси-правила")
	}
}
