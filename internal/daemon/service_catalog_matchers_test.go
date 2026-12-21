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

func TestServiceCatalogNonDomainMatchersEndToEnd(t *testing.T) {
	s, _, _ := plannerServer(t)
	s.SetDPIController(&fakeDPI{observed: "running"})
	now := time.Now()
	plannerNow(s, now)
	s.routingTick()
	patch := map[string]any{
		"version": 1,
		"groups": []any{map[string]any{
			"id":    "gamer",
			"name":  "Gamer",
			"class": "stream",
			"matchers": map[string]any{
				"domains":     []any{"exact.example"},
				"suffixes":    []any{"cdn.example"},
				"ips":         []any{"203.0.113.10"},
				"cidrs":       []any{"198.51.100.0/24"},
				"protocols":   []any{"tcp", "udp"},
				"ports":       []any{443},
				"port_ranges": []any{"1000-2000"},
				"processes":   []any{"arena.exe"},
				"game_ports":  []any{10830},
			},
			"ordered_paths": []any{"vpn"},
		}},
	}
	if e := applyCatalogPatch(t, s, "op-cat-gamer", patch); e != nil {
		t.Fatal(e)
	}
	plannerNow(s, now.Add(10*time.Second))
	s.routingTick()
	sr, ok := routeFor(t, s, "gamer")
	if !ok {
		t.Fatal("нет ServiceRoute gamer")
	}
	if sr.Path != "proxy" || len(sr.ExactDomains) != 1 || sr.ExactDomains[0] != "exact.example" ||
		len(sr.CIDRs) != 1 || sr.CIDRs[0] != "198.51.100.0/24" || len(sr.Ports) != 1 ||
		len(sr.PortRanges) != 1 || len(sr.Processes) != 1 || len(sr.GamePorts) != 1 {
		t.Fatalf("ServiceRoute = %+v", sr)
	}
	st, err := s.store.Load()
	if err != nil {
		t.Fatal(err)
	}
	in, err := s.buildRoutingInput(st, initialRouting(st))
	if err != nil {
		t.Fatal(err)
	}
	// Xray: реальный BuildConfig из сквозного Input.
	in.Port = 10810
	in.Server = config.Server{Name: "test", Host: "example.invalid", Port: 443,
		Outbound: map[string]any{"protocol": "vless", "settings": map[string]any{"vnext": []any{}}}}
	built, err := config.BuildConfig(*in)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(built.Config["routing"])
	xrayText := string(raw)
	for _, want := range []string{
		"exact.example", "domain:cdn.example", "203.0.113.10/32", "198.51.100.0/24",
		"443,1000-2000,10830", "tcp,udp", "processName", "arena.exe",
	} {
		if !strings.Contains(xrayText, want) {
			t.Errorf("Xray config не содержит %q:\n%s", want, xrayText)
		}
	}
	// sing-box: тот же ServiceRoute через общий компилятор правил sing-box.
	singRules := config.CompileSingServiceRules(sr, "proxy")
	singRaw, _ := json.Marshal(singRules)
	singText := string(singRaw)
	for _, want := range []string{
		"exact.example", "cdn.example", "domain_suffix", "203.0.113.10/32",
		"198.51.100.0/24", "443", "10830", "1000:2000", "port_range", "tcp", "udp", "process_name", "arena.exe",
	} {
		if !strings.Contains(singText, want) {
			t.Errorf("sing-box rules не содержат %q:\n%s", want, singText)
		}
	}
	// Старые группы не изменились.
	groups := stateGroups(t, s)
	if groups["youtube"] != "zapret" || groups["discord"] != "zapret" || groups["demo_media"] != "zapret" {
		t.Errorf("старые группы изменились: %v", groups)
	}
}

func TestServiceCatalogExtendedMatchersInvalidRejected(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	bad := []struct {
		name string
		val  map[string]any
	}{
		{"диапазон from>to", map[string]any{"version": 1, "groups": []any{
			map[string]any{"id": "x", "matchers": map[string]any{"port_ranges": []any{"2000-1000"}}, "ordered_paths": []any{"vpn"}}}}},
		{"порт 70000", map[string]any{"version": 1, "groups": []any{
			map[string]any{"id": "x", "matchers": map[string]any{"ports": []any{70000}}, "ordered_paths": []any{"vpn"}}}}},
		{"неизвестный протокол", map[string]any{"version": 1, "groups": []any{
			map[string]any{"id": "x", "matchers": map[string]any{"protocols": []any{"icmp"}}, "ordered_paths": []any{"vpn"}}}}},
		{"пустой процесс", map[string]any{"version": 1, "groups": []any{
			map[string]any{"id": "x", "matchers": map[string]any{"processes": []any{""}}, "ordered_paths": []any{"vpn"}}}}},
		{"подозрительный процесс", map[string]any{"version": 1, "groups": []any{
			map[string]any{"id": "x", "matchers": map[string]any{"processes": []any{"arena.exe;calc"}}, "ordered_paths": []any{"vpn"}}}}},
		{"мусорный CIDR", map[string]any{"version": 1, "groups": []any{
			map[string]any{"id": "x", "matchers": map[string]any{"cidrs": []any{"10.0.0.0/33"}}, "ordered_paths": []any{"vpn"}}}}},
		{"лишнее поле matcher", map[string]any{"version": 1, "groups": []any{
			map[string]any{"id": "x", "matchers": map[string]any{"ports": []any{443}, "boom": true}, "ordered_paths": []any{"vpn"}}}}},
	}
	for i, tc := range bad {
		e := applyCatalogPatch(t, s, "op-cat-ext-bad-"+strconv.Itoa(i), tc.val)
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
