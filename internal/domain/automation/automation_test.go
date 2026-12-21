package automation

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
)

func TestDefaults(t *testing.T) {
	s := Defaults()
	if s.Version != 1 || s.Preset != PresetAutomatic || s.DefaultPath != PathDirect ||
		s.Budget != BudgetBalanced || s.Capture != CaptureExisting || s.Custom ||
		s.Pool.MaxReady != DefaultPoolMaxReady || len(s.Pool.Allow) != 0 || len(s.Overrides) != 0 {
		t.Fatalf("Defaults: %+v", s)
	}
	if err := s.Validate(); err != nil {
		t.Fatalf("Defaults.Validate: %v", err)
	}
	if len(AllSwitches()) != 23 {
		t.Fatalf("AllSwitches: %d", len(AllSwitches()))
	}
}

// matrix — ожидаемая матрица Effective раздела 4 плана (все 23 переключателя).
func matrix() map[Preset]map[Switch]any {
	return map[Preset]map[Switch]any{
		PresetManual: {
			SwitchUseCatalog:          false,
			SwitchUnknownDestinations: UnknownDefaultPath,
			SwitchSelectPath:          false,
			SwitchFallback:            false,
			SwitchSelectNode:          false,
			SwitchSwitchNode:          false,
			SwitchAskBeforeSwitch:     true,
			SwitchMultiNode:           false,
			SwitchSelectStrategy:      false,
			SwitchRestoreDirect:       false,
			SwitchHealModules:         false,
			SwitchPassive:             true,
			SwitchGoodput:             true,
			SwitchLatency:             true,
			SwitchLoss:                true,
			SwitchJitter:              true,
			SwitchActiveChecks:        ActiveChecksOff,
			SwitchSpeedConfirm:        SpeedConfirmOff,
			SwitchPreserveFlows:       true,
			SwitchRespectMetered:      true,
			SwitchWarnUnavailable:     true,
			SwitchNotifySwitches:      false,
			SwitchForceReconnect:      false,
		},
		PresetProfile: {
			SwitchUseCatalog:          true,
			SwitchUnknownDestinations: UnknownDefaultPath,
			SwitchSelectPath:          false,
			SwitchFallback:            false,
			SwitchSelectNode:          false,
			SwitchSwitchNode:          false,
			SwitchAskBeforeSwitch:     true,
			SwitchMultiNode:           false,
			SwitchSelectStrategy:      false,
			SwitchRestoreDirect:       false,
			SwitchHealModules:         false,
			SwitchPassive:             true,
			SwitchGoodput:             true,
			SwitchLatency:             true,
			SwitchLoss:                true,
			SwitchJitter:              true,
			SwitchActiveChecks:        ActiveChecksOff,
			SwitchSpeedConfirm:        SpeedConfirmOff,
			SwitchPreserveFlows:       true,
			SwitchRespectMetered:      true,
			SwitchWarnUnavailable:     true,
			SwitchNotifySwitches:      false,
			SwitchForceReconnect:      false,
		},
		PresetAutomatic: {
			SwitchUseCatalog:          true,
			SwitchUnknownDestinations: UnknownAuto,
			SwitchSelectPath:          true,
			SwitchFallback:            true,
			SwitchSelectNode:          true,
			SwitchSwitchNode:          true,
			SwitchAskBeforeSwitch:     true,
			SwitchMultiNode:           true,
			SwitchSelectStrategy:      true,
			SwitchRestoreDirect:       true,
			SwitchHealModules:         true,
			SwitchPassive:             true,
			SwitchGoodput:             true,
			SwitchLatency:             true,
			SwitchLoss:                true,
			SwitchJitter:              true,
			SwitchActiveChecks:        ActiveChecksConfigured,
			SwitchSpeedConfirm:        SpeedConfirmOnSuspicion,
			SwitchPreserveFlows:       true,
			SwitchRespectMetered:      true,
			SwitchWarnUnavailable:     true,
			SwitchNotifySwitches:      false,
			SwitchForceReconnect:      false,
		},
	}
}

func TestEffectiveMatrixAllPresets(t *testing.T) {
	want := matrix()
	for _, preset := range []Preset{PresetManual, PresetProfile, PresetAutomatic} {
		t.Run(string(preset), func(t *testing.T) {
			s := Defaults()
			s.Preset = preset
			eff := s.Effective()
			if len(eff) != len(AllSwitches()) {
				t.Fatalf("Effective вернул %d переключателей, ожидалось %d", len(eff), len(AllSwitches()))
			}
			for _, sw := range AllSwitches() {
				st, ok := eff[sw]
				if !ok {
					t.Fatalf("нет состояния для %s", sw)
				}
				if !reflect.DeepEqual(st.Effective, want[preset][sw]) {
					t.Errorf("%s: effective=%v, ожидалось %v", sw, st.Effective, want[preset][sw])
				}
				if !reflect.DeepEqual(st.Desired, want[preset][sw]) {
					t.Errorf("%s: desired=%v, ожидалось %v", sw, st.Desired, want[preset][sw])
				}
				if st.Source != SourcePreset {
					t.Errorf("%s: source=%s, ожидалось preset", sw, st.Source)
				}
				if st.Reason == "" {
					t.Errorf("%s: пустая причина", sw)
				}
			}
		})
	}
}

func TestEffectiveOverrideAndPriorities(t *testing.T) {
	// global override сильнее preset.
	s := Defaults()
	s.Overrides = Switches{SwitchSwitchNode: false}
	eff := s.Effective()
	if eff[SwitchSwitchNode].Effective != false || eff[SwitchSwitchNode].Source != SourceGlobal || eff[SwitchSwitchNode].Desired != false {
		t.Fatalf("global override: %+v", eff[SwitchSwitchNode])
	}

	// profile/rule > global > preset; capability > rule; safety сильнее всех.
	s = Defaults()
	s.Preset = PresetProfile
	s.Overrides = Switches{SwitchFallback: false}
	c := Constraints{
		Profile:    map[Switch]Constraint{SwitchFallback: {Value: true, Reason: "профиль разрешает запасной путь"}},
		Rule:       map[Switch]Constraint{SwitchSelectPath: {Value: true}},
		Capability: map[Switch]Constraint{SwitchSelectPath: {Value: false, Reason: "механизм недоступен"}},
		Safety:     map[Switch]Constraint{SwitchFallback: {Value: false, Reason: "ручной запрет"}},
	}
	eff = s.EffectiveWith(c)
	if eff[SwitchFallback].Effective != false || eff[SwitchFallback].Source != SourceSafety || eff[SwitchFallback].Reason != "ручной запрет" {
		t.Errorf("safety: %+v", eff[SwitchFallback])
	}
	if eff[SwitchSelectPath].Effective != false || eff[SwitchSelectPath].Source != SourceCapability || eff[SwitchSelectPath].Reason != "механизм недоступен" {
		t.Errorf("capability: %+v", eff[SwitchSelectPath])
	}

	// profile сильнее automatic preset: запрет профиля не отменяется режимом.
	s = Defaults()
	c = Constraints{Profile: map[Switch]Constraint{SwitchFallback: {Value: false, Reason: "профиль запрещает fallback"}}}
	eff = s.EffectiveWith(c)
	if eff[SwitchFallback].Effective != false || eff[SwitchFallback].Source != SourceProfile {
		t.Errorf("profile запрет в automatic: %+v", eff[SwitchFallback])
	}

	// profile layer разрешает, rule уточняет.
	s = Defaults()
	s.Preset = PresetProfile
	c = Constraints{Profile: map[Switch]Constraint{SwitchFallback: {Value: true, Reason: "разрешено"}}}
	eff = s.EffectiveWith(c)
	if eff[SwitchFallback].Effective != true || eff[SwitchFallback].Source != SourceProfile {
		t.Errorf("profile разрешение: %+v", eff[SwitchFallback])
	}
	c.Rule = map[Switch]Constraint{SwitchFallback: {Value: false, Reason: "правило запрещает"}}
	eff = s.EffectiveWith(c)
	if eff[SwitchFallback].Effective != false || eff[SwitchFallback].Source != SourceRule || eff[SwitchFallback].Reason != "правило запрещает" {
		t.Errorf("rule сильнее profile: %+v", eff[SwitchFallback])
	}
}

func TestProhibitionsStrongerThanGlobal(t *testing.T) {
	// manual: глобальный override не может включить авто-действия.
	s := Defaults()
	s.Preset = PresetManual
	s.Overrides = Switches{
		SwitchUseCatalog:          true,
		SwitchUnknownDestinations: UnknownAuto,
		SwitchSelectPath:          true,
		SwitchFallback:            true,
		SwitchSelectNode:          true,
		SwitchSwitchNode:          true,
		SwitchMultiNode:           true,
		SwitchSelectStrategy:      true,
		SwitchRestoreDirect:       true,
		SwitchHealModules:         true,
		SwitchActiveChecks:        ActiveChecksConfigured,
		SwitchSpeedConfirm:        SpeedConfirmOnSuspicion,
		SwitchForceReconnect:      true,
	}
	if err := s.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
	want := matrix()[PresetManual]
	eff := s.Effective()
	for _, sw := range []Switch{
		SwitchUseCatalog, SwitchUnknownDestinations, SwitchSelectPath, SwitchFallback,
		SwitchSelectNode, SwitchSwitchNode, SwitchMultiNode, SwitchSelectStrategy,
		SwitchRestoreDirect, SwitchHealModules, SwitchActiveChecks, SwitchSpeedConfirm,
		SwitchForceReconnect,
	} {
		st := eff[sw]
		if !reflect.DeepEqual(st.Effective, want[sw]) {
			t.Errorf("manual %s: effective=%v, ожидалось %v", sw, st.Effective, want[sw])
		}
		if !reflect.DeepEqual(st.Desired, s.Overrides[sw]) {
			t.Errorf("manual %s: desired=%v, ожидалось %v", sw, st.Desired, s.Overrides[sw])
		}
		if st.Source != SourceSafety || st.Reason == "" {
			t.Errorf("manual %s: source=%s reason=%q", sw, st.Source, st.Reason)
		}
	}
	// Даже слой профиля не поднимает manual-запрет.
	c := Constraints{Profile: map[Switch]Constraint{SwitchSelectPath: {Value: true}}}
	eff = s.EffectiveWith(c)
	if eff[SwitchSelectPath].Effective != false || eff[SwitchSelectPath].Source != SourceSafety {
		t.Errorf("manual + profile layer: %+v", eff[SwitchSelectPath])
	}

	// profile: глобальный override не поднимает профильные ограничения...
	s = Defaults()
	s.Preset = PresetProfile
	s.Overrides = Switches{SwitchFallback: true, SwitchSelectNode: true, SwitchActiveChecks: ActiveChecksConfigured}
	eff = s.Effective()
	for _, sw := range []Switch{SwitchFallback, SwitchSelectNode, SwitchActiveChecks} {
		st := eff[sw]
		if !reflect.DeepEqual(st.Effective, matrix()[PresetProfile][sw]) {
			t.Errorf("profile %s: effective=%v, ожидалось %v", sw, st.Effective, matrix()[PresetProfile][sw])
		}
		if st.Source != SourceSafety {
			t.Errorf("profile %s: source=%s, ожидалось safety", sw, st.Source)
		}
	}
	// ...но явное правило профиля может разрешить.
	c = Constraints{Profile: map[Switch]Constraint{SwitchSelectNode: {Value: true, Reason: "явно разрешено профилем"}}}
	eff = s.EffectiveWith(c)
	if eff[SwitchSelectNode].Effective != true || eff[SwitchSelectNode].Source != SourceProfile {
		t.Errorf("profile явное разрешение: %+v", eff[SwitchSelectNode])
	}
	// В profile запрет = значение preset; более строгий global (false) допустим.
	s = Defaults()
	s.Preset = PresetProfile
	s.Overrides = Switches{SwitchPreserveFlows: false}
	eff = s.Effective()
	if eff[SwitchPreserveFlows].Effective != false || eff[SwitchPreserveFlows].Source != SourceGlobal {
		t.Errorf("profile ограничение глобально: %+v", eff[SwitchPreserveFlows])
	}
}

func TestApplyPatchResetOverrides(t *testing.T) {
	base := Defaults()

	// 1. Явный override включает custom, базовый preset сохраняется.
	p, err := base.ApplyPatch(map[string]any{"overrides": map[string]any{"select_node": true}})
	if err != nil {
		t.Fatal(err)
	}
	if !p.Custom || p.Preset != PresetAutomatic || len(base.Overrides) != 0 {
		t.Fatalf("после override: %+v; base=%+v", p, base)
	}
	if p.Effective()[SwitchSelectNode].Effective != true {
		t.Fatal("select_node не применился")
	}

	// 2. Смена preset без reset_overrides сохраняет явные overrides.
	p2, err := p.ApplyPatch(map[string]any{"preset": "manual"})
	if err != nil {
		t.Fatal(err)
	}
	if p2.Preset != PresetManual || !p2.Custom || !reflect.DeepEqual(p2.Overrides, p.Overrides) {
		t.Fatalf("смена preset без reset: %+v", p2)
	}
	// Сохранённый override остаётся desired, но manual-запрет побеждает.
	st := p2.Effective()[SwitchSelectNode]
	if st.Desired != true || st.Effective != false || st.Source != SourceSafety {
		t.Fatalf("сохранённый override в manual: %+v", st)
	}

	// 3. reset_overrides=true сбрасывает прежние overrides и custom.
	p3, err := p2.ApplyPatch(map[string]any{"preset": "manual", "reset_overrides": true})
	if err != nil {
		t.Fatal(err)
	}
	if p3.Preset != PresetManual || p3.Custom || len(p3.Overrides) != 0 {
		t.Fatalf("reset_overrides: %+v", p3)
	}

	// 4. reset_overrides=true без preset тоже очищает overrides.
	p4, err := p.ApplyPatch(map[string]any{"reset_overrides": true})
	if err != nil {
		t.Fatal(err)
	}
	if p4.Preset != PresetAutomatic || p4.Custom || len(p4.Overrides) != 0 {
		t.Fatalf("reset без preset: %+v", p4)
	}

	// 5. reset_overrides вместе с overrides — конфликт.
	if _, err := p.ApplyPatch(map[string]any{
		"reset_overrides": true,
		"overrides":       map[string]any{"fallback": false},
	}); !errors.Is(err, ErrConflict) || !errors.Is(err, ErrInvalid) {
		t.Fatalf("reset+overrides: %v", err)
	}

	// 6. manual/profile и явный глобальный override, включающий запрет, — конфликт.
	if _, err := base.ApplyPatch(map[string]any{
		"preset":    "manual",
		"overrides": map[string]any{"select_node": true},
	}); !errors.Is(err, ErrConflict) || !errors.Is(err, ErrInvalid) {
		t.Fatalf("manual+select_node: %v", err)
	}
	if _, err := base.ApplyPatch(map[string]any{
		"preset":    "manual",
		"overrides": map[string]any{"active_checks": "configured"},
	}); !errors.Is(err, ErrConflict) {
		t.Fatalf("manual+active_checks: %v", err)
	}
	if _, err := base.ApplyPatch(map[string]any{
		"preset":    "profile",
		"overrides": map[string]any{"fallback": true},
	}); !errors.Is(err, ErrConflict) {
		t.Fatalf("profile+fallback: %v", err)
	}
	if _, err := p.ApplyPatch(map[string]any{
		"preset":    "profile",
		"overrides": map[string]any{"select_path": true},
	}); !errors.Is(err, ErrConflict) {
		t.Fatalf("profile+select_path: %v", err)
	}

	// 7. Разрешённые override в manual/profile (ограничения, не включение).
	okManual, err := base.ApplyPatch(map[string]any{
		"preset":    "manual",
		"overrides": map[string]any{"preserve_flows": false, "notify_switches": true},
	})
	if err != nil {
		t.Fatalf("manual с ограничениями: %v", err)
	}
	eff := okManual.Effective()
	if eff[SwitchPreserveFlows].Effective != false || eff[SwitchPreserveFlows].Source != SourceGlobal {
		t.Errorf("preserve_flows: %+v", eff[SwitchPreserveFlows])
	}
	if eff[SwitchNotifySwitches].Effective != true || eff[SwitchNotifySwitches].Source != SourceGlobal {
		t.Errorf("notify_switches: %+v", eff[SwitchNotifySwitches])
	}
	if _, err := base.ApplyPatch(map[string]any{
		"preset":    "profile",
		"overrides": map[string]any{"preserve_flows": false},
	}); err != nil {
		t.Fatalf("profile с ограничением: %v", err)
	}

	// 8. overrides в патче заменяют словарь целиком, остальные поля сохраняются.
	q, err := base.ApplyPatch(map[string]any{
		"overrides": map[string]any{"fallback": false, "select_path": false},
		"budget":    "extended",
		"pool":      map[string]any{"allow": []string{"node-a"}, "max_ready": 1},
	})
	if err != nil {
		t.Fatal(err)
	}
	q2, err := q.ApplyPatch(map[string]any{"overrides": map[string]any{"fallback": false}})
	if err != nil {
		t.Fatal(err)
	}
	if len(q2.Overrides) != 1 || q2.Budget != BudgetExtended || q2.Pool.MaxReady != 1 || len(q2.Pool.Allow) != 1 {
		t.Fatalf("замена overrides/частичный патч: %+v", q2)
	}

	// 9. Ошибки: неизвестный ключ, неверные типы, версия.
	for name, patch := range map[string]map[string]any{
		"неизвестный ключ": {"mode": "manual"},
		"preset не строка": {"preset": 5},
		"preset мусор":     {"preset": "auto"},
		"budget мусор":     {"budget": "cheap"},
		"capture мусор":    {"capture": "driver"},
		"default_path":     {"default_path": "tun"},
		"version 2":        {"version": 2},
		"version строка":   {"version": "1"},
		"overrides мусор":  {"overrides": map[string]any{"select_node": "yes"}},
		"reset не bool":    {"reset_overrides": "yes"},
		"pool max_ready":   {"pool": map[string]any{"max_ready": 5}},
		"custom не bool":   {"custom": 1},
	} {
		if _, err := base.ApplyPatch(patch); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: ожидалась ErrInvalid, получено %v", name, err)
		}
	}
	// Zero-value Settings невалиден.
	if _, err := (Settings{}).ApplyPatch(map[string]any{}); !errors.Is(err, ErrInvalid) {
		t.Errorf("zero Settings: %v", err)
	}
	// Неизвестный ключ overrides.
	if _, err := base.ApplyPatch(map[string]any{
		"overrides": map[string]any{"bogus": true},
	}); !errors.Is(err, ErrInvalid) {
		t.Errorf("неизвестный override: %v", err)
	}
}

func TestParseExampleAndValid(t *testing.T) {
	raw := `{
	  "version": 1,
	  "preset": "automatic",
	  "default_path": "direct",
	  "overrides": {
	    "select_path": true, "fallback": true,
	    "select_node": true, "switch_node": true, "multi_node": true,
	    "ask_before_switch": false, "select_strategy": true,
	    "heal_modules": true, "restore_direct": true,
	    "preserve_flows": true, "force_reconnect": false,
	    "warn_unavailable": true, "notify_switches": false,
	    "respect_metered": true,
	    "passive": true, "goodput": true, "latency": true,
	    "loss": true, "jitter": true,
	    "active_checks": "configured", "speed_confirm": "on_suspicion"
	  },
	  "budget": "balanced",
	  "pool": {"allow": ["node-a","node-b"], "max_ready": 2},
	  "capture": "existing"
	}`
	var data map[string]any
	if err := json.Unmarshal([]byte(raw), &data); err != nil {
		t.Fatal(err)
	}
	s, err := Parse(data)
	if err != nil {
		t.Fatalf("Parse примера: %v", err)
	}
	if s.Version != 1 || s.Preset != PresetAutomatic || s.DefaultPath != PathDirect ||
		s.Budget != BudgetBalanced || s.Capture != CaptureExisting ||
		s.Pool.MaxReady != 2 || !reflect.DeepEqual(s.Pool.Allow, []string{"node-a", "node-b"}) ||
		len(s.Overrides) != 21 || !s.Custom {
		t.Fatalf("пример: %+v", s)
	}
	if s.Overrides[SwitchActiveChecks] != "configured" || s.Overrides[SwitchSpeedConfirm] != "on_suspicion" {
		t.Fatalf("enum overrides: %+v", s.Overrides)
	}
	// Повтор через JSON round-trip.
	b, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	var back Settings
	if err := json.Unmarshal(b, &back); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(s, back) {
		t.Fatalf("round-trip примера: %+v != %+v", s, back)
	}

	// nil и пустой объект — дефолты.
	for _, in := range []map[string]any{nil, {}} {
		d, err := Parse(in)
		if err != nil || !reflect.DeepEqual(d, Defaults()) {
			t.Errorf("Parse(%v): %+v, %v", in, d, err)
		}
	}
	// json.Number/float64/[]string и reset_overrides на входе.
	s, err = Parse(map[string]any{
		"version":         json.Number("1"),
		"preset":          "manual",
		"pool":            map[string]any{"allow": []string{"a"}, "max_ready": float64(4)},
		"reset_overrides": true,
	})
	if err != nil {
		t.Fatalf("Parse с json.Number: %v", err)
	}
	if s.Pool.MaxReady != 4 || len(s.Pool.Allow) != 1 || s.Version != 1 {
		t.Fatalf("Parse с json.Number: %+v", s)
	}
	if _, exists := s.ToMap()["reset_overrides"]; exists {
		t.Fatal("reset_overrides попал в нормализованный ToMap")
	}
	// Отсутствующий pool — дефолтный пул.
	s, err = Parse(map[string]any{"preset": "profile"})
	if err != nil || s.Pool.MaxReady != DefaultPoolMaxReady || s.Pool.Allow == nil || len(s.Pool.Allow) != 0 {
		t.Fatalf("дефолтный pool: %+v, %v", s.Pool, err)
	}
	// Отсутствующий custom выводится из overrides.
	s, err = Parse(map[string]any{"overrides": map[string]any{"fallback": false}})
	if err != nil || !s.Custom {
		t.Fatalf("custom по overrides: %+v, %v", s, err)
	}
}

func TestParseInvalid(t *testing.T) {
	bad := map[string]map[string]any{
		"неизвестный ключ":  {"bogus": 1},
		"версия 2":          {"version": 2},
		"версия 0":          {"version": 0},
		"версия строка":     {"version": "1"},
		"версия дробная":    {"version": 1.5},
		"версия bool":       {"version": true},
		"preset мусор":      {"preset": "auto"},
		"preset число":      {"preset": 1},
		"default_path":      {"default_path": "tun"},
		"default_path числ": {"default_path": 1},
		"budget мусор":      {"budget": "cheap"},
		"budget число":      {"budget": 1},
		"capture мусор":     {"capture": "driver"},
		"capture число":     {"capture": 1},
		"overrides список":  {"overrides": []any{}},
		"overrides строка":  {"overrides": "x"},
		"overrides null":    {"overrides": nil},
		"override неизвест": {"overrides": map[string]any{"select_nodes": true}},
		"override bool":     {"overrides": map[string]any{"select_node": "true"}},
		"override bool 2":   {"overrides": map[string]any{"preserve_flows": 1}},
		"override enum тип": {"overrides": map[string]any{"active_checks": true}},
		"override enum off": {"overrides": map[string]any{"active_checks": "on"}},
		"override speed":    {"overrides": map[string]any{"speed_confirm": "always"}},
		"override unknown":  {"overrides": map[string]any{"unknown_destinations": "proxy"}},
		"override null":     {"overrides": map[string]any{"fallback": nil}},
		"pool строка":       {"pool": "x"},
		"pool null":         {"pool": nil},
		"pool ключ":         {"pool": map[string]any{"bogus": 1}},
		"pool allow строка": {"pool": map[string]any{"allow": "a"}},
		"pool allow число":  {"pool": map[string]any{"allow": []any{1}}},
		"pool allow пусто":  {"pool": map[string]any{"allow": []any{""}}},
		"pool allow проб":   {"pool": map[string]any{"allow": []any{" a"}}},
		"pool allow дубль":  {"pool": map[string]any{"allow": []any{"a", "a"}}},
		"pool max 0":        {"pool": map[string]any{"max_ready": 0}},
		"pool max 5":        {"pool": map[string]any{"max_ready": 5}},
		"pool max строка":   {"pool": map[string]any{"max_ready": "2"}},
		"pool max дробь":    {"pool": map[string]any{"max_ready": 1.5}},
		"custom не bool":    {"custom": "yes"},
		"reset не bool":     {"reset_overrides": "yes"},
		"reset не bool 2":   {"reset_overrides": 1},
	}
	for name, data := range bad {
		if _, err := Parse(data); err == nil {
			t.Errorf("%s: некорректный успех", name)
		} else if !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: ошибка не совместима с ErrInvalid: %v", name, err)
		}
	}
}

func TestValidate(t *testing.T) {
	if err := (Settings{}).Validate(); !errors.Is(err, ErrInvalid) {
		t.Fatalf("zero Settings: %v", err)
	}
	cases := map[string]func(*Settings){
		"version":     func(s *Settings) { s.Version = 2 },
		"preset":      func(s *Settings) { s.Preset = "auto" },
		"path":        func(s *Settings) { s.DefaultPath = "vpn" },
		"budget":      func(s *Settings) { s.Budget = "cheap" },
		"capture":     func(s *Settings) { s.Capture = "driver" },
		"pool max":    func(s *Settings) { s.Pool.MaxReady = 0 },
		"pool max 5":  func(s *Settings) { s.Pool.MaxReady = 5 },
		"pool allow":  func(s *Settings) { s.Pool.Allow = []string{"a", "a"} },
		"pool empty":  func(s *Settings) { s.Pool.Allow = []string{""} },
		"ov key":      func(s *Settings) { s.Overrides = Switches{"bogus": true} },
		"ov type":     func(s *Settings) { s.Overrides = Switches{SwitchSelectNode: "yes"} },
		"ov enum":     func(s *Settings) { s.Overrides = Switches{SwitchActiveChecks: "ON"} },
		"ov bool nil": func(s *Settings) { s.Overrides = Switches{SwitchFallback: nil} },
	}
	for name, mutate := range cases {
		s := Defaults()
		mutate(&s)
		if err := s.Validate(); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: ожидалась ErrInvalid, получено %v", name, err)
		}
	}
}

func TestBudgetBytes(t *testing.T) {
	want := map[Budget]int64{
		BudgetPassive:  0,
		BudgetEconomy:  2 << 20,
		BudgetBalanced: 10 << 20,
		BudgetExtended: 50 << 20,
		"unknown":      0,
	}
	for b, w := range want {
		if got := BudgetBytes(b); got != w {
			t.Errorf("BudgetBytes(%q)=%d, ожидалось %d", b, got, w)
		}
	}
}

func TestMigrateLegacyTable(t *testing.T) {
	type check func(t *testing.T, out map[string]any, s Settings)
	limit := func(t *testing.T, out map[string]any, key string, want any) {
		t.Helper()
		if !reflect.DeepEqual(out[key], want) {
			t.Errorf("ключ %s изменён: %v, ожидалось %v", key, out[key], want)
		}
	}
	cases := []struct {
		name       string
		data       map[string]any
		changed    bool
		preset     Preset
		custom     bool
		budget     Budget
		capture    Capture
		defaultPth Path
		check      check
		resolve    struct {
			mode     string
			fallback bool
		}
	}{
		{
			name:       "пустые данные: legacy off + встроенный fallback по умолчанию",
			data:       map[string]any{},
			changed:    true,
			preset:     PresetAutomatic,
			custom:     true,
			budget:     BudgetPassive,
			capture:    CaptureSystemProxy,
			defaultPth: PathDirect,
			check: func(t *testing.T, out map[string]any, s Settings) {
				eff := s.Effective()
				if eff[SwitchFallback].Effective != true {
					t.Errorf("fallback должен сохраниться: %+v", eff[SwitchFallback])
				}
				if eff[SwitchSelectPath].Effective != false || eff[SwitchSelectNode].Effective != false ||
					eff[SwitchUnknownDestinations].Effective != UnknownDefaultPath ||
					eff[SwitchActiveChecks].Effective != ActiveChecksOff {
					t.Errorf("новые авто-действия не должны включиться: %+v", eff)
				}
			},
			resolve: struct {
				mode     string
				fallback bool
			}{"off", true},
		},
		{
			name: "off без fallback → manual",
			data: map[string]any{
				"reachability":         map[string]any{"mode": "off", "max_entries": 4096, "probe_workers": 3},
				"xray_stream_fallback": false,
				"theme":                "dark",
				"xray_port":            10818,
			},
			changed:    true,
			preset:     PresetManual,
			custom:     false,
			budget:     BudgetPassive,
			capture:    CaptureSystemProxy,
			defaultPth: PathDirect,
			check: func(t *testing.T, out map[string]any, s Settings) {
				limit(t, out, "theme", "dark")
				limit(t, out, "xray_port", 10818)
				rc := out["reachability"].(map[string]any)
				if rc["max_entries"] != 4096 || rc["probe_workers"] != 3 {
					t.Errorf("старые числовые лимиты потеряны: %v", rc)
				}
				if len(s.Overrides) != 0 {
					t.Errorf("manual без overrides: %+v", s.Overrides)
				}
			},
			resolve: struct {
				mode     string
				fallback bool
			}{"off", false},
		},
		{
			name: "profiles → profile, лимиты и профили сохранены",
			data: map[string]any{
				"reachability":         map[string]any{"mode": "profiles", "active_checks": "configured", "max_entries": 4096, "probes_per_minute": 12},
				"routing_profiles":     map[string]any{"p": map[string]any{"rules": []any{}}},
				"routing_active":       "p",
				"xray_stream_fallback": true,
				"youtube_via_vpn":      true,
				"discord_via":          "vpn",
				"telegram_mode":        "tgws",
			},
			changed:    true,
			preset:     PresetProfile,
			custom:     false,
			budget:     BudgetBalanced,
			capture:    CaptureSystemProxy,
			defaultPth: PathDirect,
			check: func(t *testing.T, out map[string]any, s Settings) {
				limit(t, out, "routing_active", "p")
				limit(t, out, "youtube_via_vpn", true)
				limit(t, out, "discord_via", "vpn")
				limit(t, out, "telegram_mode", "tgws")
				if _, ok := out["routing_profiles"].(map[string]any); !ok {
					t.Error("routing_profiles потерян")
				}
				rc := out["reachability"].(map[string]any)
				if rc["max_entries"] != 4096 || rc["probes_per_minute"] != 12 {
					t.Errorf("числовые лимиты потеряны: %v", rc)
				}
			},
			resolve: struct {
				mode     string
				fallback bool
			}{"profiles", true},
		},
		{
			name: "all_captured → automatic с прежними ограничениями, tun + routing_mode=all",
			data: map[string]any{
				"reachability":         map[string]any{"mode": "all_captured", "active_checks": "configured", "max_entries": 8192},
				"xray_stream_fallback": false,
				"routing_mode":         "all",
				"tun_enabled":          true,
			},
			changed:    true,
			preset:     PresetAutomatic,
			custom:     true,
			budget:     BudgetBalanced,
			capture:    CaptureTun,
			defaultPth: PathProxy,
			check: func(t *testing.T, out map[string]any, s Settings) {
				eff := s.Effective()
				if eff[SwitchSelectNode].Effective != false || eff[SwitchSwitchNode].Effective != false ||
					eff[SwitchMultiNode].Effective != false || eff[SwitchSelectStrategy].Effective != false ||
					eff[SwitchHealModules].Effective != false || eff[SwitchSpeedConfirm].Effective != SpeedConfirmOff {
					t.Errorf("прежние ограничения all_captured потеряны: %+v", eff)
				}
				if eff[SwitchActiveChecks].Effective != ActiveChecksConfigured {
					t.Errorf("active_checks: %+v", eff[SwitchActiveChecks])
				}
				if eff[SwitchFallback].Effective != false {
					t.Errorf("fallback должен следовать xray_stream_fallback=false: %+v", eff[SwitchFallback])
				}
				rc := out["reachability"].(map[string]any)
				if rc["max_entries"] != 8192 {
					t.Errorf("лимит потерян: %v", rc)
				}
			},
			resolve: struct {
				mode     string
				fallback bool
			}{"all_captured", false},
		},
		{
			name: "all_captured с active_checks=off и без системного прокси",
			data: map[string]any{
				"reachability":         map[string]any{"mode": "all_captured", "active_checks": "off"},
				"xray_stream_fallback": true,
				"xray_system_proxy":    false,
			},
			changed:    true,
			preset:     PresetAutomatic,
			custom:     true,
			budget:     BudgetPassive,
			capture:    CaptureExisting,
			defaultPth: PathDirect,
			check: func(t *testing.T, out map[string]any, s Settings) {
				if s.Overrides[SwitchActiveChecks] != ActiveChecksOff {
					t.Errorf("active_checks override: %v", s.Overrides[SwitchActiveChecks])
				}
				if s.Effective()[SwitchActiveChecks].Effective != ActiveChecksOff {
					t.Error("active_checks должен остаться off")
				}
			},
			resolve: struct {
				mode     string
				fallback bool
			}{"all_captured", true},
		},
		{
			name: "off без ключа fallback (дефолт true) → automatic",
			data: map[string]any{
				"reachability": map[string]any{"mode": "off"},
			},
			changed:    true,
			preset:     PresetAutomatic,
			custom:     true,
			budget:     BudgetPassive,
			capture:    CaptureSystemProxy,
			defaultPth: PathDirect,
			check:      func(t *testing.T, out map[string]any, s Settings) {},
			resolve: struct {
				mode     string
				fallback bool
			}{"off", true},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			// Снимаем снимок входа, чтобы проверить отсутствие мутации.
			before := deepCopyMap(c.data)
			out, changed, err := Migrate(c.data)
			if err != nil {
				t.Fatalf("Migrate: %v", err)
			}
			if changed != c.changed {
				t.Fatalf("changed=%v, ожидалось %v", changed, c.changed)
			}
			if !reflect.DeepEqual(c.data, before) {
				t.Fatalf("входные данные мутированы: %v", c.data)
			}
			raw, ok := out["automation"].(map[string]any)
			if !ok {
				t.Fatalf("automation отсутствует/не объект: %v", out["automation"])
			}
			if _, hasReset := raw["reset_overrides"]; hasReset {
				t.Fatal("reset_overrides записан в хранилище")
			}
			s, err := Parse(raw)
			if err != nil {
				t.Fatalf("Parse(Migrate): %v", err)
			}
			if s.Version != 1 || s.Preset != c.preset || s.Custom != c.custom ||
				s.Budget != c.budget || s.Capture != c.capture || s.DefaultPath != c.defaultPth {
				t.Fatalf("поля: %+v (ожидалось preset=%s custom=%v budget=%s capture=%s path=%s)",
					s, c.preset, c.custom, c.budget, c.capture, c.defaultPth)
			}
			c.check(t, out, s)
			// FromLegacy даёт тот же Settings без мутации.
			if got := FromLegacy(c.data); !reflect.DeepEqual(got, s) {
				t.Errorf("FromLegacy=%+v, ожидалось %+v", got, s)
			}
			if cp := CanonicalPresetFromLegacy(c.data); cp != c.preset {
				t.Errorf("CanonicalPresetFromLegacy=%s, ожидалось %s", cp, c.preset)
			}
			if _, err := ResolveLegacy(s, c.resolve.mode, c.resolve.fallback); err != nil {
				t.Errorf("ResolveLegacy(%q,%v): %v", c.resolve.mode, c.resolve.fallback, err)
			}
			// Идемпотентность: повторный Migrate ничего не меняет.
			out2, changed2, err := Migrate(out)
			if err != nil || changed2 {
				t.Fatalf("повторный Migrate: changed=%v err=%v", changed2, err)
			}
			if !reflect.DeepEqual(out, out2) {
				t.Fatalf("повторный Migrate изменил данные")
			}
		})
	}
}

func TestMigrateExistingAutomationAndIdempotency(t *testing.T) {
	data := map[string]any{
		"automation": Defaults().ToMap(),
		"theme":      "dark",
	}
	before := deepCopyMap(data)
	out, changed, err := Migrate(data)
	if err != nil || changed {
		t.Fatalf("валидный automation: changed=%v err=%v", changed, err)
	}
	if !reflect.DeepEqual(data, before) {
		t.Fatalf("вход изменён")
	}
	if out["theme"] != "dark" {
		t.Fatalf("чужой ключ потерян: %v", out)
	}
	// Идемпотентность.
	out2, changed2, err := Migrate(out)
	if err != nil || changed2 || !reflect.DeepEqual(out, out2) {
		t.Fatalf("идемпотентность: changed=%v err=%v", changed2, err)
	}

	// Невалидный automation — ошибка, без выдумывания замены.
	if out, changed, err := Migrate(map[string]any{"automation": map[string]any{"preset": "bogus"}}); err == nil || changed || out != nil {
		t.Fatalf("невалидный automation: out=%v changed=%v err=%v", out, changed, err)
	} else if !errors.Is(err, ErrInvalid) {
		t.Fatalf("ошибка не ErrInvalid: %v", err)
	}
	if _, _, err := Migrate(map[string]any{"automation": "x"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("automation не объект: %v", err)
	}
	// Невалидный automation не мешает чтению legacy через FromLegacy.
	if cp := CanonicalPresetFromLegacy(map[string]any{"automation": map[string]any{"preset": "bogus"}}); cp != PresetAutomatic {
		t.Errorf("CanonicalPresetFromLegacy при мусорном automation=%s", cp)
	}
}

func TestFromLegacyReadOnlyAndExisting(t *testing.T) {
	data := map[string]any{
		"reachability": map[string]any{"mode": "profiles", "max_entries": 4096},
	}
	before := deepCopyMap(data)
	s := FromLegacy(data)
	if s.Preset != PresetProfile || s.Budget != BudgetBalanced {
		t.Fatalf("FromLegacy profiles: %+v", s)
	}
	if !reflect.DeepEqual(data, before) {
		t.Fatalf("FromLegacy мутировал вход")
	}
	// Готовый automation читается как есть.
	custom := Defaults()
	custom.Preset = PresetManual
	custom.Budget = BudgetExtended
	custom.Pool = Pool{Allow: []string{"n1"}, MaxReady: 1}
	got := FromLegacy(map[string]any{"automation": custom.ToMap(), "reachability": map[string]any{"mode": "all_captured"}})
	if !reflect.DeepEqual(got, custom) {
		t.Fatalf("FromLegacy готового automation: %+v != %+v", got, custom)
	}
	if cp := CanonicalPresetFromLegacy(map[string]any{"automation": custom.ToMap()}); cp != PresetManual {
		t.Fatalf("CanonicalPresetFromLegacy готового automation=%s", cp)
	}
}

func TestResolveLegacy(t *testing.T) {
	valid := func(preset Preset, overrides Switches) Settings {
		s := Defaults()
		s.Preset = preset
		s.Overrides = overrides
		s.Custom = len(overrides) > 0
		return s
	}
	ok := []struct {
		name     string
		s        Settings
		mode     string
		fallback bool
	}{
		{"пустой режим", Defaults(), "", true},
		{"profiles + profile", valid(PresetProfile, nil), "profiles", true},
		{"all_captured + automatic", valid(PresetAutomatic, nil), "all_captured", true},
		{"off без fallback + manual", valid(PresetManual, nil), "off", false},
		{"off с fallback + automatic c fallback", valid(PresetAutomatic, nil), "off", true},
		{"off без fallback + automatic с fallback=false", valid(PresetAutomatic, Switches{SwitchFallback: false}), "off", false},
	}
	for _, c := range ok {
		if _, err := ResolveLegacy(c.s, c.mode, c.fallback); err != nil {
			t.Errorf("%s: неожиданная ошибка %v", c.name, err)
		}
	}
	bad := []struct {
		name     string
		s        Settings
		mode     string
		fallback bool
	}{
		{"profiles + automatic", valid(PresetAutomatic, nil), "profiles", true},
		{"profiles + manual", valid(PresetManual, nil), "profiles", false},
		{"all_captured + manual", valid(PresetManual, nil), "all_captured", false},
		{"all_captured + profile", valid(PresetProfile, nil), "all_captured", true},
		{"off с fallback + manual", valid(PresetManual, nil), "off", true},
		{"off с fallback + profile", valid(PresetProfile, nil), "off", true},
		{"off без fallback + automatic", valid(PresetAutomatic, nil), "off", false},
		{"off с fallback + automatic с fallback=false", valid(PresetAutomatic, Switches{SwitchFallback: false}), "off", true},
	}
	for _, c := range bad {
		_, err := ResolveLegacy(c.s, c.mode, c.fallback)
		if !errors.Is(err, ErrConflict) || !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: ожидался ErrConflict/ErrInvalid, получено %v", c.name, err)
		}
	}
	if _, err := ResolveLegacy(Defaults(), "bogus", false); !errors.Is(err, ErrInvalid) || errors.Is(err, ErrConflict) {
		t.Errorf("неизвестный legacy mode: %v", err)
	}
	if _, err := ResolveLegacy(Settings{}, "", false); !errors.Is(err, ErrInvalid) {
		t.Errorf("невалидный Settings: %v", err)
	}
}

func TestJSONRoundTrip(t *testing.T) {
	samples := []struct {
		name string
		make func() Settings
	}{
		{"defaults", Defaults},
		{"manual с ограничением", func() Settings {
			s := Defaults()
			s.Preset = PresetManual
			s.Overrides = Switches{SwitchPreserveFlows: false, SwitchNotifySwitches: true}
			s.Custom = true
			s.Pool = Pool{Allow: []string{"a", "b"}, MaxReady: 1}
			s.Budget = BudgetEconomy
			s.Capture = CaptureTun
			s.DefaultPath = PathBlock
			return s
		}},
		{"profile", func() Settings {
			s := Defaults()
			s.Preset = PresetProfile
			s.Overrides = Switches{SwitchFallback: false, SwitchActiveChecks: ActiveChecksConfigured}
			s.Custom = true
			return s
		}},
		{"automatic полный", func() Settings {
			s := Defaults()
			s.Budget = BudgetExtended
			s.Capture = CaptureSystemProxy
			s.DefaultPath = PathProxy
			s.Overrides = Switches{
				SwitchSelectPath: true, SwitchFallback: true, SwitchSelectNode: true,
				SwitchSwitchNode: true, SwitchMultiNode: true, SwitchAskBeforeSwitch: false,
				SwitchSelectStrategy: true, SwitchHealModules: true, SwitchRestoreDirect: true,
				SwitchActiveChecks: ActiveChecksConfigured, SwitchSpeedConfirm: SpeedConfirmOnSuspicion,
				SwitchPreserveFlows: true, SwitchRespectMetered: true, SwitchWarnUnavailable: true,
				SwitchNotifySwitches: false, SwitchForceReconnect: false,
				SwitchPassive: true, SwitchGoodput: true, SwitchLatency: true, SwitchLoss: true, SwitchJitter: true,
				SwitchUseCatalog: true, SwitchUnknownDestinations: UnknownAuto,
			}
			s.Custom = true
			return s
		}},
		{"мигрированный all_captured", func() Settings {
			out, _, err := Migrate(map[string]any{
				"reachability": map[string]any{"mode": "all_captured", "active_checks": "off"},
			})
			if err != nil {
				panic(err)
			}
			s, err := Parse(out["automation"].(map[string]any))
			if err != nil {
				panic(err)
			}
			return s
		}},
	}
	for _, c := range samples {
		t.Run(c.name, func(t *testing.T) {
			s := c.make()
			b, err := json.Marshal(s)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(b), "reset_overrides") {
				t.Fatalf("reset_overrides в JSON: %s", b)
			}
			var back Settings
			if err := json.Unmarshal(b, &back); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(s, back) {
				t.Fatalf("round-trip: %+v != %+v", s, back)
			}
			// ToMap → JSON → Parse тоже сходится.
			raw, err := json.Marshal(s.ToMap())
			if err != nil {
				t.Fatal(err)
			}
			var m map[string]any
			if err := json.Unmarshal(raw, &m); err != nil {
				t.Fatal(err)
			}
			parsed, err := Parse(m)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(s, parsed) {
				t.Fatalf("ToMap round-trip: %+v != %+v", s, parsed)
			}
		})
	}
	// Ошибки UnmarshalJSON: структурные ошибки — ErrInvalid, синтаксический
	// мусор отсекается encoding/json до вызова UnmarshalJSON.
	for _, raw := range []string{
		`{"preset":"bogus"}`,
		`{"version":2}`,
		`{"overrides":{"select_node":"yes"}}`,
		`{"bogus":1}`,
	} {
		var s Settings
		if err := json.Unmarshal([]byte(raw), &s); !errors.Is(err, ErrInvalid) {
			t.Errorf("UnmarshalJSON(%s): %v", raw, err)
		}
	}
	for _, raw := range []string{`not json`, `{} {}`, `[]`} {
		var s Settings
		if err := json.Unmarshal([]byte(raw), &s); err == nil {
			t.Errorf("UnmarshalJSON(%s): некорректный успех", raw)
		}
	}
	// reset_overrides допустим только как входная команда и не хранится.
	var withReset Settings
	if err := json.Unmarshal([]byte(`{"reset_overrides":true}`), &withReset); err != nil {
		t.Fatalf("reset_overrides на входе JSON: %v", err)
	}
	if !reflect.DeepEqual(withReset, Defaults()) {
		t.Fatalf("reset_overrides не должен сохраняться: %+v", withReset)
	}
}

func deepCopyMap(m map[string]any) map[string]any {
	if m == nil {
		return nil
	}
	out := make(map[string]any, len(m))
	for k, v := range m {
		switch t := v.(type) {
		case map[string]any:
			out[k] = deepCopyMap(t)
		case []any:
			list := make([]any, len(t))
			for i, it := range t {
				if sub, ok := it.(map[string]any); ok {
					list[i] = deepCopyMap(sub)
				} else {
					list[i] = it
				}
			}
			out[k] = list
		default:
			out[k] = v
		}
	}
	return out
}
