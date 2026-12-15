package routes

import "testing"

// Приёмка E04: сабдомен совпадает со своим доменом, но не с соседним.
func TestMatches_SubdomainNotSibling(t *testing.T) {
	r := Rule{Domain: "example.com", Route: RouteProxy}
	match := []string{"example.com", "sub.example.com", "a.b.example.com", "EXAMPLE.com", "example.com."}
	for _, d := range match {
		if !r.Matches(d) {
			t.Errorf("%q должен совпадать с example.com", d)
		}
	}
	notMatch := []string{"notexample.com", "example.com.evil.com", "ample.com", "", "example.org"}
	for _, d := range notMatch {
		if r.Matches(d) {
			t.Errorf("%q НЕ должен совпадать с example.com (соседний/чужой)", d)
		}
	}
}

func TestCleanDomain(t *testing.T) {
	cases := map[string]string{
		"https://Example.COM/path?q=1": "example.com",
		"*.example.com":                "example.com",
		"example.com.":                 "example.com",
		"  Example.COM  ":              "example.com",
		"example.com:443":              "example.com",
		"domain:example.com":           "example.com",
		"":                             "",
	}
	for in, want := range cases {
		if got := CleanDomain(in); got != want {
			t.Errorf("CleanDomain(%q) = %q, хотим %q", in, got, want)
		}
	}
}

func TestNormalizeUserDomain(t *testing.T) {
	cases := map[string]string{
		"www.example.com": "example.com",
		"EXAMPLE.com":     "example.com",
		"*.Example.com":   "example.com",
	}
	for in, want := range cases {
		if got := NormalizeUserDomain(in); got != want {
			t.Errorf("NormalizeUserDomain(%q) = %q, хотим %q", in, got, want)
		}
	}
}

// Приоритет и дефолтный маршрут; при равенстве приоритетов — direct.
func TestResolve_PriorityAndDefault(t *testing.T) {
	rules := []Rule{
		{Domain: "youtube.com", Route: RouteProxy, Priority: 10},
		{Domain: "example.com", Route: RouteDirect, Priority: 5},
	}
	if got := Resolve(rules, "sub.youtube.com", RouteBlock); got != RouteProxy {
		t.Errorf("youtube = %s, хотим proxy", got)
	}
	if got := Resolve(rules, "unknown.org", RouteBlock); got != RouteBlock {
		t.Errorf("нет совпадений = %s, хотим default (block)", got)
	}
	// Равенство приоритетов: direct сильнее.
	tie := []Rule{
		{Domain: "conflict.com", Route: RouteProxy, Priority: 1},
		{Domain: "conflict.com", Route: RouteDirect, Priority: 1},
	}
	if got := Resolve(tie, "conflict.com", RouteBlock); got != RouteDirect {
		t.Errorf("конфликт = %s, хотим direct (побеждает при равенстве)", got)
	}
	// Высокий приоритет важнее direct с низким.
	high := []Rule{
		{Domain: "x.com", Route: RouteDirect, Priority: 1},
		{Domain: "x.com", Route: RouteProxy, Priority: 100},
	}
	if got := Resolve(high, "x.com", RouteBlock); got != RouteProxy {
		t.Errorf("высокий приоритет = %s, хотим proxy", got)
	}
}

// Приватные диапазоны явные.
func TestIsPrivate(t *testing.T) {
	private := []string{"10.0.0.1", "172.16.5.5", "192.168.1.1", "127.0.0.1", "::1", "fd00::1", "169.254.1.1"}
	for _, ip := range private {
		if !IsPrivate(ip) {
			t.Errorf("%s должен быть приватным", ip)
		}
	}
	public := []string{"8.8.8.8", "1.1.1.1", "172.32.0.1", "93.184.216.34"}
	for _, ip := range public {
		if IsPrivate(ip) {
			t.Errorf("%s не должен быть приватным", ip)
		}
	}
	if IsPrivate("не-ip") {
		t.Error("мусор не должен считаться приватным")
	}
}

func TestRoute_Valid(t *testing.T) {
	for _, r := range []Route{RouteDirect, RouteProxy, RouteBlock} {
		if !r.Valid() {
			t.Errorf("%s невалиден", r)
		}
	}
	if Route("unknown").Valid() {
		t.Error("неизвестный режим принят")
	}
}
