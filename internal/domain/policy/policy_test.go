package policy

import (
	"reflect"
	"testing"
)

// ---- версии ----

func TestVersionKey(t *testing.T) {
	cases := []struct {
		text string
		want []int
	}{
		{"1.10.0", []int{1, 10}}, // хвостовой ноль срезан
		{"v1.11.2", []int{1, 11, 2}},
		{"1.11.2.0", []int{1, 11, 2}},
		{"0.6.9", []int{0, 6, 9}},
		{"Xray 26.3.27 (test)", []int{26, 3, 27}}, // поиск в середине строки
		{"64", []int{64}},                         // одиночное число — тоже ключ
		{"", nil},                                 // пусто
		{"abc", nil},                              // мусор
	}
	for _, c := range cases {
		got := VersionKey(c.text)
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("VersionKey(%q) = %v, хотим %v", c.text, got, c.want)
		}
	}
	// Численное сравнение: 1.10.0 > 1.9.0 (строки дали бы обратный порядок).
	if !VersionGT("1.10.0", "1.9.0") {
		t.Error("1.10.0 должна быть новее 1.9.0")
	}
	if VersionGT("мусор", "1.0.0") {
		t.Error("нераспознанная версия — false")
	}
}

// ---- guard ----

func TestVpnBackoff(t *testing.T) {
	cases := map[int]int{0: 900, 1: 900, 2: 1800, 3: 3600, 10: 3600}
	for attempts, want := range cases {
		if got := VpnBackoff(attempts); got != want {
			t.Errorf("VpnBackoff(%d) = %d, хотим %d", attempts, got, want)
		}
	}
}

func TestOverdue(t *testing.T) {
	if !Overdue(0, 15, 1000) {
		t.Error("метки нет — пора")
	}
	if !Overdue(100, 15, 100+15*60) {
		t.Error("старше интервала — пора")
	}
	if Overdue(100, 15, 100+14*60) {
		t.Error("свежее интервала — не пора")
	}
}

func TestServerIDsAndBroken(t *testing.T) {
	ids := ServerIDs(map[string]any{"host": " h1 ", "name": "n1", "extra": "x"})
	if !ids["h1"] || !ids["n1"] || len(ids) != 2 {
		t.Errorf("host+name: %v", ids)
	}
	health := map[string]any{"items": []any{
		map[string]any{"id": "youtube", "state": "bad"},
		map[string]any{"id": "telegram", "state": "ok"},
		"мусор",
	}}
	if got := BrokenServices(health); !reflect.DeepEqual(got, []string{"youtube"}) {
		t.Errorf("BrokenServices = %v", got)
	}
}

func TestEscalationSnapshot(t *testing.T) {
	snap := EscalationSnapshot(2, []string{"a"}, "net", map[string]bool{"b": true, "c": true}, 1000)
	if snap["attempts"] != 2 || snap["max"] != VPNMaxServers || snap["backoff"] != 1800 {
		t.Errorf("срез: %v", snap)
	}
	if snap["next_at"] != float64(1000+1800) {
		t.Errorf("next_at: %v", snap["next_at"])
	}
	if !reflect.DeepEqual(snap["overridden"], []string{"b", "c"}) {
		t.Errorf("overridden отсортирован: %v", snap["overridden"])
	}
}

// ---- panic: владение системным прокси ----

func TestHasPort(t *testing.T) {
	if !HasPort("proxy=127.0.0.1:10818", 10818) {
		t.Error("порт найден не был")
	}
	if HasPort("x10818y", 1081) {
		t.Error("часть другого числа — не тот порт")
	}
	if HasPort("11818", 181) {
		t.Error("181 внутри 11818 — не отдельный порт")
	}
}

func TestSplitProxyEndpoint(t *testing.T) {
	cases := []struct {
		entry      string
		host, port string
	}{
		{"http=127.0.0.1:10818", "127.0.0.1", "10818"},
		{"[::1]:10818", "[::1]", "10818"},
		{"localhost", "localhost", ""},
	}
	for _, c := range cases {
		host, port := SplitProxyEndpoint(c.entry)
		if host != c.host || port != c.port {
			t.Errorf("SplitProxyEndpoint(%q) = (%q, %q), хотим (%q, %q)", c.entry, host, port, c.host, c.port)
		}
	}
}

func TestProxyOwnership(t *testing.T) {
	if !ProxyServerIsOurs("127.0.0.1:10818", 10818) {
		t.Error("наш локальный порт")
	}
	if ProxyServerIsOurs("127.0.0.1.evil:10818", 10818) {
		t.Error("127.0.0.1.evil — чужой")
	}
	if ProxyServerIsOurs("corp.local/127.0.0.1:10818", 10818) {
		t.Error("corp.local/127.0.0.1 — чужой")
	}
	if !ProxyServerIsOurs("http=bypass-tray@127.0.0.1", 10818) {
		t.Error("метка программы — наша")
	}
	// PAC: точный локальный адрес ПЕРВЫМ.
	if !ProxyPacIsOurs("http://127.0.0.1:10818/bypass-tray.pac", 10818) {
		t.Error("наш PAC по метке в пути")
	}
	if ProxyPacIsOurs("https://corp.test/bypass-tray.pac", 10818) {
		t.Error("чужой хост с меткой — не наш")
	}
	if !ProxyPacIsOurs("http://localhost:10818/pac", 10818) {
		t.Error("наш PAC по порту")
	}
}

// ---- health ----

func TestVerdict(t *testing.T) {
	if Verdict(nil) != "warn" {
		t.Error("пустой отчёт — warn")
	}
	if Verdict([]map[string]any{{"state": "ok"}, {"state": "warn"}}) != "warn" {
		t.Error("warn")
	}
	if Verdict([]map[string]any{{"state": "ok"}, {"state": "bad"}}) != "fail" {
		t.Error("bad → fail")
	}
	if Verdict([]map[string]any{{"state": "ok"}}) != "ok" {
		t.Error("ok")
	}
}

func TestLevel(t *testing.T) {
	critical := HealthCriticalBuiltins
	if Level(nil, critical) != "ok" {
		t.Error("пустой отчёт — ok")
	}
	if Level([]map[string]any{{"id": "youtube", "state": "ok"}}, critical) != "ok" {
		t.Error("ok")
	}
	if Level([]map[string]any{{"id": "telegram", "state": "warn"}}, critical) != "degraded" {
		t.Error("warn (minor) — degraded")
	}
	if Level([]map[string]any{{"id": "telegram", "state": "bad"}}, critical) != "degraded" {
		t.Error("bad (minor) — degraded")
	}
	if Level([]map[string]any{{"id": "youtube", "state": "bad"}}, critical) != "down" {
		t.Error("bad (critical) — down")
	}
	if Level([]map[string]any{{"id": "youtube", "state": "ok"}, {"id": "telegram", "state": "warn"}, {"id": "discord", "state": "bad"}}, critical) != "down" {
		t.Error("смешанный: critical bad важит")
	}
}

func TestProxiedGroups(t *testing.T) {
	cfg := map[string]any{}
	if yt, dc := ProxiedGroups(cfg, map[string]any{"routing_mode": "all"}); !yt || !dc {
		t.Error("режим all — обе группы через VPN")
	}
	// Общий stream без youtube_via_vpn: YouTube — да, Discord — fallback.
	yt, dc := ProxiedGroups(cfg, map[string]any{"stream": true})
	if !yt || !dc {
		t.Errorf("stream: youtube=%v discord=%v", yt, dc)
	}
	// youtube_via_vpn: stream — уже резервный режим, Discord не falls back.
	yt, dc = ProxiedGroups(map[string]any{"youtube_via_vpn": true}, map[string]any{"stream": true})
	if !yt || dc {
		t.Errorf("youtube_via_vpn: youtube=%v discord=%v", yt, dc)
	}
}

func TestNormaliseHealthItems(t *testing.T) {
	items, problems := NormaliseHealthItems(nil)
	if len(items) != 7 || len(problems) != 0 {
		t.Errorf("nil → встроенные: %d записей, %d проблем", len(items), len(problems))
	}
	items, problems = NormaliseHealthItems("мусор")
	if len(items) != 7 || len(problems) != 1 {
		t.Errorf("мусор → встроенные + проблема: %v", problems)
	}
	items, problems = NormaliseHealthItems([]any{
		map[string]any{"id": "custom", "title": "Сайт", "kind": "https", "target": "https://example.com"},
		map[string]any{"id": "bad", "title": "Без kind"},
		map[string]any{"id": "custom", "title": "Повтор", "kind": "builtin", "probe": "zapret"},
	})
	if len(items) != 1 || items[0]["id"] != "custom" {
		t.Errorf("годная запись одна: %v", items)
	}
	if len(problems) != 2 {
		t.Errorf("две проблемы (нет kind, повтор id): %v", problems)
	}
	// show/check: только check — это намерение.
	items, _ = NormaliseHealthItems([]any{
		map[string]any{"id": "x", "title": "X", "kind": "builtin", "probe": "vpn", "check": false},
	})
	if items[0]["show"] != false || items[0]["check"] != false {
		t.Errorf("check=false → show=false: %v", items[0])
	}
}

func TestHealthTimeout(t *testing.T) {
	if healthTimeout("мусор") != 5 || healthTimeout(0.1) != 1 || healthTimeout(99) != 15 {
		t.Error("клампы таймаута 1..15, дефолт 5")
	}
}

// ---- updates ----

func TestVersionTupleAndIsNewer(t *testing.T) {
	if !reflect.DeepEqual(VersionTuple("v2.0.10"), []int{2, 0, 10}) {
		t.Error("v2.0.10")
	}
	// Пререлиз отрезается: «2.0.10-beta1» → (2, 0, 10).
	if !reflect.DeepEqual(VersionTuple("2.0.10-beta1"), []int{2, 0, 10}) {
		t.Error("пререлиз отрезан")
	}
	if !IsNewer("2.0.9", "2.0.10") {
		t.Error("2.0.10 новее 2.0.9")
	}
	if IsNewer("2.0.10", "2.0.9") {
		t.Error("не старше")
	}
	if IsNewer("мусор", "2.0.9") {
		t.Error("битая версия — false")
	}
}

func TestSafeURLAndParseRelease(t *testing.T) {
	if _, err := SafeURL("https://github.com/x/y/releases/download/v1/o.zip"); err != nil {
		t.Errorf("github.com разрешён: %v", err)
	}
	if _, err := SafeURL("http://github.com/x"); err == nil {
		t.Error("http запрещён")
	}
	if _, err := SafeURL("https://evil.com/x"); err == nil {
		t.Error("чужой домен запрещён")
	}
	release := map[string]any{
		"tag_name": "v1.2.3",
		"assets": []any{
			map[string]any{"name": "obhody-1.2.3.zip", "browser_download_url": "https://github.com/x/y/releases/download/v1.2.3/obhody-1.2.3.zip", "size": "123"},
			map[string]any{"name": "other.zip", "browser_download_url": "https://github.com/x/y/other.zip"},
		},
	}
	got := ParseRelease(release)
	if got == nil || got["version"] != "1.2.3" || got["size"] != 123 {
		t.Errorf("релиз разобран: %v", got)
	}
	release["prerelease"] = true
	if ParseRelease(release) != nil {
		t.Error("пререлиз пропускается")
	}
	release["prerelease"] = false
	release["assets"] = []any{
		map[string]any{"name": "obhody-1.2.3.zip", "browser_download_url": "https://evil.com/x.zip"},
	}
	if ParseRelease(release) != nil {
		t.Error("ассет с чужого домена — nil")
	}
}

func TestPackageCompare(t *testing.T) {
	cases := []struct {
		installed, latest string
		want              int
	}{
		{"1.0.8-1", "1.0.8-2", -1},
		{"1.0.8-2", "1.0.8-1", 1},
		{"4.0", "4.0.0", 0},          // кортеж выравнивается нулями
		{"1:1.0.7-1", "1.0.8", -1},   // эпоха только у установленной — ignorируется
		{"1:1.0.7-1", "2:1.0.0", -1}, // обе эпохи явные — сравниваются
	}
	for _, c := range cases {
		got, ok := PackageCompare(c.installed, c.latest)
		if !ok || got != c.want {
			t.Errorf("PackageCompare(%q, %q) = (%d, %v), хотим %d", c.installed, c.latest, got, ok, c.want)
		}
	}
	if _, ok := PackageCompare("beta", "1.0"); ok {
		t.Error("не пакетные — ok=false")
	}
}

func TestIsOutdated(t *testing.T) {
	if !IsOutdated("1.0.8-1", "1.0.8-2") {
		t.Error("pkgrel-сравнение")
	}
	if IsOutdated("", "1.0.0") {
		t.Error("пустая — не устарела")
	}
	if IsOutdated("мусор", "мусор2") {
		t.Error("неразборчивая — не устарела")
	}
	if !IsOutdated("1.0.8", "1.0.9") {
		t.Error("численное сравнение")
	}
}

// ---- liveness ----

func TestLivenessChanged(t *testing.T) {
	state := map[string]any{"vpn": true, "zapret": false, "checked_wall": 123}
	if LivenessChanged(state, map[string]any{"vpn": true, "zapret": false, "checked_wall": 999}) {
		t.Error("время не участвует в сравнении")
	}
	if !LivenessChanged(state, map[string]any{"vpn": false, "zapret": false}) {
		t.Error("vpn изменился")
	}
	if !LivenessChanged(nil, state) {
		t.Error("нет предыдущего — изменилось")
	}
}
