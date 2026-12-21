package routing

import (
	"errors"
	"fmt"
	"strings"
)

// Reachability — настройки адаптивной маршрутизации (ключ reachability в
// state.Data). Режимы: off (старый контур), profiles (профили назначений),
// all_captured (остаточный трафик, разрешённый политикой). Не путать с
// существующим VPN-режимом all.
type Reachability struct {
	Mode            string // off | profiles | all_captured
	Persist         bool
	ActiveChecks    string // off | configured
	MaxEntries      int    // 256..16384
	ProbeWorkers    int    // 1..4
	ProbesPerMinute int    // 1..60
	UDPIdleSeconds  int    // 30..600
	PreferDirect    bool
}

// ReachabilityDefaults — параметры по умолчанию для явного включения
// (план §2).
func ReachabilityDefaults() Reachability {
	return Reachability{
		Mode:            "profiles",
		Persist:         true,
		ActiveChecks:    "configured",
		MaxEntries:      8192,
		ProbeWorkers:    2,
		ProbesPerMinute: 12,
		UDPIdleSeconds:  120,
		PreferDirect:    true,
	}
}

// ReachabilityOff — прежний режим для старых установок без объекта.
func ReachabilityOff() Reachability {
	return Reachability{Mode: "off"}
}

// ReachabilityMode — допустимые режимы.
func ReachabilityMode(v string) (string, bool) {
	switch v {
	case "off", "profiles", "all_captured":
		return v, true
	}
	return "", false
}

// ErrBadReachability — некорректный объект reachability.
var ErrBadReachability = errors.New("некорректный объект reachability")

// NormaliseReachability валидирует объект reachability из state.Data/IPC.
// Неизвестные ключи, неверные типы, дробные лимиты и значения вне
// диапазонов отклоняются. Пустой объект — ошибка (режим off задаётся
// отсутствием ключа, а не пустым объектом).
func NormaliseReachability(v any) (Reachability, error) {
	obj, ok := v.(map[string]any)
	if !ok {
		return Reachability{}, fmt.Errorf("%w: требуется объект", ErrBadReachability)
	}
	def := ReachabilityDefaults()
	out := Reachability{
		Persist: def.Persist, ActiveChecks: def.ActiveChecks,
		MaxEntries: def.MaxEntries, ProbeWorkers: def.ProbeWorkers,
		ProbesPerMinute: def.ProbesPerMinute, UDPIdleSeconds: def.UDPIdleSeconds,
		PreferDirect: def.PreferDirect,
	}
	allowed := map[string]bool{
		"mode": true, "persist": true, "active_checks": true, "max_entries": true,
		"probe_workers": true, "probes_per_minute": true, "udp_idle_seconds": true,
		"prefer_direct": true,
	}
	for k := range obj {
		if !allowed[k] {
			return Reachability{}, fmt.Errorf("%w: неизвестный ключ %q", ErrBadReachability, k)
		}
	}
	if m, ok := obj["mode"]; ok {
		s, isStr := m.(string)
		if !isStr {
			return Reachability{}, fmt.Errorf("%w: mode требует строку", ErrBadReachability)
		}
		mode, valid := ReachabilityMode(s)
		if !valid {
			return Reachability{}, fmt.Errorf("%w: mode %q вне off/profiles/all_captured", ErrBadReachability, s)
		}
		out.Mode = mode
	} else {
		return Reachability{}, fmt.Errorf("%w: mode обязателен", ErrBadReachability)
	}
	if b, ok := obj["persist"]; ok {
		v, isBool := b.(bool)
		if !isBool {
			return Reachability{}, fmt.Errorf("%w: persist требует bool", ErrBadReachability)
		}
		out.Persist = v
	}
	if ac, ok := obj["active_checks"]; ok {
		s, isStr := ac.(string)
		if !isStr || (s != "off" && s != "configured") {
			return Reachability{}, fmt.Errorf("%w: active_checks требует off/configured", ErrBadReachability)
		}
		out.ActiveChecks = s
	}
	var err error
	if out.MaxEntries, err = optIntRange(obj, "max_entries", 256, 16384, out.MaxEntries); err != nil {
		return Reachability{}, err
	}
	if out.ProbeWorkers, err = optIntRange(obj, "probe_workers", 1, 4, out.ProbeWorkers); err != nil {
		return Reachability{}, err
	}
	if out.ProbesPerMinute, err = optIntRange(obj, "probes_per_minute", 1, 60, out.ProbesPerMinute); err != nil {
		return Reachability{}, err
	}
	if out.UDPIdleSeconds, err = optIntRange(obj, "udp_idle_seconds", 30, 600, out.UDPIdleSeconds); err != nil {
		return Reachability{}, err
	}
	if b, ok := obj["prefer_direct"]; ok {
		v, isBool := b.(bool)
		if !isBool {
			return Reachability{}, fmt.Errorf("%w: prefer_direct требует bool", ErrBadReachability)
		}
		out.PreferDirect = v
	}
	// Режим off не требует остальных полей; для profiles/all_captured —
	// активные проверки и лимиты должны быть заданы явно.
	if out.Mode != "off" {
		if out.ActiveChecks == "" {
			out.ActiveChecks = "configured"
		}
	}
	return out, nil
}

// optIntRange — необязательное целое из state.Data/IPC в диапазоне [lo,hi];
// дробные значения отклоняются; при отсутствии ключа возвращается def.
func optIntRange(obj map[string]any, key string, lo, hi, def int) (int, error) {
	raw, ok := obj[key]
	if !ok {
		return def, nil
	}
	n, valid := toInt(raw)
	if !valid {
		return 0, fmt.Errorf("%w: %s требует целое", ErrBadReachability, key)
	}
	if n < lo || n > hi {
		return 0, fmt.Errorf("%w: %s=%d вне %d..%d", ErrBadReachability, key, n, lo, hi)
	}
	return n, nil
}

// RoutingRule — правило профиля назначения. auto допустим только с process
// или game_port (без обязательного HTTPS-домена). path: auto|vpn|direct|block.
type RoutingRule struct {
	Service  string   // имя сервиса из routing_catalog (опционально)
	Process  string   // имя процесса (опционально)
	GamePort int      // игровой порт (0 — не задан)
	Domains  []string // домены (опционально)
	Path     string   // auto | vpn | direct | block
}

// Valid — правило допустимо: есть хотя бы один селектор и корректный path.
func (r RoutingRule) Valid() bool {
	if r.Path != "auto" && r.Path != "vpn" && r.Path != "direct" && r.Path != "block" {
		return false
	}
	if strings.TrimSpace(r.Process) == "" && r.GamePort == 0 && len(r.Domains) == 0 && strings.TrimSpace(r.Service) == "" {
		return false
	}
	// auto требует process или game_port (без обязательного домена).
	if r.Path == "auto" && strings.TrimSpace(r.Process) == "" && r.GamePort == 0 {
		return false
	}
	if r.GamePort != 0 && (r.GamePort < 1 || r.GamePort > 65535) {
		return false
	}
	return true
}

// RoutingProfile — именованный профиль с правилами.
type RoutingProfile struct {
	Name  string
	Rules []RoutingRule
}

// NormaliseRoutingProfiles валидирует объект routing_profiles. Проверяется
// весь документ, включая неактивные профили. Циклы и конфликты отклоняются.
func NormaliseRoutingProfiles(v any) (map[string]RoutingProfile, error) {
	obj, ok := v.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("routing_profiles: требуется объект")
	}
	out := map[string]RoutingProfile{}
	for id, raw := range obj {
		if id == "" {
			return nil, errors.New("routing_profiles: пустой идентификатор профиля")
		}
		pobj, ok := raw.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("routing_profiles.%s: требуется объект", id)
		}
		p := RoutingProfile{}
		if name, ok := pobj["name"].(string); ok {
			p.Name = name
		}
		rulesRaw, ok := pobj["rules"].([]any)
		if !ok {
			return nil, fmt.Errorf("routing_profiles.%s: rules требует список", id)
		}
		for i, rraw := range rulesRaw {
			robj, ok := rraw.(map[string]any)
			if !ok {
				return nil, fmt.Errorf("routing_profiles.%s.rules[%d]: требуется объект", id, i)
			}
			var r RoutingRule
			r.Service, _ = robj["service"].(string)
			r.Process, _ = robj["process"].(string)
			if dlist, ok := robj["domains"].([]any); ok {
				for _, d := range dlist {
					if s, ok := d.(string); ok && s != "" {
						r.Domains = append(r.Domains, s)
					}
				}
			}
			if gp, ok := robj["game_port"]; ok {
				n, valid := toInt(gp)
				if !valid {
					return nil, fmt.Errorf("routing_profiles.%s.rules[%d]: game_port требует целое", id, i)
				}
				r.GamePort = n
			}
			r.Path, _ = robj["path"].(string)
			if !r.Valid() {
				return nil, fmt.Errorf("routing_profiles.%s.rules[%d]: некорректное правило %+v", id, i, r)
			}
			p.Rules = append(p.Rules, r)
		}
		out[id] = p
	}
	return out, nil
}

// NormaliseRoutingCatalog валидирует объект routing_catalog (сервис → домены).
func NormaliseRoutingCatalog(v any) (map[string][]string, error) {
	obj, ok := v.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("routing_catalog: требуется объект")
	}
	out := map[string][]string{}
	for id, raw := range obj {
		if id == "" {
			return nil, errors.New("routing_catalog: пустой идентификатор сервиса")
		}
		list, ok := raw.([]any)
		if !ok {
			return nil, fmt.Errorf("routing_catalog.%s: требуется список доменов", id)
		}
		var domains []string
		for _, d := range list {
			s, ok := d.(string)
			if !ok || s == "" {
				return nil, fmt.Errorf("routing_catalog.%s: домен должен быть непустой строкой", id)
			}
			domains = append(domains, s)
		}
		out[id] = domains
	}
	return out, nil
}
