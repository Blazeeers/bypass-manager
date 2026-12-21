package automation

// Migrate — версионная миграция настроек (storage.Data) к объекту automation
// версии 1. Вход не мутируется; возвращается новый map со всеми чужими
// ключами (reachability с числовыми лимитами, routing_profiles,
// routing_active, tun_enabled, xray_stream_fallback, youtube_via_vpn,
// discord_via, telegram_mode и т.п.), старые ключи не удаляются и не
// переписываются — старые состояния сохраняют поведение, а автоматика
// получает поведенчески эквивалентный preset/overrides.
//
// Правила отображения legacy reachability.mode:
//   - profiles → profile;
//   - all_captured → automatic с прежними ограничениями (без автовыбора и
//     смены узла, heal_modules=false, speed_confirm=off, active_checks из
//     reachability.active_checks, fallback из xray_stream_fallback);
//   - off/отсутствует + встроенный xray_stream_fallback активен → automatic
//     с overrides, сохраняющими только fallback и запрещающими новые
//     автоматические действия (off не переводится в manual, потому что
//     manual запрещает встроенный fallback);
//   - off/отсутствует без встроенного fallback → manual.
//
// Если automation уже присутствует и валиден — changed=false, объект не
// переписывается (повторный запуск идемпотентен). Невалидный automation —
// ошибка ErrInvalid.
func Migrate(data map[string]any) (map[string]any, bool, error) {
	out := make(map[string]any, len(data)+1)
	for k, v := range data {
		out[k] = v
	}
	if raw, ok := data["automation"]; ok {
		obj, ok := raw.(map[string]any)
		if !ok {
			return nil, false, invalidf("automation: требуется объект")
		}
		if _, err := Parse(obj); err != nil {
			return nil, false, err
		}
		return out, false, nil
	}
	out["automation"] = FromLegacy(data).ToMap()
	return out, true, nil
}

// CanonicalPresetFromLegacy — канонический preset для чтения старых
// настроек без мутации: profiles → profile, all_captured → automatic,
// off без встроенного fallback → manual, off с fallback → automatic.
// Если automation уже есть и валиден, возвращается его preset.
func CanonicalPresetFromLegacy(data map[string]any) Preset {
	if s, ok := existingAutomation(data); ok {
		return s.Preset
	}
	return canonicalPreset(legacyReachabilityMode(data), legacyFallbackActive(data))
}

// FromLegacy — Settings из старых настроек без мутации data. Если
// automation уже есть и валиден — возвращает его; иначе строит
// нормализованный объект версии 1, поведенчески эквивалентный legacy.
func FromLegacy(data map[string]any) Settings {
	if s, ok := existingAutomation(data); ok {
		return s
	}
	mode := legacyReachabilityMode(data)
	fallback := legacyFallbackActive(data)
	preset := canonicalPreset(mode, fallback)
	active := legacyActiveChecks(data, mode)

	s := Defaults()
	s.Preset = preset
	s.DefaultPath = legacyDefaultPath(data)
	s.Capture = legacyCapture(data)
	s.Overrides = Switches{}
	switch preset {
	case PresetProfile:
		// profiles → profile: базовая матрица profile; старые лимиты и
		// правила остаются в ключах reachability/routing_profiles.
	case PresetAutomatic:
		if mode == "all_captured" {
			// automatic с прежними ограничениями all_captured.
			s.Overrides[SwitchSelectNode] = false
			s.Overrides[SwitchSwitchNode] = false
			s.Overrides[SwitchMultiNode] = false
			s.Overrides[SwitchSelectStrategy] = false
			s.Overrides[SwitchHealModules] = false
			s.Overrides[SwitchSpeedConfirm] = SpeedConfirmOff
			s.Overrides[SwitchActiveChecks] = active
			s.Overrides[SwitchFallback] = fallback
		} else {
			// legacy off с активным встроенным fallback: сохранить только
			// fallback, новые автоматические действия запретить.
			s.Overrides[SwitchUseCatalog] = false
			s.Overrides[SwitchUnknownDestinations] = UnknownDefaultPath
			s.Overrides[SwitchSelectPath] = false
			s.Overrides[SwitchFallback] = true
			s.Overrides[SwitchSelectNode] = false
			s.Overrides[SwitchSwitchNode] = false
			s.Overrides[SwitchMultiNode] = false
			s.Overrides[SwitchSelectStrategy] = false
			s.Overrides[SwitchRestoreDirect] = false
			s.Overrides[SwitchHealModules] = false
			s.Overrides[SwitchActiveChecks] = ActiveChecksOff
			s.Overrides[SwitchSpeedConfirm] = SpeedConfirmOff
		}
	}
	if preset != PresetManual && active == ActiveChecksConfigured {
		s.Budget = BudgetBalanced
	} else {
		s.Budget = BudgetPassive
	}
	s.Custom = len(s.Overrides) > 0
	return s
}

// ResolveLegacy — проверка совместимости нового Settings со старыми
// полями reachability.mode и xray_stream_fallback. Возвращает s без
// изменений, если противоречия нет; иначе ошибку ErrConflict (одновременно
// совместимую с ErrInvalid), чтобы интегратор вернул INVALID_PARAMS.
//
// Правила:
//   - legacyMode "" — данных нет, проверка не выполняется;
//   - "profiles" требует preset profile;
//   - "all_captured" требует preset automatic;
//   - "off": preset manual/profile несовместим с legacyFallback=true
//     (встроенный fallback нельзя отключить молча); preset automatic
//     требует, чтобы effective fallback равнялся legacyFallback;
//   - иное значение legacyMode — ErrInvalid.
func ResolveLegacy(s Settings, legacyMode string, legacyFallback bool) (Settings, error) {
	if err := s.Validate(); err != nil {
		return Settings{}, err
	}
	switch legacyMode {
	case "":
		return s, nil
	case "off":
		eff := s.Effective()
		switch s.Preset {
		case PresetManual, PresetProfile:
			if legacyFallback {
				return Settings{}, conflictf(
					"legacy reachability.mode=off с xray_stream_fallback=true несовместим с preset %s: нужен preset automatic",
					s.Preset)
			}
		case PresetAutomatic:
			got, _ := eff[SwitchFallback].Effective.(bool)
			if got != legacyFallback {
				return Settings{}, conflictf(
					"legacy reachability.mode=off: xray_stream_fallback=%t противоречит effective fallback=%t preset automatic",
					legacyFallback, got)
			}
		}
		return s, nil
	case "profiles":
		if s.Preset != PresetProfile {
			return Settings{}, conflictf(
				"legacy reachability.mode=profiles несовместим с preset %s: требуется preset profile", s.Preset)
		}
		return s, nil
	case "all_captured":
		if s.Preset != PresetAutomatic {
			return Settings{}, conflictf(
				"legacy reachability.mode=all_captured несовместим с preset %s: требуется preset automatic", s.Preset)
		}
		return s, nil
	}
	return Settings{}, invalidf("legacy reachability.mode %q вне off/profiles/all_captured", legacyMode)
}

func existingAutomation(data map[string]any) (Settings, bool) {
	if data == nil {
		return Settings{}, false
	}
	raw, ok := data["automation"]
	if !ok {
		return Settings{}, false
	}
	obj, ok := raw.(map[string]any)
	if !ok {
		return Settings{}, false
	}
	s, err := Parse(obj)
	if err != nil {
		return Settings{}, false
	}
	return s, true
}

func canonicalPreset(mode string, fallback bool) Preset {
	switch mode {
	case "profiles":
		return PresetProfile
	case "all_captured":
		return PresetAutomatic
	default:
		if fallback {
			return PresetAutomatic
		}
		return PresetManual
	}
}

func legacyReachabilityMode(data map[string]any) string {
	if data == nil {
		return "off"
	}
	obj, ok := data["reachability"].(map[string]any)
	if !ok {
		return "off"
	}
	mode, _ := obj["mode"].(string)
	switch mode {
	case "profiles", "all_captured", "off":
		return mode
	}
	return "off"
}

// legacyFallbackActive — действовал ли встроенный xray_stream_fallback.
// Отсутствие ключа соответствует дефолту ядра routing.DefaultStreamFallback=true.
func legacyFallbackActive(data map[string]any) bool {
	if data == nil {
		return true
	}
	if v, ok := data["xray_stream_fallback"].(bool); ok {
		return v
	}
	return true
}

// legacyActiveChecks — активные проверки legacy reachability: для
// profiles/all_captured по умолчанию configured, для off — off.
func legacyActiveChecks(data map[string]any, mode string) string {
	if mode != "profiles" && mode != "all_captured" {
		return ActiveChecksOff
	}
	if data != nil {
		if obj, ok := data["reachability"].(map[string]any); ok {
			if s, ok := obj["active_checks"].(string); ok {
				if s == "off" {
					return ActiveChecksOff
				}
				if s == "configured" {
					return ActiveChecksConfigured
				}
			}
		}
	}
	return ActiveChecksConfigured
}

// legacyDefaultPath — старый routing_mode=all направлял неизвестное в VPN.
func legacyDefaultPath(data map[string]any) Path {
	if data != nil {
		if mode, ok := data["routing_mode"].(string); ok && mode == "all" {
			return PathProxy
		}
	}
	return PathDirect
}

// legacyCapture — tun_enabled → tun; xray_system_proxy (дефолт true) →
// system_proxy; иначе existing.
func legacyCapture(data map[string]any) Capture {
	if data != nil {
		if tun, ok := data["tun_enabled"].(bool); ok && tun {
			return CaptureTun
		}
		if sp, ok := data["xray_system_proxy"].(bool); ok {
			if sp {
				return CaptureSystemProxy
			}
			return CaptureExisting
		}
	}
	return CaptureSystemProxy
}
