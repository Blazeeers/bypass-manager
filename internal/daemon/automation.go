package daemon

import "github.com/Blazeeers/bypass-manager/internal/domain/automation"

// automationForData — нормализованные настройки автоматики: сохранённый
// объект automation или производный от legacy-полей через FromLegacy.
func automationForData(data map[string]any) automation.Settings {
	return automation.FromLegacy(data)
}

// storedAutomation — сохранённый валидный объект automation.
func storedAutomation(data map[string]any) (automation.Settings, bool) {
	raw, ok := data["automation"]
	if !ok {
		return automation.Settings{}, false
	}
	obj, ok := raw.(map[string]any)
	if !ok {
		return automation.Settings{}, false
	}
	s, err := automation.Parse(obj)
	if err != nil {
		return automation.Settings{}, false
	}
	return s, true
}

// legacyAutomationFieldsPresent — legacy-поля задают режим: есть непустой
// объект reachability или routing_profiles.
func legacyAutomationFieldsPresent(data map[string]any) bool {
	if rc, ok := data["reachability"].(map[string]any); ok && len(rc) > 0 {
		return true
	}
	if prof, ok := data["routing_profiles"].(map[string]any); ok && len(prof) > 0 {
		return true
	}
	return false
}

// legacyReachabilityModeValue — reachability.mode из данных; "" — данных нет
// (ResolveLegacy такую проверку пропускает).
func legacyReachabilityModeValue(data map[string]any) string {
	rc, ok := data["reachability"].(map[string]any)
	if !ok {
		return ""
	}
	mode, _ := rc["mode"].(string)
	return mode
}

// legacyFallbackValue — значение xray_stream_fallback (дефолт ядра true).
func legacyFallbackValue(data map[string]any) bool {
	if v, ok := data["xray_stream_fallback"].(bool); ok {
		return v
	}
	return true
}

// automationSwitchStatesView — переключатели с полным State для settings.get.
func automationSwitchStatesView(eff map[automation.Switch]automation.State) map[string]any {
	out := make(map[string]any, len(eff))
	for sw, st := range eff {
		out[string(sw)] = map[string]any{
			"desired":   st.Desired,
			"effective": st.Effective,
			"source":    string(st.Source),
			"reason":    st.Reason,
		}
	}
	return out
}

// automationEffectiveView — имя переключателя → эффективное значение.
func automationEffectiveView(eff map[automation.Switch]automation.State) map[string]any {
	out := make(map[string]any, len(eff))
	for sw, st := range eff {
		out[string(sw)] = st.Effective
	}
	return out
}

// automationGetResponse — верхнеуровневое поле automation ответа settings.get.
// Constraints пустые: Effective() — базовая политика preset+overrides.
func automationGetResponse(data map[string]any) map[string]any {
	s := automationForData(data)
	eff := s.Effective()
	legacy := make(map[string]any, len(data))
	for k, v := range data {
		if k == "automation" {
			continue
		}
		legacy[k] = v
	}
	allow := make([]string, len(s.Pool.Allow))
	copy(allow, s.Pool.Allow)
	_, migrated := data["automation_backup"]
	return map[string]any{
		"preset":       string(s.Preset),
		"custom":       s.Custom,
		"switches":     automationSwitchStatesView(eff),
		"budget_bytes": automation.BudgetBytes(s.Budget),
		"pool": map[string]any{
			"allow":     allow,
			"max_ready": s.Pool.MaxReady,
		},
		"capture": string(s.Capture),
		"compatibility": map[string]any{
			"legacy_preset": string(automation.CanonicalPresetFromLegacy(legacy)),
			"migrated":      migrated,
		},
	}
}
