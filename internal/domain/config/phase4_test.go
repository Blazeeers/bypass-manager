package config

import (
	"encoding/json"
	"strings"
	"testing"
)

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
