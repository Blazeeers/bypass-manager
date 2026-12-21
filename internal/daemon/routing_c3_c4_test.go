package daemon

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/domain/config"
	krouting "github.com/Blazeeers/bypass-manager/internal/kernel/routing"
	"github.com/Blazeeers/bypass-manager/internal/storage"
)

// stripGroupTimestamps — состояние групп без таймстампов (LastSuccess/
// Mismatch/Cooldown): их сдвигает время следующего такта.
func stripGroupTimestamps(gs krouting.GroupStates) krouting.GroupStates {
	out := make(krouting.GroupStates, len(gs))
	for id, st := range gs {
		st.LastSuccessMS = 0
		st.MismatchMS = 0
		st.CooldownUntilMS = 0
		out[id] = st
	}
	return out
}

func testConfigServer() config.Server {
	return config.Server{
		Name: "test", Host: "example.invalid", Port: 443,
		Outbound: map[string]any{"protocol": "vless", "settings": map[string]any{"vnext": []any{}}},
	}
}

// TestC3LegacyBudgetMigrationRestartIdempotent — бюджет старого формата
// (только last_* + mismatch_since_ms) мигрирует в Groups, тик решает по
// группам; новый планировщик на тех же данных даёт то же решение;
// повторный такт не меняет Groups/legacy-поля (кроме таймстампов);
// удаление groups из JSON даёт ту же миграцию; legacy-поля равны выводу
// адаптера LegacyView.
func TestC3LegacyBudgetMigrationRestartIdempotent(t *testing.T) {
	s, _, restarts := plannerServer(t)
	s.SetDPIController(&fakeDPI{observed: "running"})
	now := time.Now()
	plannerNow(s, now)
	patchSetting(t, s, "op-c3-mig-settings", map[string]any{"youtube_via_vpn": true})
	legacy := `{"last_youtube_vpn":false,"last_discord_vpn":false,"last_user_youtube":false,"last_user_discord":false,"mismatch_since_ms":0}`
	if _, err := s.routingStore().Save(func(st *storage.State) { st.Data["plan"] = legacy }); err != nil {
		t.Fatal(err)
	}
	s.routingTick()
	b := s.loadPlanBudget()
	if len(b.Groups) == 0 {
		t.Fatal("Groups не заполнены миграцией/тиком")
	}
	if b.GroupsVersion != routingGroupsVersion {
		t.Errorf("groups_version = %d, хотим %d", b.GroupsVersion, routingGroupsVersion)
	}
	if got := b.Groups["youtube"]; got.Applied != "vpn" || got.Desired != "vpn" {
		t.Errorf("youtube state = %+v, хотим Applied=Desired=vpn", got)
	}
	if got := b.Groups["discord"].Applied; got != "zapret" {
		t.Errorf("discord.Applied = %q, хотим zapret", got)
	}
	if !b.LastYouTubeVPN || b.LastDiscordVPN {
		t.Errorf("legacy-снимок = (%v,%v), хотим (true,false)", b.LastYouTubeVPN, b.LastDiscordVPN)
	}
	if *restarts != 1 {
		t.Fatalf("reconfigure = %d, хотим 1 (намерение пользователя сразу)", *restarts)
	}
	st, err := s.store.Load()
	if err != nil {
		t.Fatal(err)
	}
	in := s.buildKernelInput(st)
	var view krouting.Decision
	krouting.LegacyView(&view, in, b.Groups)
	if view.YouTubeViaVPN != b.LastYouTubeVPN || view.DiscordViaVPN != b.LastDiscordVPN || view.MismatchSinceMS != b.MismatchSinceMS {
		t.Errorf("legacy-поля бюджета (%v,%v,%d) != адаптер (%v,%v,%d)",
			b.LastYouTubeVPN, b.LastDiscordVPN, b.MismatchSinceMS,
			view.YouTubeViaVPN, view.DiscordViaVPN, view.MismatchSinceMS)
	}

	// Повторный такт: состояние стабильно, кроме таймстампов.
	plannerNow(s, now.Add(time.Second))
	s.routingTick()
	b2 := s.loadPlanBudget()
	if !reflect.DeepEqual(stripGroupTimestamps(b.Groups), stripGroupTimestamps(b2.Groups)) {
		t.Fatalf("повторный такт изменил Groups:\nбыло  %+v\nстало %+v", b.Groups, b2.Groups)
	}
	if b2.LastYouTubeVPN != b.LastYouTubeVPN || b2.LastDiscordVPN != b.LastDiscordVPN ||
		b2.LastUserYouTube != b.LastUserYouTube || b2.LastUserDiscord != b.LastUserDiscord ||
		b2.MismatchSinceMS != b.MismatchSinceMS {
		t.Errorf("повторный такт изменил legacy-поля: %+v -> %+v", b, b2)
	}
	if *restarts != 1 {
		t.Errorf("повторный такт пересобрал движок: %d", *restarts)
	}

	// Новый сервер/планировщик на тех же данных (Data["plan"]) даёт то же решение.
	s2, _, restarts2 := plannerServer(t)
	s2.SetDPIController(&fakeDPI{observed: "running"})
	plannerNow(s2, now)
	patchSetting(t, s2, "op-c3-mig-settings", map[string]any{"youtube_via_vpn": true})
	raw, err := json.Marshal(b2)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s2.routingStore().Save(func(st *storage.State) { st.Data["plan"] = string(raw) }); err != nil {
		t.Fatal(err)
	}
	s2.routingTick()
	groups1 := stateGroups(t, s)
	if groups2 := stateGroups(t, s2); !reflect.DeepEqual(groups1, groups2) {
		t.Fatalf("новый планировщик дал другое решение: %v != %v", groups2, groups1)
	}
	if *restarts2 != 0 {
		t.Errorf("новый планировщик без изменений пересобрал движок: %d", *restarts2)
	}

	// Удаление groups из JSON — миграция даёт то же состояние/решение.
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil {
		t.Fatal(err)
	}
	delete(obj, "groups")
	delete(obj, "groups_version")
	withoutGroups, err := json.Marshal(obj)
	if err != nil {
		t.Fatal(err)
	}
	s3, _, _ := plannerServer(t)
	s3.SetDPIController(&fakeDPI{observed: "running"})
	plannerNow(s3, now)
	patchSetting(t, s3, "op-c3-mig-settings", map[string]any{"youtube_via_vpn": true})
	if _, err := s3.routingStore().Save(func(st *storage.State) { st.Data["plan"] = string(withoutGroups) }); err != nil {
		t.Fatal(err)
	}
	s3.routingTick()
	if groups3 := stateGroups(t, s3); !reflect.DeepEqual(groups1, groups3) {
		t.Fatalf("миграция без groups дала другое решение: %v != %v", groups3, groups1)
	}
	b3 := s3.loadPlanBudget()
	if len(b3.Groups) == 0 || !reflect.DeepEqual(stripGroupTimestamps(b2.Groups), stripGroupTimestamps(b3.Groups)) {
		t.Errorf("миграция без groups дала другое состояние:\nбыло  %+v\nстало %+v", b2.Groups, b3.Groups)
	}
}

// TestC3LegacyFieldsDoNotBypassPolicy — устаревший last_youtube_vpn=true
// при Groups["youtube"].Applied="zapret" не меняет решение и не запускает
// reconfigure; legacy-снимок приводится к состоянию групп адаптером.
func TestC3LegacyFieldsDoNotBypassPolicy(t *testing.T) {
	s, _, restarts := plannerServer(t)
	s.SetDPIController(&fakeDPI{observed: "running"})
	now := time.Now()
	plannerNow(s, now)
	s.routingTick()
	b := s.loadPlanBudget()
	if len(b.Groups) == 0 || b.Groups["youtube"].Applied != "zapret" {
		t.Fatalf("исходное состояние: %+v", b)
	}
	b.LastYouTubeVPN, b.LastUserYouTube = true, true
	b.LastDiscordVPN, b.LastUserDiscord = true, true
	s.savePlanBudget(b)
	plannerNow(s, now.Add(time.Second))
	s.routingTick()
	if *restarts != 0 {
		t.Fatalf("устаревшие legacy-поля запустили reconfigure: %d", *restarts)
	}
	groups := stateGroups(t, s)
	if groups["youtube"] != "zapret" || groups["discord"] != "zapret" {
		t.Fatalf("решение изменилось от legacy-полей: %v", groups)
	}
	b = s.loadPlanBudget()
	if b.LastYouTubeVPN || b.LastDiscordVPN {
		t.Errorf("legacy-снимок не приведён к группам: %+v", b)
	}
}

// TestC4DecisionsApiXraySingBoxCaptureAgree — каталог с заменённым
// matcher'ом youtube-группы (video.example): решение API, правила Xray,
// правила sing-box и bypass системного прокси дают один путь для
// video.example; youtube.com нигде нет.
func TestC4DecisionsApiXraySingBoxCaptureAgree(t *testing.T) {
	s, sp, _ := plannerServer(t)
	s.SetDPIController(&fakeDPI{observed: "running"})
	now := time.Now()
	plannerNow(s, now)
	if e := applyCatalogPatch(t, s, "op-c4-youtube", map[string]any{
		"version": 1,
		"groups": []any{map[string]any{
			"id":            "youtube",
			"ordered_paths": []any{"zapret", "vpn"},
			"matchers":      map[string]any{"domains": []any{"video.example"}},
		}},
	}); e != nil {
		t.Fatal(e)
	}
	s.routingTick()

	// 1) Решение планировщика (API routing.state + советник).
	d, ok := s.routingAdvisorLast()
	if !ok {
		t.Fatal("нет решения планировщика")
	}
	if d.Groups["youtube"] != "zapret" || d.Reasons["youtube"] != "ok" {
		t.Fatalf("decision youtube = %q (%q), хотим zapret/ok", d.Groups["youtube"], d.Reasons["youtube"])
	}
	if got := stateGroups(t, s)["youtube"]; got != "zapret" {
		t.Fatalf("routing.state groups.youtube = %v, хотим zapret", got)
	}

	// 2) Xray и sing-box из одного config.Input.
	st, err := s.store.Load()
	if err != nil {
		t.Fatal(err)
	}
	in, err := s.buildRoutingInput(st, s.effectiveRouting(st))
	if err != nil {
		t.Fatal(err)
	}
	if !in.CatalogAuthoritative {
		t.Error("CatalogAuthoritative = false, хотим true")
	}
	in.Port = 10810
	in.Server = testConfigServer()
	built, err := config.BuildConfig(*in)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(built.Config["routing"])
	if err != nil {
		t.Fatal(err)
	}
	var xraySection struct {
		Rules []struct {
			Outbound string   `json:"outboundTag"`
			Domain   []string `json:"domain"`
		} `json:"rules"`
	}
	if err := json.Unmarshal(raw, &xraySection); err != nil {
		t.Fatal(err)
	}
	xrayOutbound := map[string]string{}
	for _, rule := range xraySection.Rules {
		for _, dom := range rule.Domain {
			for _, domain := range []string{"video.example", "youtube.com"} {
				if dom == domain || dom == "domain:"+domain || dom == "full:"+domain {
					xrayOutbound[domain] = rule.Outbound
				}
			}
		}
	}
	if xrayOutbound["video.example"] != "direct" {
		t.Errorf("Xray video.example → %q, хотим direct (%v)", xrayOutbound["video.example"], xrayOutbound)
	}
	if tag, ok := xrayOutbound["youtube.com"]; ok {
		t.Errorf("Xray youtube.com вернулся: %s", tag)
	}
	if strings.Contains(string(mustJSONBytes(t, built.Config)), "youtube.com") ||
		strings.Contains(string(mustJSONBytes(t, built.Config)), "geosite:youtube") {
		t.Error("Xray-конфиг содержит youtube.com/geosite:youtube после замены matcher'а")
	}

	singOutbound := ""
	var singDomains []string
	var singBlob strings.Builder
	for _, sr := range in.ServiceRoutes {
		if sr.ID != "youtube" {
			continue
		}
		rules := config.CompileSingServiceRules(sr, sr.Path)
		if len(rules) == 0 {
			for _, domain := range sr.Domains {
				singDomains = append(singDomains, domain)
				if domain == "video.example" {
					singOutbound = sr.Path
				}
			}
			continue
		}
		for _, rule := range rules {
			singBlob.WriteString(string(mustJSONBytes(t, rule)))
			out, _ := rule["outbound"].(string)
			domains, _ := rule["domain"].([]string)
			for _, domain := range domains {
				singDomains = append(singDomains, domain)
				if domain == "video.example" {
					singOutbound = out
				}
			}
		}
	}
	if singOutbound != "direct" {
		t.Errorf("sing-box video.example → %q (домены %v), хотим direct", singOutbound, singDomains)
	}
	if strings.Contains(singBlob.String(), "youtube.com") {
		t.Errorf("sing-box правила содержат youtube.com: %s", singBlob.String())
	}

	// 3) Bypass системного прокси (фейковый порт).
	obs, err := sp.Read()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(obs.Bypass, "video.example") {
		t.Errorf("bypass не содержит video.example: %q", obs.Bypass)
	}
	if strings.Contains(obs.Bypass, "youtube.com") {
		t.Errorf("bypass содержит youtube.com: %q", obs.Bypass)
	}
}

func mustJSONBytes(t *testing.T, value any) []byte {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// TestC4RemovedDomainNotResurrectedByFallback — удалённый из группы домен
// не возвращается резервным legacy-списком ни в Xray, ни в sing-box, ни в
// bypass при CatalogAuthoritative=true; без флага внешние вызовы получают
// прежнее поведение.
func TestC4RemovedDomainNotResurrectedByFallback(t *testing.T) {
	// 1) BuildConfig напрямую.
	sr := config.ServiceRoute{ID: "youtube", Domains: []string{"video.example"}, Path: "proxy"}
	built, err := config.BuildConfig(config.Input{
		Server: testConfigServer(), Port: 10810,
		StreamViaProxy: true, DiscordViaProxy: true,
		CatalogAuthoritative: true,
		ServiceRoutes:        []config.ServiceRoute{sr},
	})
	if err != nil {
		t.Fatal(err)
	}
	blob := string(mustJSONBytes(t, built.Config))
	if strings.Contains(blob, "youtube.com") || strings.Contains(blob, "geosite:youtube") {
		t.Error("CatalogAuthoritative: youtube.com/geosite:youtube вернулся в Xray-конфиг")
	}
	if !strings.Contains(blob, "video.example") {
		t.Error("CatalogAuthoritative: домен группы video.example потерян")
	}
	legacy, err := config.BuildConfig(config.Input{
		Server: testConfigServer(), Port: 10810, StreamViaProxy: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(mustJSONBytes(t, legacy.Config)), "youtube.com") {
		t.Error("без CatalogAuthoritative старое поведение внешних вызовов утрачено")
	}

	// 2) Демон в полном туннеле: ServiceRoutes пуст, CatalogStreams=false;
	// авторитетный каталог не даёт подмешать legacy-списки.
	s, sp, _ := plannerServer(t)
	s.SetDPIController(&fakeDPI{observed: "running"})
	now := time.Now()
	plannerNow(s, now)
	if e := applyCatalogPatch(t, s, "op-c4-removed", map[string]any{
		"version": 1,
		"groups": []any{map[string]any{
			"id":            "youtube",
			"ordered_paths": []any{"zapret", "vpn"},
			"matchers":      map[string]any{"domains": []any{"video.example"}},
		}},
	}); e != nil {
		t.Fatal(e)
	}
	patchSetting(t, s, "op-c4-tun", map[string]any{"tun_enabled": true})
	s.routingTick()
	st, err := s.store.Load()
	if err != nil {
		t.Fatal(err)
	}
	in, err := s.buildRoutingInput(st, s.effectiveRouting(st))
	if err != nil {
		t.Fatal(err)
	}
	if !in.CatalogAuthoritative || len(in.ServiceRoutes) != 0 {
		t.Fatalf("tun_full: authoritative=%v routes=%d, хотим true/0", in.CatalogAuthoritative, len(in.ServiceRoutes))
	}
	in.Port = 10810
	in.Server = testConfigServer()
	built, err = config.BuildConfig(*in)
	if err != nil {
		t.Fatal(err)
	}
	blob = string(mustJSONBytes(t, built.Config))
	if strings.Contains(blob, "youtube.com") || strings.Contains(blob, "geosite:youtube") {
		t.Error("tun_full: youtube.com/geosite:youtube вернулся в Xray-конфиг резервным списком")
	}
	if strings.Contains(string(mustJSONBytes(t, in.ServiceRoutes)), "youtube.com") {
		t.Error("sing-box вход содержит youtube.com")
	}
	obs, err := sp.Read()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(obs.Bypass, "youtube.com") {
		t.Errorf("bypass содержит youtube.com: %q", obs.Bypass)
	}
}

// TestC1PlannerAppliesUserGroupRename — пользовательская группа с тремя
// путями (zapret → tgws → vpn) проходит через планировщик; переименование
// ID не ломает reconfigure.
func TestC1PlannerAppliesUserGroupRename(t *testing.T) {
	s, _, restarts := plannerServer(t)
	s.SetDPIController(&fakeDPI{observed: "stopped"})
	s.SetTgwsController(fakeTgws{observed: "running"})
	now := time.Now()
	plannerNow(s, now)
	group := func(id string) map[string]any {
		return map[string]any{
			"id": id, "name": "Custom", "class": "stream",
			"matchers":      map[string]any{"domains": []any{"gamma.example"}},
			"ordered_paths": []any{"zapret", "tgws", "vpn"},
			"fallback":      "vpn",
		}
	}
	if e := applyCatalogPatch(t, s, "op-c1-add", map[string]any{"version": 1, "groups": []any{group("stream_gamma")}}); e != nil {
		t.Fatal(e)
	}
	s.routingTick()
	if got := stateGroups(t, s)["stream_gamma"]; got != "tgws" {
		t.Fatalf("stream_gamma = %v, хотим tgws (zapret off, tgws on)", got)
	}
	// Слой каталога декларативен: новая группа с тем же содержимым и новым
	// ID заменяет прежнюю.
	if e := applyCatalogPatch(t, s, "op-c1-rename", map[string]any{
		"version": 1,
		"groups":  []any{group("stream_delta")},
	}); e != nil {
		t.Fatal(e)
	}
	plannerNow(s, now.Add(5*time.Second))
	s.routingTick()
	groups := stateGroups(t, s)
	if _, ok := groups["stream_gamma"]; ok {
		t.Fatalf("старый ID остался после переименования: %v", groups)
	}
	if groups["stream_delta"] != "tgws" {
		t.Fatalf("stream_delta = %v, хотим tgws", groups["stream_delta"])
	}
	if *restarts == 0 {
		t.Fatal("reconfigure не вызван после переименования группы")
	}
	d, ok := s.routingAdvisorLast()
	if !ok || d.Groups["stream_delta"] != "tgws" || d.Reasons["stream_delta"] != "zapret_off" {
		t.Fatalf("decision stream_delta = %+v", d)
	}
	sr, ok := routeFor(t, s, "stream_delta")
	if !ok || sr.Path != "direct" || !containsDomain(sr.Domains, "gamma.example") {
		t.Fatalf("ServiceRoute stream_delta = %+v, ok=%v", sr, ok)
	}
}
