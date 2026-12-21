package daemon

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/domain/config"
	"github.com/Blazeeers/bypass-manager/internal/domain/routing"
	"github.com/Blazeeers/bypass-manager/internal/protocol"
)

func applyCatalogPatch(t *testing.T, s *Server, op string, value map[string]any) *protocol.Error {
	t.Helper()
	st, err := s.store.Load()
	if err != nil {
		t.Fatal(err)
	}
	_, e := s.dispatch("settings.patch", map[string]any{
		"operation_id":        op,
		"patch":               map[string]any{"service_catalog": value},
		"expected_config_rev": json.Number(strconv.Itoa(int(st.Revision))),
	})
	return e
}

func applyPatch(t *testing.T, s *Server, op string, patch map[string]any) *protocol.Error {
	t.Helper()
	st, err := s.store.Load()
	if err != nil {
		t.Fatal(err)
	}
	_, e := s.dispatch("settings.patch", map[string]any{
		"operation_id":        op,
		"patch":               patch,
		"expected_config_rev": json.Number(strconv.Itoa(int(st.Revision))),
	})
	return e
}

func stateGroups(t *testing.T, s *Server) map[string]any {
	t.Helper()
	out, e := s.dispatch("routing.state", map[string]any{})
	if e != nil {
		t.Fatal(e)
	}
	groups, _ := out["groups"].(map[string]any)
	return groups
}

func routeFor(t *testing.T, s *Server, id string) (config.ServiceRoute, bool) {
	t.Helper()
	st, err := s.store.Load()
	if err != nil {
		t.Fatal(err)
	}
	in, err := s.buildRoutingInput(st, initialRouting(st))
	if err != nil {
		t.Fatal(err)
	}
	for _, sr := range in.ServiceRoutes {
		if sr.ID == id {
			return sr, true
		}
	}
	return config.ServiceRoute{}, false
}

func containsDomain(list []string, domain string) bool {
	for _, d := range list {
		if d == domain {
			return true
		}
	}
	return false
}

func configDomainOutbound(t *testing.T, in *config.Input, domain string) string {
	t.Helper()
	in.Port = 10810
	in.Server = config.Server{Name: "test", Host: "example.invalid", Port: 443,
		Outbound: map[string]any{"protocol": "vless", "settings": map[string]any{"vnext": []any{}}}}
	built, err := config.BuildConfig(*in)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(built.Config["routing"])
	var section struct {
		Rules []struct {
			Outbound string   `json:"outboundTag"`
			Domain   []string `json:"domain"`
		} `json:"rules"`
	}
	if err := json.Unmarshal(raw, &section); err != nil {
		t.Fatal(err)
	}
	for _, r := range section.Rules {
		for _, d := range r.Domain {
			if strings.HasSuffix(d, ":"+domain) || d == domain {
				return r.Outbound
			}
		}
	}
	return ""
}

func TestServiceCatalogDemoChainThroughSettings(t *testing.T) {
	s, _, restarts := plannerServer(t)
	s.SetDPIController(&fakeDPI{observed: "running"})
	now := time.Now()
	plannerNow(s, now)
	s.routingTick()
	groups := stateGroups(t, s)
	if groups["demo_media"] != "zapret" || groups["youtube"] != "zapret" {
		t.Fatalf("до патча: %v", groups)
	}
	if e := applyCatalogPatch(t, s, "op-cat-demo-vpn", map[string]any{
		"version": 1,
		"groups":  []any{map[string]any{"id": "demo_media", "ordered_paths": []any{"vpn"}}},
	}); e != nil {
		t.Fatal(e)
	}
	plannerNow(s, now.Add(10*time.Second))
	s.routingTick()
	groups = stateGroups(t, s)
	if groups["demo_media"] != "vpn" {
		t.Errorf("demo_media после патча = %v, хотим vpn", groups["demo_media"])
	}
	if groups["youtube"] != "zapret" || groups["discord"] != "zapret" {
		t.Errorf("старые группы изменились: %v", groups)
	}
	if *restarts == 0 {
		t.Errorf("reconfigure не вызван после смены каталога")
	}
	sr, ok := routeFor(t, s, "demo_media")
	if !ok || sr.Path != "proxy" || !containsDomain(sr.Domains, "demo.invalid") {
		t.Errorf("ServiceRoute demo_media = %+v, ok=%v", sr, ok)
	}
	st, _ := s.store.Load()
	in, err := s.buildRoutingInput(st, initialRouting(st))
	if err != nil {
		t.Fatal(err)
	}
	if got := configDomainOutbound(t, in, "demo.invalid"); got != "proxy" {
		t.Errorf("BuildConfig demo.invalid → %q, хотим proxy", got)
	}
	// settings.get отдаёт нормализованный эффективный каталог.
	out, e := s.dispatch("settings.get", map[string]any{"keys": []any{"service_catalog"}})
	if e != nil {
		t.Fatal(e)
	}
	settingsOut, _ := out["settings"].(map[string]any)
	catMap, _ := settingsOut["service_catalog"].(map[string]any)
	if catMap["version"] != float64(1) || catMap["revision"] == "" {
		t.Errorf("settings.get service_catalog = %v", catMap)
	}

	// Возврат к встроенной цепочке. Группа, применённая через vpn,
	// возвращается на zapret только при свежей ok-пробе direct/zapret.
	if e := applyCatalogPatch(t, s, "op-cat-demo-back", map[string]any{
		"version": 1,
		"groups":  []any{map[string]any{"id": "demo_media", "ordered_paths": []any{"zapret", "vpn"}, "fallback": "vpn"}},
	}); e != nil {
		t.Fatal(e)
	}
	seedHealth(t, s, now.Add(120*time.Second), map[string]any{"id": "demo_media", "path": "direct", "state": "ok", "at_ms": now.Add(120 * time.Second).UnixMilli()})
	plannerNow(s, now.Add(120*time.Second))
	s.routingTick()
	groups = stateGroups(t, s)
	if groups["demo_media"] != "zapret" {
		t.Errorf("demo_media после возврата = %v, хотим zapret", groups["demo_media"])
	}
	sr, ok = routeFor(t, s, "demo_media")
	if !ok || sr.Path != "direct" {
		t.Errorf("ServiceRoute demo_media после возврата = %+v", sr)
	}

	// Цепочка direct тоже применяется без пересборки.
	if e := applyCatalogPatch(t, s, "op-cat-demo-direct", map[string]any{
		"version": 1,
		"groups":  []any{map[string]any{"id": "demo_media", "ordered_paths": []any{"direct"}}},
	}); e != nil {
		t.Fatal(e)
	}
	plannerNow(s, now.Add(240*time.Second))
	s.routingTick()
	if groups = stateGroups(t, s); groups["demo_media"] != "direct" {
		t.Errorf("demo_media direct = %v", groups["demo_media"])
	}
}

func TestServiceCatalogNewGroupRouting(t *testing.T) {
	s, _, _ := plannerServer(t)
	s.SetDPIController(&fakeDPI{observed: "running"})
	now := time.Now()
	plannerNow(s, now)
	s.routingTick()
	if e := applyCatalogPatch(t, s, "op-cat-custom", map[string]any{
		"version": 1,
		"groups": []any{map[string]any{
			"id":            "custom",
			"name":          "Custom",
			"class":         "stream",
			"matchers":      map[string]any{"domains": []any{"custom.example"}},
			"ordered_paths": []any{"vpn"},
		}},
	}); e != nil {
		t.Fatal(e)
	}
	plannerNow(s, now.Add(10*time.Second))
	s.routingTick()
	groups := stateGroups(t, s)
	if groups["custom"] != "vpn" {
		t.Errorf("custom = %v, хотим vpn", groups["custom"])
	}
	if groups["youtube"] != "zapret" || groups["discord"] != "zapret" || groups["demo_media"] != "zapret" {
		t.Errorf("старые группы изменились: %v", groups)
	}
	sr, ok := routeFor(t, s, "custom")
	if !ok || sr.Path != "proxy" || !containsDomain(sr.Domains, "custom.example") {
		t.Errorf("ServiceRoute custom = %+v, ok=%v", sr, ok)
	}
	st, _ := s.store.Load()
	in, err := s.buildRoutingInput(st, initialRouting(st))
	if err != nil {
		t.Fatal(err)
	}
	if got := configDomainOutbound(t, in, "custom.example"); got != "proxy" {
		t.Errorf("BuildConfig custom.example → %q, хотим proxy", got)
	}
	demo, ok := routeFor(t, s, "demo_media")
	if !ok || demo.Path != "direct" {
		t.Errorf("demo_media изменилась: %+v", demo)
	}
}

func TestServiceCatalogInvalidRejectedWithoutSave(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	bad := []struct {
		name string
		val  map[string]any
	}{
		{"неизвестный механизм", map[string]any{"version": 1, "groups": []any{
			map[string]any{"id": "demo_media", "ordered_paths": []any{"shell"}}}}},
		{"shell-команда", map[string]any{"version": 1, "groups": []any{
			map[string]any{"id": "evil", "class": "stream", "matchers": map[string]any{"domains": []any{"evil.example"}}, "ordered_paths": []any{"vpn; rm -rf /"}}}}},
		{"пустой id", map[string]any{"version": 1, "groups": []any{
			map[string]any{"id": "", "matchers": map[string]any{"domains": []any{"x.example"}}, "ordered_paths": []any{"vpn"}}}}},
		{"пустой ordered_paths", map[string]any{"version": 1, "groups": []any{
			map[string]any{"id": "x", "matchers": map[string]any{"domains": []any{"x.example"}}, "ordered_paths": []any{}}}}},
		{"мусорный matcher", map[string]any{"version": 1, "groups": []any{
			map[string]any{"id": "x", "matchers": map[string]any{"domains": []any{"http://bad domain"}}, "ordered_paths": []any{"vpn"}}}}},
		{"лишнее поле", map[string]any{"version": 1, "groups": []any{
			map[string]any{"id": "x", "matchers": map[string]any{"domains": []any{"x.example"}}, "ordered_paths": []any{"vpn"}, "exec": "whoami"}}}},
		{"удаление legacy", map[string]any{"version": 1, "remove": []any{"youtube"}}},
	}
	for i, tc := range bad {
		e := applyCatalogPatch(t, s, "op-cat-bad-"+strconv.Itoa(i), tc.val)
		if e == nil || e.Kind != protocol.KindInvalidParams {
			t.Errorf("%s: ошибка = %v, хотим INVALID_PARAMS", tc.name, e)
		}
		if err := routing.ValidateKey("service_catalog", tc.val); err == nil {
			t.Errorf("%s: ValidateKey принял значение", tc.name)
		}
	}
	st, err := s.store.Load()
	if err != nil {
		t.Fatal(err)
	}
	if st.Revision != 0 {
		t.Errorf("ревизия изменилась: %d", st.Revision)
	}
	if _, ok := st.Data["service_catalog"]; ok {
		t.Errorf("service_catalog сохранён после ошибок валидации")
	}
}

func TestServiceCatalogLegacyCompatibility(t *testing.T) {
	s, _, _ := plannerServer(t)
	s.SetDPIController(&fakeDPI{observed: "running"})
	now := time.Now()
	plannerNow(s, now)
	s.routingTick()
	if e := applyPatch(t, s, "op-legacy-keys", map[string]any{
		"youtube_via_vpn": true,
		"discord_via":     "vpn",
		"telegram_mode":   "xray",
	}); e != nil {
		t.Fatal(e)
	}
	plannerNow(s, now.Add(10*time.Second))
	s.routingTick()
	groups := stateGroups(t, s)
	if groups["youtube"] != "vpn" || groups["discord"] != "vpn" || groups["telegram"] != "xray" {
		t.Fatalf("legacy-ключи: %v", groups)
	}
	if groups["demo_media"] != "zapret" {
		t.Errorf("demo_media изменилась от legacy-ключей: %v", groups["demo_media"])
	}
	st, _ := s.store.Load()
	in, err := s.buildRoutingInput(st, initialRouting(st))
	if err != nil {
		t.Fatal(err)
	}
	if !in.StreamViaProxy || !in.DiscordViaProxy || in.DiscordVia != "vpn" {
		t.Errorf("legacy config.Input = %+v", in)
	}
	// Старый профиль с путём vpn продолжает управлять youtube.
	if e := applyPatch(t, s, "op-legacy-profile", map[string]any{
		"youtube_via_vpn": false,
		"discord_via":     "zapret",
		"routing_profiles": map[string]any{
			"legacy": map[string]any{"rules": []any{
				map[string]any{"service": "youtube", "path": "vpn"},
			}},
		},
		"routing_active": "legacy",
	}); e != nil {
		t.Fatal(e)
	}
	plannerNow(s, now.Add(70*time.Second))
	s.routingTick()
	groups = stateGroups(t, s)
	if groups["youtube"] != "vpn" || groups["discord"] != "zapret" || groups["telegram"] != "xray" {
		t.Fatalf("routing_profiles: %v", groups)
	}
	st, _ = s.store.Load()
	if settings := routing.SettingsFrom(st.Data); !settings.YouTubeViaVPN || settings.TelegramMode != "xray" {
		t.Errorf("SettingsFrom = %+v", settings)
	}
}

func TestServiceCatalogReplacesBoundStream(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if e := applyCatalogPatch(t, s, "replace-stream", map[string]any{"groups": []any{
		map[string]any{"id": "youtube", "ordered_paths": []any{"vpn"}, "matchers": map[string]any{"domains": []any{"override.example"}}},
	}}); e != nil {
		t.Fatal(e)
	}
	st, err := s.store.Load()
	if err != nil {
		t.Fatal(err)
	}
	in, err := s.buildRoutingInput(st, initialRouting(st))
	if err != nil {
		t.Fatal(err)
	}
	if got := configDomainOutbound(t, in, "override.example"); got != "proxy" {
		t.Fatal(got)
	}
	if got := configDomainOutbound(t, in, "youtube.com"); got != "" {
		t.Fatalf("old matcher still routes through %s", got)
	}
	sr, ok := routeFor(t, s, "youtube")
	if !ok {
		t.Fatal("missing service")
	}
	rules := config.CompileSingServiceRules(sr, sr.Path)
	if len(rules) != 1 || rules[0]["outbound"] != "proxy" {
		t.Fatal(rules)
	}
}
