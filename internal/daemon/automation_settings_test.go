package daemon

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/Blazeeers/bypass-manager/internal/domain/automation"
	"github.com/Blazeeers/bypass-manager/internal/protocol"
	"github.com/Blazeeers/bypass-manager/internal/storage"
)

func patchSettings(t *testing.T, s *Server, id string, rev int, patch map[string]any) (map[string]any, *protocol.Error) {
	t.Helper()
	return s.dispatch("settings.patch", map[string]any{
		"operation_id":        id,
		"patch":               patch,
		"expected_config_rev": json.Number(fmt.Sprintf("%d", rev)),
	})
}

func automationOf(t *testing.T, raw any) automation.Settings {
	t.Helper()
	obj, ok := raw.(map[string]any)
	if !ok {
		t.Fatalf("automation не объект: %T %v", raw, raw)
	}
	st, err := automation.Parse(obj)
	if err != nil {
		t.Fatalf("automation.Parse: %v", err)
	}
	return st
}

// TestAutomationPatchGet — settings.patch принимает automation (строго через
// automation.Parse), settings.get отдаёт нормализованный объект в settings и
// вычисленную политику верхнего уровня без записи на диск.
func TestAutomationPatchGet(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	// Пустое состояние: settings содержит эффективные режимы, верхний уровень есть.
	out, e := s.dispatch("settings.get", map[string]any{})
	if e != nil {
		t.Fatal(e)
	}
	settings, _ := out["settings"].(map[string]any)
	if len(settings) != 2 || settings["capture_mode"] != "existing_proxy" || settings["routing_mode"] != "blocked" {
		t.Fatalf("пустые настройки: %v", settings)
	}
	top, ok := out["automation"].(map[string]any)
	if !ok {
		t.Fatalf("нет верхнеуровневого automation: %v", out)
	}
	if top["preset"] != "automatic" {
		t.Errorf("пустое состояние: preset = %v, хотим automatic (fallback по умолчанию)", top["preset"])
	}
	switches, _ := top["switches"].(map[string]any)
	if _, ok := switches["unknown_destinations"]; !ok {
		t.Errorf("switches без unknown_destinations: %v", switches)
	}

	out, e = patchSettings(t, s, "op-auto-1", 0, map[string]any{
		"automation": map[string]any{"preset": "manual", "reset_overrides": true, "budget": "economy"},
	})
	if e != nil {
		t.Fatal(e)
	}
	if revOf(t, out) != 1 {
		t.Errorf("config_rev = %v, хотим 1", out["config_rev"])
	}
	st, err := s.store.Load()
	if err != nil {
		t.Fatal(err)
	}
	saved := automationOf(t, st.Data["automation"])
	if saved.Preset != automation.PresetManual || saved.Budget != automation.BudgetEconomy || len(saved.Overrides) != 0 || saved.Custom {
		t.Errorf("сохранённый automation: %+v", saved)
	}
	out, e = s.dispatch("settings.get", map[string]any{})
	if e != nil {
		t.Fatal(e)
	}
	settings, _ = out["settings"].(map[string]any)
	got, ok := settings["automation"].(map[string]any)
	if !ok {
		t.Fatalf("settings.automation отсутствует: %v", settings)
	}
	if got["preset"] != "manual" || got["budget"] != "economy" {
		t.Errorf("settings.automation = %v", got)
	}
	if _, hasReset := got["reset_overrides"]; hasReset {
		t.Error("reset_overrides не должен храниться")
	}
	top, _ = out["automation"].(map[string]any)
	if top["preset"] != "manual" || top["custom"] != false {
		t.Errorf("верхний уровень: %v", top)
	}
	if top["budget_bytes"] != automation.BudgetBytes(automation.BudgetEconomy) {
		t.Errorf("budget_bytes = %v", top["budget_bytes"])
	}
	switches, _ = top["switches"].(map[string]any)
	unk, _ := switches["unknown_destinations"].(map[string]any)
	if unk["effective"] != automation.UnknownDefaultPath || unk["source"] != string(automation.SourcePreset) {
		t.Errorf("manual unknown_destinations: %v", unk)
	}
	compat, _ := top["compatibility"].(map[string]any)
	if compat["migrated"] != false || compat["legacy_preset"] != "manual" {
		t.Errorf("compatibility = %v", compat)
	}
}

// TestAutomationPatchInvalid — неизвестные ключи/типы/версия и конфликты
// overrides отклоняются INVALID_PARAMS с текстом ошибки, ревизия не растёт.
func TestAutomationPatchInvalid(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name  string
		patch map[string]any
		want  string
	}{
		{"не объект", map[string]any{"automation": "manual"}, "объект"},
		{"неизвестный ключ", map[string]any{"automation": map[string]any{"bogus": 1}}, "неизвестный ключ"},
		{"неверный preset", map[string]any{"automation": map[string]any{"preset": "turbo"}}, "preset"},
		{"версия", map[string]any{"automation": map[string]any{"version": 2}}, "version"},
		{"пул", map[string]any{"automation": map[string]any{"pool": map[string]any{"max_ready": 9}}}, "max_ready"},
		{"тип override", map[string]any{"automation": map[string]any{"overrides": map[string]any{"use_catalog": "yes"}}}, "use_catalog"},
		{"reset+overrides", map[string]any{"automation": map[string]any{"reset_overrides": true, "overrides": map[string]any{"select_node": false}}}, "reset_overrides"},
		{"запрет manual", map[string]any{"automation": map[string]any{"preset": "manual", "overrides": map[string]any{"use_catalog": true}}}, "manual"},
	}
	for i, c := range cases {
		_, e := patchSettings(t, s, fmt.Sprintf("op-auto-bad-%d", i), 0, c.patch)
		if e == nil || e.Kind != protocol.KindInvalidParams {
			t.Errorf("%s: ожидался INVALID_PARAMS: %v", c.name, e)
			continue
		}
		if e.Message == "" || !strings.Contains(e.Message, c.want) {
			t.Errorf("%s: текст ошибки %q, ожидалась подстрока %q", c.name, e.Message, c.want)
		}
	}
	st, err := s.store.Load()
	if err != nil {
		t.Fatal(err)
	}
	if st.Revision != 0 {
		t.Errorf("ревизия = %d, хотим 0", st.Revision)
	}
	if _, ok := st.Data["automation"]; ok {
		t.Error("невалидный патч записал automation")
	}
}

// TestAutomationPatchConflictWithLegacy — automation не может противоречить
// legacy reachability.mode; отказ INVALID_PARAMS ничего не сохраняет.
func TestAutomationPatchConflictWithLegacy(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.store.Save(func(st *storage.State) {
		st.Data["reachability"] = map[string]any{"mode": "profiles", "active_checks": "configured", "persist": false}
	}); err != nil {
		t.Fatal(err)
	}
	_, e := patchSettings(t, s, "op-auto-conflict", 1, map[string]any{
		"reachability": map[string]any{"mode": "profiles"},
		"automation":   map[string]any{"preset": "manual", "reset_overrides": true},
	})
	if e == nil || e.Kind != protocol.KindInvalidParams {
		t.Fatalf("ожидался INVALID_PARAMS: %v", e)
	}
	st, err := s.store.Load()
	if err != nil {
		t.Fatal(err)
	}
	if st.Revision != 1 {
		t.Errorf("ревизия выросла при конфликте: %d", st.Revision)
	}
	if _, ok := st.Data["automation"]; ok {
		t.Error("конфликтный патч записал automation")
	}
	if _, ok := st.Data["automation_backup"]; ok {
		t.Error("конфликтный патч записал automation_backup")
	}
	// Совместимый preset profile проходит.
	if _, e := patchSettings(t, s, "op-auto-compatible", 1, map[string]any{
		"automation": map[string]any{"preset": "profile", "reset_overrides": true},
	}); e != nil {
		t.Fatalf("совместимый патч: %v", e)
	}
}

// TestAutomationPatchPartialAndResetOverrides — поля патча применяются к
// текущему Settings (пропущенные сохраняются), reset_overrides очищает
// overrides и custom.
func TestAutomationPatchPartialAndResetOverrides(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, e := patchSettings(t, s, "op-auto-p1", 0, map[string]any{
		"automation": map[string]any{"budget": "economy"},
	}); e != nil {
		t.Fatal(e)
	}
	st, _ := s.store.Load()
	a1 := automationOf(t, st.Data["automation"])
	if a1.Budget != automation.BudgetEconomy || a1.Preset != automation.PresetAutomatic {
		t.Fatalf("после budget: %+v", a1)
	}
	if _, e := patchSettings(t, s, "op-auto-p2", 1, map[string]any{
		"automation": map[string]any{"overrides": map[string]any{"select_node": false}},
	}); e != nil {
		t.Fatal(e)
	}
	st, _ = s.store.Load()
	a2 := automationOf(t, st.Data["automation"])
	if a2.Budget != automation.BudgetEconomy || !a2.Custom || len(a2.Overrides) != 1 || a2.Overrides[automation.SwitchSelectNode] != false {
		t.Errorf("после overrides: %+v", a2)
	}
	if _, e := patchSettings(t, s, "op-auto-p3", 2, map[string]any{
		"automation": map[string]any{"reset_overrides": true},
	}); e != nil {
		t.Fatal(e)
	}
	st, _ = s.store.Load()
	a3 := automationOf(t, st.Data["automation"])
	if a3.Budget != automation.BudgetEconomy || a3.Custom || len(a3.Overrides) != 0 {
		t.Errorf("после reset_overrides: %+v", a3)
	}
	if _, e := patchSettings(t, s, "op-auto-p4", 3, map[string]any{
		"automation": map[string]any{"reset_overrides": true, "overrides": map[string]any{"select_node": false}},
	}); e == nil || e.Kind != protocol.KindInvalidParams {
		t.Errorf("reset_overrides+overrides: %v", e)
	}
}

// TestAutomationMigrationBackupIdempotent — первый patch на legacy-состоянии
// пишет мигрированный automation и резервную копию старых ключей; повторный
// patch не мигрирует заново.
func TestAutomationMigrationBackupIdempotent(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	origRC := map[string]any{"mode": "profiles", "active_checks": "configured", "persist": false}
	origProfiles := map[string]any{"p": map[string]any{"rules": []any{}}}
	if _, err := s.store.Save(func(st *storage.State) {
		st.Data["reachability"] = origRC
		st.Data["routing_profiles"] = origProfiles
		st.Data["routing_active"] = "p"
		st.Data["xray_stream_fallback"] = true
	}); err != nil {
		t.Fatal(err)
	}
	// До patch: settings.get отдаёт производный automation без записи.
	out, e := s.dispatch("settings.get", map[string]any{})
	if e != nil {
		t.Fatal(e)
	}
	settings, _ := out["settings"].(map[string]any)
	derived, ok := settings["automation"].(map[string]any)
	if !ok || derived["preset"] != "profile" {
		t.Fatalf("производный automation: %v", settings)
	}
	st, _ := s.store.Load()
	if _, ok := st.Data["automation"]; ok {
		t.Fatal("settings.get записал automation на диск")
	}
	top, _ := out["automation"].(map[string]any)
	compat, _ := top["compatibility"].(map[string]any)
	if compat["migrated"] != false || compat["legacy_preset"] != "profile" {
		t.Errorf("compatibility до миграции: %v", compat)
	}

	if _, e := patchSettings(t, s, "op-auto-mig1", 1, map[string]any{"mode": "all"}); e != nil {
		t.Fatal(e)
	}
	st, _ = s.store.Load()
	if st.Revision != 2 {
		t.Fatalf("ревизия = %d, хотим 2", st.Revision)
	}
	migrated := automationOf(t, st.Data["automation"])
	if migrated.Preset != automation.PresetProfile {
		t.Errorf("мигрированный preset = %s, хотим profile", migrated.Preset)
	}
	backup, ok := st.Data["automation_backup"].(map[string]any)
	if !ok {
		t.Fatalf("нет automation_backup: %T", st.Data["automation_backup"])
	}
	if !reflect.DeepEqual(backup["reachability"], origRC) || !reflect.DeepEqual(backup["routing_profiles"], origProfiles) {
		t.Errorf("резервная копия: %v", backup)
	}
	if !reflect.DeepEqual(st.Data["reachability"], origRC) || !reflect.DeepEqual(st.Data["routing_profiles"], origProfiles) {
		t.Error("старые ключи изменены миграцией")
	}
	// settings.get после миграции: derived = сохранённый, migrated=true.
	out, _ = s.dispatch("settings.get", map[string]any{})
	top, _ = out["automation"].(map[string]any)
	compat, _ = top["compatibility"].(map[string]any)
	if compat["migrated"] != true {
		t.Errorf("compatibility.migrated после миграции: %v", compat)
	}
	savedAuto := st.Data["automation"]
	savedBackup := st.Data["automation_backup"]
	// Повторный patch не мигрирует заново.
	if _, e := patchSettings(t, s, "op-auto-mig2", 2, map[string]any{"mode": "blocked"}); e != nil {
		t.Fatal(e)
	}
	st, _ = s.store.Load()
	if st.Revision != 3 {
		t.Errorf("ревизия = %d, хотим 3", st.Revision)
	}
	if !reflect.DeepEqual(st.Data["automation"], savedAuto) {
		t.Error("повторный patch перезаписал automation")
	}
	if !reflect.DeepEqual(st.Data["automation_backup"], savedBackup) {
		t.Error("повторный patch перезаписал automation_backup")
	}
}

// TestAutomationPatchKeepsRoutingSettingsKey — смена automation не меняет
// отпечаток настроек маршрутизации (и, значит, не вызывает reconfigure).
func TestAutomationPatchKeepsRoutingSettingsKey(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.store.Save(func(st *storage.State) {
		st.Data["reachability"] = map[string]any{"mode": "profiles", "active_checks": "configured", "persist": false}
		st.Data["routing_profiles"] = map[string]any{"p": map[string]any{"rules": []any{map[string]any{"path": "auto", "game_port": 10830}}}}
		st.Data["routing_active"] = "p"
	}); err != nil {
		t.Fatal(err)
	}
	st, _ := s.store.Load()
	before := s.routingSettingsKey(st)
	steps := []map[string]any{
		{"automation": map[string]any{"budget": "extended", "pool": map[string]any{"allow": []any{"node-1"}, "max_ready": 3}}},
		{"automation": map[string]any{"overrides": map[string]any{"ask_before_switch": false}}},
		{"automation": map[string]any{"reset_overrides": true}},
	}
	for i, patch := range steps {
		if _, e := patchSettings(t, s, fmt.Sprintf("op-auto-key-%d", i), 1+i, patch); e != nil {
			t.Fatalf("шаг %d: %v", i, e)
		}
		st, _ = s.store.Load()
		if got := s.routingSettingsKey(st); got != before {
			t.Fatalf("шаг %d: routingSettingsKey изменился: %s != %s", i, got, before)
		}
	}
}

// TestAutomationStatusAndExplain — reachability.status и routing.state несут
// automation и budget_bytes; reachability.explain — automation_preset.
func TestAutomationStatusAndExplain(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, e := patchSettings(t, s, "op-auto-status", 0, map[string]any{
		"automation": map[string]any{"preset": "automatic", "budget": "economy", "reset_overrides": true},
	}); e != nil {
		t.Fatal(e)
	}
	out, e := s.dispatch("reachability.status", map[string]any{})
	if e != nil {
		t.Fatal(e)
	}
	auto, ok := out["automation"].(map[string]any)
	if !ok || auto["preset"] != "automatic" || auto["custom"] != false {
		t.Fatalf("reachability.status.automation = %v", out["automation"])
	}
	eff, _ := auto["effective"].(map[string]any)
	if eff["active_checks"] != automation.ActiveChecksConfigured || eff["unknown_destinations"] != automation.UnknownAuto {
		t.Errorf("effective = %v", eff)
	}
	if out["budget_bytes"] != int64(automation.BudgetBytes(automation.BudgetEconomy)) {
		t.Errorf("budget_bytes = %v (%T)", out["budget_bytes"], out["budget_bytes"])
	}
	rs, e := s.dispatch("routing.state", map[string]any{})
	if e != nil {
		t.Fatal(e)
	}
	rauto, ok := rs["automation"].(map[string]any)
	if !ok || rauto["preset"] != "automatic" || rauto["custom"] != false {
		t.Fatalf("routing.state.automation = %v", rs["automation"])
	}
	if rauto["state"] != "idle" {
		t.Errorf("устаревшее поле state потеряно: %v", rauto)
	}
	reff, _ := rauto["effective"].(map[string]any)
	if reff["active_checks"] != automation.ActiveChecksConfigured {
		t.Errorf("routing.state effective = %v", reff)
	}
	ex, e := s.dispatch("reachability.explain", map[string]any{
		"host": "game.example", "port": json.Number("10830"), "transport": "tcp",
	})
	if e != nil {
		t.Fatal(e)
	}
	if ex["automation_preset"] != "automatic" {
		t.Errorf("reachability.explain.automation_preset = %v", ex["automation_preset"])
	}
}

func adaptiveServer(t *testing.T, autoMap map[string]any, reachability map[string]any, rules []any) (*Server, *AdaptiveSession) {
	t.Helper()
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	st, err := s.store.Save(func(st *storage.State) {
		if autoMap != nil {
			st.Data["automation"] = autoMap
		}
		st.Data["reachability"] = reachability
		if rules != nil {
			st.Data["routing_profiles"] = map[string]any{"p": map[string]any{"rules": rules}}
			st.Data["routing_active"] = "p"
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	in, err := s.buildRoutingInput(st, initialRouting(st))
	if err != nil {
		t.Fatal(err)
	}
	a := s.newAdaptive(st, "A", in)
	if a == nil {
		t.Fatal("сессия не создана")
	}
	a.Ready()
	t.Cleanup(a.Retire)
	return s, a
}

// TestAdaptiveGateActiveChecksOff — effective active_checks=off: планировщик
// проб не создаётся и пробы не ставятся в очередь, даже если legacy
// reachability.active_checks=configured.
func TestAdaptiveGateActiveChecksOff(t *testing.T) {
	base := automation.Defaults()
	auto, err := base.ApplyPatch(map[string]any{"overrides": map[string]any{"active_checks": "off"}})
	if err != nil {
		t.Fatal(err)
	}
	rules := []any{map[string]any{"path": "auto", "game_port": 10830}}
	_, a := adaptiveServer(t, auto.ToMap(), map[string]any{
		"mode": "all_captured", "active_checks": "configured", "persist": false,
		"probe_workers": 1, "probes_per_minute": 1,
	}, rules)
	if a.effective[automation.SwitchActiveChecks].Effective != automation.ActiveChecksOff {
		t.Fatalf("effective active_checks = %v", a.effective[automation.SwitchActiveChecks])
	}
	if a.sched != nil {
		t.Fatal("планировщик проб создан при active_checks=off")
	}
	if _, err := a.Route("cdn.example:443", false); err != nil {
		t.Fatal(err)
	}
	if a.probes.Load() != 0 || a.dropped.Load() != 0 {
		t.Errorf("пробы запущены: probes=%d dropped=%d", a.probes.Load(), a.dropped.Load())
	}
}

// TestAdaptiveGatePassiveOff — effective passive=false: пассивные наблюдения
// не меняют маршрут; Route выбирает forced-правило или default_path.
func TestAdaptiveGatePassiveOff(t *testing.T) {
	base := automation.Defaults()
	base.DefaultPath = automation.PathDirect
	auto, err := base.ApplyPatch(map[string]any{"overrides": map[string]any{"passive": false}})
	if err != nil {
		t.Fatal(err)
	}
	rules := []any{
		map[string]any{"path": "auto", "game_port": 10830},
		map[string]any{"path": "vpn", "domains": []any{"forced.example"}},
	}
	s, a := adaptiveServer(t, auto.ToMap(), map[string]any{
		"mode": "all_captured", "active_checks": "off", "persist": false,
	}, rules)
	if a.effective[automation.SwitchPassive].Effective != false {
		t.Fatalf("effective passive = %v", a.effective[automation.SwitchPassive])
	}
	got, err := a.Route("forced.example:443", false)
	if err != nil || got != "proxy" {
		t.Fatalf("forced: got %q err=%v, хотим proxy", got, err)
	}
	got, err = a.Route("other.example:443", false)
	if err != nil || got != "direct" {
		t.Fatalf("default_path: got %q err=%v, хотим direct", got, err)
	}
	// Пассивные наблюдения игнорируются: состояние координатора пусто.
	for i := 0; i < 2; i++ {
		a.ObserveAt(a.Epoch(), "other.example:443", "direct", false, false)
		a.ObserveAt(a.Epoch(), "other.example:443", "proxy", false, true)
	}
	if size := s.reachCoord.Status("", 0, 0, 0).CacheSize; size != 0 {
		t.Errorf("пассивные наблюдения записаны при passive=false: cache_size=%d", size)
	}
	got, err = a.Route("other.example:443", false)
	if err != nil || got != "direct" {
		t.Fatalf("после наблюдений: got %q err=%v, хотим direct", got, err)
	}
}

// TestAdaptiveGateUnknownDestinations — match=="" при default_path отдаёт
// default_path из automation, при auto — adaptive-решение (как раньше).
func TestAdaptiveGateUnknownDestinations(t *testing.T) {
	rules := []any{map[string]any{"path": "auto", "game_port": 10830}}
	reach := map[string]any{"mode": "profiles", "active_checks": "off", "persist": false}

	manual := automation.Defaults()
	manual.Preset = automation.PresetManual
	manual.DefaultPath = automation.PathProxy
	if err := manual.Validate(); err != nil {
		t.Fatal(err)
	}
	_, a := adaptiveServer(t, manual.ToMap(), reach, rules)
	if a.effective[automation.SwitchUnknownDestinations].Effective != automation.UnknownDefaultPath {
		t.Fatalf("manual unknown_destinations = %v", a.effective[automation.SwitchUnknownDestinations])
	}
	got, err := a.Route("unknown.example:443", false)
	if err != nil || got != "proxy" {
		t.Fatalf("default_path proxy: got %q err=%v", got, err)
	}

	auto := automation.Defaults()
	auto.DefaultPath = automation.PathProxy
	if err := auto.Validate(); err != nil {
		t.Fatal(err)
	}
	_, b := adaptiveServer(t, auto.ToMap(), reach, rules)
	if b.effective[automation.SwitchUnknownDestinations].Effective != automation.UnknownAuto {
		t.Fatalf("automatic unknown_destinations = %v", b.effective[automation.SwitchUnknownDestinations])
	}
	// auto идёт в adaptive-решение: без доказательств Decide выбирает direct,
	// а не default_path proxy.
	got, err = b.Route("unknown.example:443", false)
	if err != nil || got != "direct" {
		t.Fatalf("auto: got %q err=%v, хотим direct", got, err)
	}
}
