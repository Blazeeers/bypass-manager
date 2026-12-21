package routing

import "testing"

func TestNormaliseReachabilityDefaults(t *testing.T) {
	v := map[string]any{
		"mode": "profiles", "persist": true, "active_checks": "configured",
		"max_entries": 8192, "probe_workers": 2, "probes_per_minute": 12,
		"udp_idle_seconds": 120, "prefer_direct": true,
	}
	rc, err := NormaliseReachability(v)
	if err != nil {
		t.Fatalf("неожиданная ошибка: %v", err)
	}
	if rc.Mode != "profiles" || rc.MaxEntries != 8192 || rc.ProbeWorkers != 2 {
		t.Errorf("неверный результат: %+v", rc)
	}
}

func TestNormaliseReachabilityRejectsUnknownKey(t *testing.T) {
	v := map[string]any{"mode": "profiles", "bogus": 1}
	if _, err := NormaliseReachability(v); err == nil {
		t.Error("неизвестный ключ должен отклоняться")
	}
}

func TestNormaliseReachabilityRejectsOutOfRange(t *testing.T) {
	cases := []map[string]any{
		{"mode": "profiles", "max_entries": 100, "probe_workers": 2, "probes_per_minute": 12, "udp_idle_seconds": 120},
		{"mode": "profiles", "max_entries": 8192, "probe_workers": 0, "probes_per_minute": 12, "udp_idle_seconds": 120},
		{"mode": "profiles", "max_entries": 8192, "probe_workers": 2, "probes_per_minute": 0, "udp_idle_seconds": 120},
		{"mode": "profiles", "max_entries": 8192, "probe_workers": 2, "probes_per_minute": 12, "udp_idle_seconds": 10},
		{"mode": "profiles", "max_entries": 8192.5, "probe_workers": 2, "probes_per_minute": 12, "udp_idle_seconds": 120},
	}
	for i, v := range cases {
		if _, err := NormaliseReachability(v); err == nil {
			t.Errorf("case %d: ожидалась ошибка", i)
		}
	}
}

func TestNormaliseReachabilityRejectsBadMode(t *testing.T) {
	v := map[string]any{"mode": "all"}
	if _, err := NormaliseReachability(v); err == nil {
		t.Error("режим all должен отклоняться (не путать с VPN-режимом all)")
	}
}

func TestNormaliseReachabilityMissingMode(t *testing.T) {
	v := map[string]any{"persist": true}
	if _, err := NormaliseReachability(v); err == nil {
		t.Error("отсутствие mode — ошибка")
	}
}

func TestRoutingRuleAutoRequiresSelector(t *testing.T) {
	// auto без process/game_port и без доменов — невалидно.
	r := RoutingRule{Path: "auto", Domains: []string{"x.example"}}
	if r.Valid() {
		t.Error("auto без process/game_port должен быть невалиден")
	}
	r2 := RoutingRule{Path: "auto", Process: "arena.exe", GamePort: 10830}
	if !r2.Valid() {
		t.Error("auto с process+game_port должен быть валиден")
	}
	r3 := RoutingRule{Path: "vpn", Domains: []string{"billing.arena.example"}}
	if !r3.Valid() {
		t.Error("vpn с доменом должен быть валиден")
	}
}

func TestNormaliseRoutingProfiles(t *testing.T) {
	v := map[string]any{
		"gaming": map[string]any{
			"name": "Игры",
			"rules": []any{
				map[string]any{"service": "arena", "process": "arena.exe", "game_port": 10830, "path": "auto"},
				map[string]any{"domains": []any{"billing.arena.example"}, "path": "vpn"},
			},
		},
	}
	profiles, err := NormaliseRoutingProfiles(v)
	if err != nil {
		t.Fatalf("неожиданная ошибка: %v", err)
	}
	if len(profiles) != 1 || len(profiles["gaming"].Rules) != 2 {
		t.Errorf("профили разобраны неверно: %+v", profiles)
	}
}

func TestNormaliseRoutingProfilesRejectsBadRule(t *testing.T) {
	v := map[string]any{
		"gaming": map[string]any{
			"rules": []any{map[string]any{"path": "auto"}}, // нет селектора
		},
	}
	if _, err := NormaliseRoutingProfiles(v); err == nil {
		t.Error("невалидное правило должно отклоняться")
	}
}

func TestSettingsFromReachabilityAbsentIsOff(t *testing.T) {
	s := SettingsFrom(map[string]any{})
	if s.Reachability.Mode != "off" {
		t.Errorf("отсутствующий объект должен давать off, получен %q", s.Reachability.Mode)
	}
}

func TestSettingsFromReachabilityPresent(t *testing.T) {
	s := SettingsFrom(map[string]any{
		"reachability": map[string]any{
			"mode": "profiles", "persist": true, "active_checks": "configured",
			"max_entries": 8192, "probe_workers": 2, "probes_per_minute": 12,
			"udp_idle_seconds": 120, "prefer_direct": true,
		},
		"routing_active": "gaming",
	})
	if s.Reachability.Mode != "profiles" {
		t.Errorf("ожидался profiles, получен %q", s.Reachability.Mode)
	}
	if s.RoutingActive != "gaming" {
		t.Errorf("ожидался routing_active=gaming, получен %q", s.RoutingActive)
	}
}
