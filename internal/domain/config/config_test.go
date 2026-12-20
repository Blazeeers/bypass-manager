package config

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

func testServer() Server {
	return Server{
		Name: "test", Host: "example.invalid", Port: 443,
		Outbound: map[string]any{"protocol": "vless", "settings": map[string]any{}},
	}
}

func rulesOf(t *testing.T, built BuiltConfig) []map[string]any {
	t.Helper()
	routing, ok := built.Config["routing"].(map[string]any)
	if !ok {
		t.Fatal("нет секции routing")
	}
	rules, ok := routing["rules"].([]map[string]any)
	if !ok {
		t.Fatalf("rules: %T", routing["rules"])
	}
	return rules
}

func outboundTag(r map[string]any) string {
	if tag, ok := r["outboundTag"].(string); ok {
		return tag
	}
	return ""
}

func ruleDomains(r map[string]any) []string {
	if doms, ok := r["domain"].([]string); ok {
		return doms
	}
	return nil
}

func TestBuildConfig_BlockedBasic(t *testing.T) {
	built, err := BuildConfig(Input{Server: testServer(), Port: 10810})
	if err != nil {
		t.Fatal(err)
	}
	if len(built.Warnings) != 0 {
		t.Errorf("неожиданные предупреждения: %v", built.Warnings)
	}
	outbounds := built.Config["outbounds"].([]map[string]any)
	// Маршрут по умолчанию — direct первым; block последним.
	if outbounds[0]["tag"] != "direct" {
		t.Errorf("первый outbound = %v, хотим direct", outbounds[0]["tag"])
	}
	if outbounds[1]["protocol"] != "vless" {
		t.Errorf("второй outbound = %v, хотим сервер", outbounds[1]["protocol"])
	}
	if outbounds[len(outbounds)-1]["tag"] != "block" {
		t.Errorf("последний outbound = %v, хотим block", outbounds[len(outbounds)-1]["tag"])
	}
	// Инбаунды: api (10085), in (10810), droute (10819).
	inbounds := built.Config["inbounds"].([]map[string]any)
	wantPorts := []int{10085, 10810, 10819}
	for i, want := range wantPorts {
		if inbounds[i]["port"] != want {
			t.Errorf("inbounds[%d].port = %v, хотим %d", i, inbounds[i]["port"], want)
		}
	}
	// Порядок правил: api, droute, verify, telegram, stream direct,
	// geoip:telegram, category-ru, geoip:ru, proxy-список, DoH-IP.
	rules := rulesOf(t, built)
	if len(rules) != 10 {
		t.Fatalf("правил = %d, хотим 10: %v", len(rules), rules)
	}
	if rules[0]["inboundTag"].([]string)[0] != "api" || outboundTag(rules[0]) != "api" {
		t.Errorf("правило 0: %v", rules[0])
	}
	if rules[1]["inboundTag"].([]string)[0] != "droute" || outboundTag(rules[1]) != "direct" {
		t.Errorf("droute по умолчанию direct: %v", rules[1])
	}
	if !contains(ruleDomains(rules[2]), "domain:"+VerifyHost) {
		t.Errorf("verify-правило: %v", rules[2])
	}
	if !contains(ruleDomains(rules[3]), "domain:api.telegram.org") {
		t.Errorf("telegram-правило: %v", rules[3])
	}
	if outboundTag(rules[4]) != "direct" || !contains(ruleDomains(rules[4]), "geosite:youtube") {
		t.Errorf("stream direct: %v", rules[4])
	}
	if ips, _ := rules[5]["ip"].([]string); !contains(ips, "geoip:telegram") {
		t.Errorf("geoip:telegram: %v", rules[5])
	}
	if !contains(ruleDomains(rules[6]), "geosite:category-ru") {
		t.Errorf("category-ru: %v", rules[6])
	}
	if ips, _ := rules[7]["ip"].([]string); !contains(ips, "geoip:ru") {
		t.Errorf("geoip:ru: %v", rules[7])
	}
	if outboundTag(rules[8]) != "proxy" || !contains(ruleDomains(rules[8]), "domain:instagram.com") {
		t.Errorf("proxy-список: %v", rules[8])
	}
	if ips, _ := rules[9]["ip"].([]string); !contains(ips, "1.1.1.1") {
		t.Errorf("DoH-IP: %v", rules[9])
	}
	// DNS: прямой резолвер с доменом сервера, затем DoH.
	dns := built.Config["dns"].(map[string]any)
	servers := dns["servers"].([]map[string]any)
	if servers[0]["address"] != DnsRuServer {
		t.Errorf("первый DNS-сервер: %v", servers[0])
	}
	if !contains(servers[0]["domains"].([]string), "domain:example.invalid") {
		t.Errorf("домен сервера в ru-списке: %v", servers[0]["domains"])
	}
	if len(servers) != 3 {
		t.Errorf("DNS-серверов = %d, хотим 3", len(servers))
	}
}

func TestBuildConfig_AllMode(t *testing.T) {
	built, err := BuildConfig(Input{
		Server: testServer(), Port: 10810, RoutingMode: "all",
		DirectDomains: []string{"audit.example"},
	})
	if err != nil {
		t.Fatal(err)
	}
	outbounds := built.Config["outbounds"].([]map[string]any)
	if outbounds[0]["protocol"] != "vless" {
		t.Errorf("в режиме all первый outbound — сервер: %v", outbounds[0])
	}
	// Аудит-direct в режиме all отключён; stream-правила нет (всё через VPN).
	for _, r := range rulesOf(t, built) {
		if contains(ruleDomains(r), "geosite:youtube") {
			t.Errorf("в all нет stream-правил: %v", r)
		}
		if contains(ruleDomains(r), "domain:audit.example") {
			t.Errorf("в all нет audit-direct: %v", r)
		}
	}
}

func TestBuildConfig_Tun(t *testing.T) {
	built, err := BuildConfig(Input{
		Server: testServer(), Port: 10810, TunEnabled: true,
		UserRoutes: map[string]any{"direct.example": "direct"},
	})
	if err != nil {
		t.Fatal(err)
	}
	routing := built.Config["routing"].(map[string]any)
	if routing["domainStrategy"] != "AsIs" {
		t.Errorf("TUN: domainStrategy = %v", routing["domainStrategy"])
	}
	outbounds := built.Config["outbounds"].([]map[string]any)
	if outbounds[0]["protocol"] != "vless" {
		t.Errorf("TUN: маршрут по умолчанию — proxy")
	}
	if outbounds[len(outbounds)-1]["tag"] != "dns" {
		t.Errorf("TUN: dns-outbound последний: %v", outbounds[len(outbounds)-1])
	}
	rules := rulesOf(t, built)
	// api первым, затем :53 → dns; пользовательский direct сброшен.
	if rules[0]["inboundTag"].([]string)[0] != "api" {
		t.Errorf("правило 0: %v", rules[0])
	}
	if rules[1]["port"] != "53" || outboundTag(rules[1]) != "dns" {
		t.Errorf("правило :53: %v", rules[1])
	}
	for _, r := range rules {
		if contains(ruleDomains(r), "domain:direct.example") {
			t.Errorf("TUN: пользовательский direct сброшен: %v", r)
		}
	}
	// Напрямлю — только private.
	foundPrivate := false
	for _, r := range rules {
		if outboundTag(r) == "direct" && contains(ruleDomains(r), "geosite:private") &&
			!contains(ruleDomains(r), "geosite:category-ru") {
			foundPrivate = true
		}
	}
	if !foundPrivate {
		t.Error("TUN: нет private-direct правила")
	}
}

func TestBuildConfig_PortConflict(t *testing.T) {
	built, err := BuildConfig(Input{Server: testServer(), Port: 10085})
	if err != nil {
		t.Fatal(err)
	}
	if len(built.Warnings) != 1 || !strings.Contains(built.Warnings[0], "конфликт портов") {
		t.Fatalf("предупреждение о конфликте: %v", built.Warnings)
	}
	inbounds := built.Config["inbounds"].([]map[string]any)
	if inbounds[1]["port"] != 10086 {
		t.Errorf("in-порт сдвинут на %v, хотим 10086", inbounds[1]["port"])
	}
}

func TestBuildConfig_InvalidPorts(t *testing.T) {
	if _, err := BuildConfig(Input{Server: testServer(), Port: 0}); err == nil {
		t.Error("port=0 должен отвергаться")
	}
	if _, err := BuildConfig(Input{Server: testServer(), Port: 70000}); err == nil {
		t.Error("port=70000 должен отвергаться")
	}
	if _, err := BuildConfig(Input{Server: testServer(), Port: 10810, DroutePort: 70000}); err == nil {
		t.Error("droute_port=70000 должен отвергаться")
	}
	if _, err := BuildConfig(Input{Port: 10810}); err == nil {
		t.Error("сервер без outbound должен отвергаться")
	}
}

func TestBuildConfig_UserRoutesV2(t *testing.T) {
	other := Server{
		Name: "other", Host: "other.invalid", Port: 443,
		Outbound: map[string]any{"protocol": "trojan"},
	}
	built, err := BuildConfig(Input{
		Server: testServer(), Port: 10810,
		UserRoutes: map[string]any{
			"direct.example": "direct",
			"proxy.example":  map[string]any{"route": "proxy", "server": "other"},
			"ghost.example":  map[string]any{"route": "proxy", "server": "ghost"},
		},
		Servers: []Server{other},
	})
	if err != nil {
		t.Fatal(err)
	}
	// Неизвестный сервер — предупреждение, не падение.
	foundGhostWarning := false
	for _, w := range built.Warnings {
		if strings.Contains(w, "ghost") && strings.Contains(w, "не найден") {
			foundGhostWarning = true
		}
	}
	if !foundGhostWarning {
		t.Errorf("предупреждение о ghost: %v", built.Warnings)
	}
	// Extra outbound с устойчивым тегом — между сервером и block.
	outbounds := built.Config["outbounds"].([]map[string]any)
	if outbounds[2]["protocol"] != "trojan" || !strings.HasPrefix(outbounds[2]["tag"].(string), "proxy-other-") {
		t.Errorf("extra outbound: %v", outbounds[2])
	}
	if outbounds[3]["tag"] != "block" {
		t.Errorf("block после extra: %v", outbounds[3])
	}
	// Пользовательские правила: direct выше, proxy со своим тегом.
	rules := rulesOf(t, built)
	var directRule, taggedProxy bool
	for _, r := range rules {
		if outboundTag(r) == "direct" && contains(ruleDomains(r), "domain:direct.example") {
			directRule = true
		}
		if strings.HasPrefix(outboundTag(r), "proxy-other-") &&
			contains(ruleDomains(r), "domain:proxy.example") {
			taggedProxy = true
		}
	}
	if !directRule {
		t.Error("нет direct-правила пользователя")
	}
	if !taggedProxy {
		t.Error("нет proxy-правила со своим тегом")
	}
}

func TestBuildConfig_DiscordRouting(t *testing.T) {
	// zapret (по умолчанию): discord-домены из extra/priority вычищаются.
	built, err := BuildConfig(Input{
		Server: testServer(), Port: 10810,
		ExtraDomains:         []string{"discord.com", "example.com"},
		PriorityProxyDomains: []string{"discord.gg"},
	})
	if err != nil {
		t.Fatal(err)
	}
	proxyRule := rulesOf(t, built)[len(rulesOf(t, built))-2] // proxy-список перед DoH
	if contains(ruleDomains(proxyRule), "domain:discord.com") {
		t.Errorf("discord вычищен из extra при zapret: %v", proxyRule)
	}
	if !contains(ruleDomains(proxyRule), "domain:example.com") {
		t.Errorf("example.com остался: %v", proxyRule)
	}
	// discord_via=vpn: Discord уходит в прокси (в proxy-список).
	built, err = BuildConfig(Input{
		Server: testServer(), Port: 10810, DiscordVia: "vpn",
	})
	if err != nil {
		t.Fatal(err)
	}
	rules := rulesOf(t, built)
	foundDiscordProxy := false
	for _, r := range rules {
		if outboundTag(r) == "proxy" && contains(ruleDomains(r), "geosite:discord") {
			foundDiscordProxy = true
		}
	}
	if !foundDiscordProxy {
		t.Error("discord_via=vpn: Discord не в прокси-списке")
	}
}

func TestBuildConfig_StreamFallback(t *testing.T) {
	built, err := BuildConfig(Input{
		Server: testServer(), Port: 10810, StreamViaProxy: true, DiscordViaProxy: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	rules := rulesOf(t, built)
	for _, r := range rules {
		if outboundTag(r) == "direct" &&
			(contains(ruleDomains(r), "geosite:youtube") || contains(ruleDomains(r), "geosite:discord")) {
			t.Errorf("fallback: группы не должны идти напрямую: %v", r)
		}
	}
	// Discord fallback does not affect the game inbound.
	if rules[1]["inboundTag"].([]string)[0] != "droute" || outboundTag(rules[1]) != "direct" {
		t.Errorf("droute в fallback: %v", rules[1])
	}
}

// TestBuildConfig_Deterministic — повторные сборки одного входа
// семантически совпадают: порядок списков детерминирован, ключи
// сортируются (Q4-P04, детерминизм нормализации).
func TestBuildConfig_Deterministic(t *testing.T) {
	input := Input{
		Server: testServer(), Port: 10810, RoutingMode: "all",
		DirectDomains: []string{"b.example", "a.example"},
		UserRoutes:    map[string]any{"z.example": "direct", "y.example": "proxy"},
	}
	a, err := BuildConfig(input)
	if err != nil {
		t.Fatal(err)
	}
	b, err := BuildConfig(input)
	if err != nil {
		t.Fatal(err)
	}
	ja, err := json.Marshal(a.Config)
	if err != nil {
		t.Fatal(err)
	}
	jb, err := json.Marshal(b.Config)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(ja, jb) {
		t.Errorf("повторные сборки расходятся:\n%s\n%s", ja, jb)
	}
}

func TestServerTag(t *testing.T) {
	s := Server{Name: "Сервер Germany", Host: "example.invalid", Port: 443}
	tag1 := serverTag(s)
	tag2 := serverTag(s)
	if tag1 != tag2 {
		t.Fatalf("тег недетерминирован: %s vs %s", tag1, tag2)
	}
	if !strings.HasPrefix(tag1, "proxy-germany-") {
		t.Errorf("кириллица схлопнулась в хост-слаг? %s", tag1)
	}
	// Ссылка меняет тег, порядок правил — нет.
	s.Link = "vless://x@example.invalid:443"
	if serverTag(s) == tag1 {
		t.Error("другая ссылка — другой тег")
	}
}

func TestNormaliseModes(t *testing.T) {
	if NormaliseRoutingMode("ALL") != "all" || NormaliseRoutingMode("мусор") != "blocked" ||
		NormaliseRoutingMode("") != "blocked" {
		t.Error("NormaliseRoutingMode")
	}
	if NormaliseDiscordVia("VPN") != "vpn" || NormaliseDiscordVia("") != "zapret" {
		t.Error("NormaliseDiscordVia")
	}
}

func contains(items []string, value string) bool {
	for _, item := range items {
		if item == value {
			return true
		}
	}
	return false
}
