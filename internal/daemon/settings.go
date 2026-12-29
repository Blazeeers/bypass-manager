package daemon

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"

	"github.com/Blazeeers/bypass-manager/internal/domain/automation"
	"github.com/Blazeeers/bypass-manager/internal/domain/quality"
	"github.com/Blazeeers/bypass-manager/internal/domain/routing"
	"github.com/Blazeeers/bypass-manager/internal/kernel/operations"
	"github.com/Blazeeers/bypass-manager/internal/observability"
	"github.com/Blazeeers/bypass-manager/internal/protocol"
	"github.com/Blazeeers/bypass-manager/internal/storage"
)

// maskedSettings — значение скрытого ключа настроек (маскирование контракта).
const maskedSettings = "[скрыто]"

// handleSettingsGet — настройки профиля (state.Data): все ключи или
// выбранные (keys); чувствительные ключи маскируются (masking: secret).
func (s *Server) handleSettingsGet(params map[string]any) (map[string]any, *protocol.Error) {
	st, err := s.store.Load()
	if err != nil {
		return nil, protocol.InternalError("чтение настроек")
	}
	wanted := []string{}
	keysGiven := false
	if keys, ok := params["keys"].([]any); ok {
		keysGiven = true
		for _, k := range keys {
			if name, ok := k.(string); ok {
				wanted = append(wanted, name)
			}
		}
	} else {
		for name := range st.Data {
			wanted = append(wanted, name)
		}
		// F02: секреты видны как ключи настроек (маскируются) по ссылкам.
		for _, ref := range secretRefs(st) {
			wanted = append(wanted, ref)
		}
		// Автоматика: сохранённая или производная от legacy (без записи).
		if _, ok := st.Data["automation"]; !ok && legacyAutomationFieldsPresent(st.Data) {
			wanted = append(wanted, "automation")
		}
	}
	if !keysGiven {
		wanted = append(wanted, "capture_mode", "routing_mode")
	}
	effective := routing.SettingsFrom(st.Data)
	storedAuto, hasStoredAuto := storedAutomation(st.Data)
	out := map[string]any{}
	for _, name := range wanted {
		if !settingKey(name) {
			continue
		}
		switch name {
		case "capture_mode":
			out[name] = effective.CaptureMode
			continue
		case "routing_mode":
			out[name] = effective.Mode
			continue
		}
		if name == "automation" {
			switch {
			case hasStoredAuto:
				out[name] = storedAuto.ToMap()
			case keysGiven || legacyAutomationFieldsPresent(st.Data):
				out[name] = automation.FromLegacy(st.Data).ToMap()
			}
			continue
		}
		if name == "service_catalog" {
			if _, ok := st.Data[name]; ok || keysGiven {
				catMap := routing.SettingsFrom(st.Data).ServiceCatalog.ToMap()
				applyCatalogMeta(catMap, st.Data)
				out[name] = catMap
			}
			continue
		}
		if observability.MaskKey(name) {
			// F02: значение живёт в хранилище секретов; наличие ключа
			// видно по ссылке (secret_refs) — открытое поле в состояние
			// не возвращается.
			if _, ok := st.Data[name]; ok || hasSecretRef(st, name) {
				out[name] = maskedSettings
			}
			continue
		}
		value, ok := st.Data[name]
		if !ok {
			continue
		}
		out[name] = observability.MaskDTO(value)
	}
	return map[string]any{
		"settings":   out,
		"config_rev": st.Revision,
		"automation": automationGetResponse(st.Data),
	}, nil
}

// handleSettingsPatch — точечное изменение настроек (Q4-G02):
// идемпотентность по operation_id (журнал), проверка expected_config_rev
// (STALE_REVISION), запись через Store.Save (новая ревизия). Тело патча
// не логируется (masking: patch).
func (s *Server) handleSettingsPatch(params map[string]any) (map[string]any, *protocol.Error) {
	id, _ := params["operation_id"].(string)
	patch, _ := params["patch"].(map[string]any)
	revNumber, _ := params["expected_config_rev"].(json.Number)
	expected, convErr := revNumber.Int64()
	if len(patch) == 0 {
		return nil, protocol.InvalidParams("недопустимые поля или типы настроек")
	}
	for k, v := range patch {
		if err := validatePatchField(k, v); err != nil {
			return nil, protocol.InvalidParams(err.Error())
		}
	}
	if err := routing.ValidateCapturePatch(patch); err != nil {
		return nil, protocol.InvalidParams(err.Error())
	}
	if id == "" || convErr != nil {
		return nil, protocol.InvalidParams("нужны operation_id и expected_config_rev")
	}
	s.operationMu.Lock()
	defer s.operationMu.Unlock()
	digest := operations.Fingerprint(params)
	if result, perr := s.checkPriorOperation(id, "settings.patch", digest); perr != nil {
		return nil, perr
	} else if result != nil {
		return result, nil
	}
	return s.applySettingsPatch(id, "settings.patch", digest, patch, expected, func(rev int) map[string]any {
		return map[string]any{"operation_id": id, "config_rev": rev}
	})
}

// applySettingsPatch — применение патча настроек под operationMu (общий
// хелпер settings.patch и routing.respond change_profile): кандидат,
// expected_config_rev, журнал operation_id, wakeRouting и аннулирование
// pending-токенов. wrap собирает итог операции, в т.ч. для повтора из журнала.
func (s *Server) applySettingsPatch(id, method, digest string, patch map[string]any, expected int64, wrap func(int) map[string]any) (map[string]any, *protocol.Error) {
	st, err := s.store.Load()
	if err != nil {
		return nil, protocol.InternalError("чтение настроек")
	}
	if activeUpdateTransaction(st) != nil {
		return nil, protocol.NewError(protocol.KindUpdateInProgress, "подготовлено обновление")
	}
	if int64(st.Revision) != expected {
		return nil, protocol.NewError(protocol.KindStaleRevision,
			fmt.Sprintf("ревизия настроек: ожидается %d, фактическая %d", expected, st.Revision))
	}
	if mode, ok := patch["mode"].(string); ok && (mode == "all" || mode == "blocked") {
		if _, explicit := patch["routing_mode"]; !explicit {
			patch = maps.Clone(patch)
			patch["routing_mode"] = mode
		}
	}
	base := make(map[string]any, len(st.Data))
	for k, v := range st.Data {
		base[k] = v
	}
	candidate := make(map[string]any, len(st.Data)+len(patch))
	for k, v := range base {
		candidate[k] = v
	}
	for k, v := range patch {
		candidate[k] = v
	}
	// Ручная правка каталога в обход пакета: метаданные пакета и снимок
	// отката больше не соответствуют состоянию — сбрасываем, чтобы откат
	// не затёр ручные изменения.
	if _, ok := patch["service_catalog"]; ok {
		delete(candidate, keyServiceCatalogMeta)
		delete(candidate, keyServiceCatalogBack)
	}
	// Контракт automation: объект заменяет прежний, но поля патча
	// применяются ApplyPatch к текущему Settings (сохранённому или
	// производному от legacy) — отсутствующие поля сохраняют значения.
	if rawAuto, ok := patch["automation"]; ok {
		autoPatch, _ := rawAuto.(map[string]any)
		initial := automation.FromLegacy(base)
		if _, explicit := autoPatch["preset"]; explicit && base["automation"] == nil && !legacyAutomationFieldsPresent(base) {
			initial = automation.Defaults()
		}
		patched, err := initial.ApplyPatch(autoPatch)
		if err != nil {
			return nil, protocol.InvalidParams(err.Error())
		}
		candidate["automation"] = patched.ToMap()
		// An explicit preset drives capture unless the caller supplied both settings.
		if _, legacy := patch["xray_stream_fallback"]; !legacy {
			candidate["xray_stream_fallback"] = effectiveBool(patched.Effective(), automation.SwitchFallback)
		}
		if _, explicit := autoPatch["preset"]; explicit {
			if _, dual := patch["reachability"]; !dual {
				rc := map[string]any{}
				old, _ := candidate["reachability"].(map[string]any)
				for k, v := range old {
					rc[k] = v
				}
				switch patched.Preset {
				case automation.PresetAutomatic:
					rc["mode"] = "all_captured"
				case automation.PresetProfile:
					rc["mode"] = "profiles"
				case automation.PresetManual:
					rc["mode"] = "off"
				}
				candidate["reachability"] = rc
			}
		}
	}
	if perr := checkAutomationCompatibility(candidate); perr != nil {
		return nil, perr
	}
	// Миграция: первый settings.patch на legacy-состоянии без "automation"
	// сохраняет мигрированный объект и резервную копию старых ключей тем
	// же Save; повторный patch ключ уже видит и миграцию не повторяет.
	if _, hasKey := st.Data["automation"]; !hasKey && legacyAutomationFieldsPresent(candidate) {
		if _, hasAuto := candidate["automation"]; !hasAuto {
			migrated, changed, err := automation.Migrate(candidate)
			if err != nil {
				return nil, protocol.InvalidParams(err.Error())
			}
			if changed {
				candidate = migrated
			}
		}
		if _, hasBackup := candidate["automation_backup"]; !hasBackup {
			backup := map[string]any{}
			for _, k := range []string{"reachability", "routing_profiles"} {
				if v, ok := st.Data[k]; ok {
					backup[k] = v
				}
			}
			if len(backup) > 0 {
				candidate["automation_backup"] = backup
			}
		}
		if perr := checkAutomationCompatibility(candidate); perr != nil {
			return nil, perr
		}
	}
	if _, err := routing.ResolveProfiles(candidate); err != nil {
		return nil, protocol.InvalidParams(err.Error())
	}
	entry := map[string]any{"operation_id": id, "method": method, "digest": digest, "status": "pending"}
	if err := s.journal.Append(entry); err != nil {
		return nil, protocol.InternalError("фиксация намерения патча")
	}
	// F02: чувствительные ключи патча — в хранилище секретов (значение
	// разрешается в момент использования); в состояние попадает только
	// ссылка. Открытое поле старого формата не сохраняется.
	secretPatch := map[string]string{}
	for k, v := range patch {
		if isSecretKey(k) {
			text, _ := v.(string)
			secretPatch[k] = text
		}
	}
	data := make(map[string]any, len(candidate))
	for k, v := range candidate {
		if _, ok := secretPatch[k]; ok {
			continue
		}
		data[k] = v
	}
	if catalog, ok := patch["catalog"].(map[string]any); ok {
		nodes, _ := catalog["nodes"].([]any)
		restorePendingSelection(data, nodes)
	}
	prior := map[string]string{}
	for id := range secretPatch {
		if hasSecretRef(st, id) {
			old, err := s.resolveSecret(id)
			if err != nil {
				return nil, protocol.InternalError("чтение секрета настроек")
			}
			prior[id] = old
		}
	}
	for id, value := range secretPatch {
		if err := s.secrets.Set(id, value); err != nil {
			return nil, protocol.InternalError("запись секрета настроек")
		}
	}
	saved, err := s.store.Save(func(st2 *storage.State) {
		st2.Data = data
		for id := range secretPatch {
			delete(st2.Data, id)
			setSecretRef(st2, id)
		}
	})
	if err != nil {
		for id := range secretPatch {
			var restore error
			if old, ok := prior[id]; ok {
				restore = s.secrets.Set(id, old)
			} else {
				restore = s.secrets.Delete(id)
			}
			if restore != nil {
				return nil, protocol.NewError(protocol.KindOutcomeUnknown, "нужна сверка настроек")
			}
		}
		return nil, protocol.InternalError("запись настроек")
	}
	// Мутация настроек будит оркестратор маршрутизации (P0.2.2).
	for key := range patch {
		if key == "automation" || routing.IsSettingsKey(key) {
			s.wakeRouting()
			break
		}
	}
	// Любая смена настроек/профиля аннулирует pending-токены подтверждения
	// и одноразовые разрешения allow_once.
	if a := s.liveReach.Load(); a != nil {
		current := routing.SettingsFrom(saved.Data)
		a.zapretUserOff.Store(current.ZapretUserOff)
		a.tgwsManualOff.Store(current.TgwsManualOff)
		cfg, eff := adaptiveAutomation(saved.Data, current)
		a.live.Store(&liveAutomation{settings: cfg, switches: eff})
		if _, changed := patch["catalog"]; changed {
			a.syncCatalog(saved)
		}
		_, autoPatched := patch["automation"]
		_, hadAutomation := st.Data["automation"]
		_, hasAutomation := saved.Data["automation"]
		autoChanged := autoPatched || hadAutomation != hasAutomation
		_, profChanged := patch[settingQualityProfile]
		_, udpChanged := patch[settingQualityUDPTarget]
		if autoChanged || patch[settingQualityTestTargets] != nil || profChanged || udpChanged {
			a.stopComparison()
			if profChanged || udpChanged {
				a.resetRankStates()
			}
		}
		a.invalidateActions("policy_changed")
	}
	// persist=false: прежний кеш reachability удаляется после успешного
	// применения настройки (план §6).
	if _, ok := data["reachability"]; ok {
		rc := routing.SettingsFrom(saved.Data).Reachability
		s.reachCoord.Configure(rc.MaxEntries, rc.Persist)
		if !rc.Persist && s.reachCache != nil {
			_ = s.reachCache.Delete()
		}
	}
	result := wrap(saved.Revision)
	entry["status"] = "completed"
	entry["result"] = result
	if err := s.journal.Append(entry); err != nil {
		return nil, protocol.NewError(protocol.KindOutcomeUnknown, "итог патча требует сверки")
	}
	return result, nil
}

func settingKey(k string) bool {
	switch k {
	case "mode", "api_key", "profiles", "catalog", "automation", settingQualityTestTargets, settingQualityUDPTarget, settingQualityProfile:
		return true
	}
	// Ключи маршрутизации (P0.2.2): справочник — internal/domain/routing.
	// Ключ "mode" профиля не трогать (режим профиля, не routing_mode).
	return routing.IsSettingsKey(k)
}

func validItems(raw any) bool {
	items, ok := raw.([]any)
	if !ok {
		return false
	}
	seen := map[string]bool{}
	for _, item := range items {
		obj, _ := item.(map[string]any)
		id, _ := obj["id"].(string)
		if id == "" || seen[id] {
			return false
		}
		seen[id] = true
		for k, v := range obj {
			if k != "id" && k != "name" {
				return false
			}
			if _, ok := v.(string); !ok {
				return false
			}
		}
	}
	return true
}

// validatePatchField — проверка типа и значения одного поля патча:
// automation — строго через automation.Parse, ключи маршрутизации —
// справочник routing, остальные — по формату поля.
func validatePatchField(k string, v any) error {
	switch k {
	case "mode", "api_key":
		if _, ok := v.(string); !ok {
			return errors.New("недопустимые поля или типы настроек")
		}
	case "profiles":
		if !validItems(v) {
			return errors.New("недопустимые поля или типы настроек")
		}
	case "catalog":
		obj, _ := v.(map[string]any)
		rev, ok := intParam(obj, "rev")
		if len(obj) != 2 || !ok || rev < 0 || rev > 1<<53-1 || !validItems(obj["nodes"]) {
			return errors.New("недопустимые поля или типы настроек")
		}
	case "automation":
		obj, ok := v.(map[string]any)
		if !ok {
			return errors.New("automation: требуется объект")
		}
		if _, err := automation.Parse(obj); err != nil {
			return err
		}
	case settingQualityTestTargets:
		if _, err := validateQualityTargetList(v, false); err != nil {
			return err
		}
	case settingQualityUDPTarget:
		return validateQualityUDPTargetField(v)
	case settingQualityProfile:
		// JSON-объект профиля: невалидный отклоняет сохранение целиком —
		// прежний профиль остаётся.
		if _, ok := v.(map[string]any); !ok {
			if _, isStr := v.(string); !isStr {
				return errors.New("quality_profile: требуется JSON-объект профиля")
			}
		}
		if _, err := quality.ParseProfile(v); err != nil {
			return err
		}
	default:
		// Ключи маршрутизации: тип и значение — справочник routing
		// (routing_mode/discord_via — строки, флаги — bool, порты —
		// целое 1..65535, xray_routes — объект домен→direct|proxy).
		if routing.IsSettingsKey(k) {
			return routing.ValidateKey(k, v)
		}
		return errors.New("недопустимое поле настроек: " + k)
	}
	return nil
}

func validPatch(p map[string]any) bool {
	if len(p) == 0 {
		return false
	}
	for k, v := range p {
		if validatePatchField(k, v) != nil {
			return false
		}
	}
	return true
}

// checkAutomationCompatibility — automation кандидата не противоречит
// legacy reachability.mode / xray_stream_fallback (automation.ResolveLegacy).
func checkAutomationCompatibility(candidate map[string]any) *protocol.Error {
	raw, ok := candidate["automation"]
	if !ok {
		return nil
	}
	obj, ok := raw.(map[string]any)
	if !ok {
		return protocol.InvalidParams("automation: требуется объект")
	}
	s, err := automation.Parse(obj)
	if err != nil {
		return protocol.InvalidParams(err.Error())
	}
	legacyMode := legacyReachabilityModeValue(candidate)
	if _, err := automation.ResolveLegacy(s, legacyMode, legacyFallbackValue(candidate)); err != nil {
		return protocol.InvalidParams(err.Error())
	}
	return nil
}

func publicSnapshot(data map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range data {
		switch k {
		case "profile", "active_profile", "active_node", "selection_mode", "connection", "panic_disabled", "update_transaction", "update_history", "pending_profile", "effective_profile", "applied_node", "pending_node", "sensitive_refs":
		default:
			if !settingKey(k) {
				continue
			}
		}
		out[k] = v
	}
	effective := routing.SettingsFrom(data)
	out["capture_mode"] = effective.CaptureMode
	out["routing_mode"] = effective.Mode
	return observability.MaskDTO(out).(map[string]any)
}
