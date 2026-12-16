package daemon

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/Blazeeers/bypass-manager/internal/protocol"
)

func issuesOf(e *protocol.Error) []string {
	if e == nil || e.Data == nil {
		return nil
	}
	obj, _ := e.Data.(map[string]any)
	switch v := obj["issues"].(type) {
	case []string:
		return v
	case []any:
		out := make([]string, 0, len(v))
		for _, item := range v {
			if s, ok := item.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

func profileState(t *testing.T, s *Server) (active, pending string, rev int) {
	t.Helper()
	st, err := s.store.Load()
	if err != nil {
		t.Fatal(err)
	}
	active, _ = st.Data["active_profile"].(string)
	pending, _ = st.Data["pending_profile"].(string)
	return active, pending, st.Revision
}

// TestProfilesApplyValidationRefusesInvalidCandidate — DS2-02: выбор не
// сохраняется при недопустимом mode, отсутствующем каталоге или исчезнувшем
// active_node; ревизия и active_profile не меняются; ошибка содержит issues.
func TestProfilesApplyValidationRefusesInvalidCandidate(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	// Валидный профиль main применяется (сеанс остановлен).
	if out, e := s.dispatch("settings.patch", map[string]any{
		"operation_id": "pc-seed",
		"patch": map[string]any{
			"mode":     "all",
			"profiles": []any{map[string]any{"id": "main", "name": "Main"}, map[string]any{"id": "alt", "name": "Alt"}},
			"catalog":  map[string]any{"rev": json.Number("1"), "nodes": []any{map[string]any{"id": "node-a", "name": "Node A"}}},
		},
		"expected_config_rev": json.Number("0"),
	}); e != nil {
		t.Fatalf("seed: %v", e)
	} else if revOf(t, out) != 1 {
		t.Fatalf("seed rev = %v", out["config_rev"])
	}
	if _, e := s.dispatch("profiles.apply", map[string]any{
		"operation_id": "pc-main", "profile_id": "main", "expected_config_rev": json.Number("1"),
	}); e != nil {
		t.Fatalf("apply main: %v", e)
	}
	// Выбираем узел, чтобы active_node участвовал в проверке.
	if _, e := s.dispatch("connection.select", map[string]any{
		"operation_id": "pc-node", "node_id": "node-a", "expected_config_rev": json.Number("2"), "catalog_rev": json.Number("1"),
	}); e != nil {
		t.Fatalf("select node: %v", e)
	}
	// 1. Недопустимый mode.
	if _, e := s.dispatch("settings.patch", map[string]any{
		"operation_id": "pc-mode", "patch": map[string]any{"mode": "turbo"}, "expected_config_rev": json.Number("3"),
	}); e != nil {
		t.Fatalf("patch mode: %v", e)
	}
	_, e := s.dispatch("profiles.apply", map[string]any{
		"operation_id": "pc-apply-bad-mode", "profile_id": "alt", "expected_config_rev": json.Number("4"),
	})
	if e == nil || e.Kind != protocol.KindInvalidParams || !containsItem(issuesOf(e), "mode") {
		t.Fatalf("недопустимый mode: %v issues=%v", e, issuesOf(e))
	}
	if active, _, rev := profileState(t, s); active != "main" || rev != 4 {
		t.Fatalf("отказ изменил состояние: active=%q rev=%d", active, rev)
	}
	// 2. Исчезновение выбранного узла из каталога (catalog rev 2 без node-a).
	if _, e := s.dispatch("settings.patch", map[string]any{
		"operation_id": "pc-mode-ok", "patch": map[string]any{"mode": "blocked"}, "expected_config_rev": json.Number("4"),
	}); e != nil {
		t.Fatalf("patch mode ok: %v", e)
	}
	if _, e := s.dispatch("settings.patch", map[string]any{
		"operation_id":        "pc-catalog2",
		"patch":               map[string]any{"catalog": map[string]any{"rev": json.Number("2"), "nodes": []any{map[string]any{"id": "node-b", "name": "Node B"}}}},
		"expected_config_rev": json.Number("5"),
	}); e != nil {
		t.Fatalf("patch catalog: %v", e)
	}
	_, e = s.dispatch("profiles.apply", map[string]any{
		"operation_id": "pc-apply-gone-node", "profile_id": "alt", "expected_config_rev": json.Number("6"),
	})
	if e == nil || e.Kind != protocol.KindInvalidParams || !containsItem(issuesOf(e), "active_node") {
		t.Fatalf("исчезнувший узел: %v issues=%v", e, issuesOf(e))
	}
	if active, _, rev := profileState(t, s); active != "main" || rev != 6 {
		t.Fatalf("отказ из-за узла изменил состояние: active=%q rev=%d", active, rev)
	}
	// 3. Конфликт ревизии — STALE_REVISION до проверки кандидата.
	if _, e := s.dispatch("profiles.apply", map[string]any{
		"operation_id": "pc-apply-stale", "profile_id": "alt", "expected_config_rev": json.Number("1"),
	}); e == nil || e.Kind != protocol.KindStaleRevision {
		t.Fatalf("ожидался STALE_REVISION: %v", e)
	}
	// 4. После восстановления валидного каталога выбор сохраняется.
	if _, e := s.dispatch("settings.patch", map[string]any{
		"operation_id":        "pc-catalog3",
		"patch":               map[string]any{"catalog": map[string]any{"rev": json.Number("3"), "nodes": []any{map[string]any{"id": "node-a", "name": "Node A"}, map[string]any{"id": "node-b", "name": "Node B"}}}},
		"expected_config_rev": json.Number("6"),
	}); e != nil {
		t.Fatalf("patch catalog3: %v", e)
	}
	out, e := s.dispatch("profiles.apply", map[string]any{
		"operation_id": "pc-apply-ok", "profile_id": "alt", "expected_config_rev": json.Number("7"),
	})
	if e != nil {
		t.Fatalf("apply alt: %v", e)
	}
	if out["deferred"] != false || out["applied_profile"] != "alt" || out["previous_profile"] != "main" {
		t.Fatalf("результат apply: %v", out)
	}
	if active, pending, rev := profileState(t, s); active != "alt" || pending != "" || rev != 8 {
		t.Fatalf("после apply: active=%q pending=%q rev=%d", active, pending, rev)
	}
	// Возврат к предыдущему профилю сохраняет его работоспособность.
	if out, e := s.dispatch("profiles.apply", map[string]any{
		"operation_id": "pc-apply-back", "profile_id": "main", "expected_config_rev": json.Number("8"),
	}); e != nil {
		t.Fatalf("возврат к main: %v", e)
	} else if out["applied_profile"] != "main" {
		t.Fatalf("возврат: %v", out)
	}
	if active, _, _ := profileState(t, s); active != "main" {
		t.Fatalf("active после возврата = %q", active)
	}
}

// TestProfilesApplyMissingCatalog — DS2-02: без каталога кандидат невалиден.
func TestProfilesApplyMissingCatalog(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, e := s.dispatch("settings.patch", map[string]any{
		"operation_id":        "pcm-seed",
		"patch":               map[string]any{"mode": "all", "profiles": []any{map[string]any{"id": "main", "name": "Main"}}},
		"expected_config_rev": json.Number("0"),
	}); e != nil {
		t.Fatal(e)
	}
	_, e := s.dispatch("profiles.apply", map[string]any{
		"operation_id": "pcm-apply", "profile_id": "main", "expected_config_rev": json.Number("1"),
	})
	if e == nil || e.Kind != protocol.KindInvalidParams || !containsItem(issuesOf(e), "catalog") {
		t.Fatalf("ожидался отказ по catalog: %v issues=%v", e, issuesOf(e))
	}
	if active, _, rev := profileState(t, s); active != "" || rev != 1 {
		t.Fatalf("отказ изменил состояние: active=%q rev=%d", active, rev)
	}
}

// TestProfilesApplyDeferredWhileRunning — DS2-02: при активном сеансе выбор
// откладывается и явно виден клиенту (deferred=true, pending_profile в
// ответе и state.get); active_profile не меняется до старта нового
// поколения; запуск/перезапуск применяет отложенный профиль.
func TestProfilesApplyDeferredWhileRunning(t *testing.T) {
	s, _ := startDaemonWithFakeWorker(t)
	seedRev := seedValidProfile(t, s)
	// Добавляем второй профиль.
	out, e := s.dispatch("settings.patch", map[string]any{
		"operation_id":        "pd-profiles",
		"patch":               map[string]any{"profiles": []any{map[string]any{"id": "default", "name": "Default"}, map[string]any{"id": "alt", "name": "Alt"}}},
		"expected_config_rev": json.Number(fmtRev(seedRev)),
	})
	if e != nil {
		t.Fatalf("profiles patch: %v", e)
	}
	rev := revOf(t, out)
	startOut, e := s.dispatch("connection.start", map[string]any{
		"operation_id": "pd-start", "expected_config_rev": json.Number(fmtRev(rev)),
	})
	if e != nil {
		t.Fatalf("start: %v", e)
	}
	rev = revOf(t, startOut)
	// Выбор во время активного сеанса: откладывается.
	applyOut, e := s.dispatch("profiles.apply", map[string]any{
		"operation_id": "pd-apply", "profile_id": "alt", "expected_config_rev": json.Number(fmtRev(rev)),
	})
	if e != nil {
		t.Fatalf("deferred apply: %v", e)
	}
	if applyOut["deferred"] != true || applyOut["applied_profile"] != "default" || applyOut["pending_profile"] != "alt" || applyOut["previous_profile"] != "default" {
		t.Fatalf("deferred результат = %v", applyOut)
	}
	active, pending, rev := profileState(t, s)
	if active != "default" || pending != "alt" {
		t.Fatalf("после deferred apply: active=%q pending=%q", active, pending)
	}
	// Клиент видит отложенное состояние через state.get.
	snap, e := s.dispatch("state.get", nil)
	if e != nil {
		t.Fatal(e)
	}
	data, _ := snap["data"].(map[string]any)
	if data["active_profile"] != "default" || data["pending_profile"] != "alt" || data["effective_profile"] != "default" {
		t.Errorf("state.get до перезапуска: active=%v pending=%v effective=%v", data["active_profile"], data["pending_profile"], data["effective_profile"])
	}
	// Перезапуск применяет отложенный профиль (новое поколение).
	restartOut, e := s.dispatch("connection.restart", map[string]any{
		"operation_id": "pd-restart", "expected_config_rev": json.Number(fmtRev(rev)),
	})
	if e != nil {
		t.Fatalf("restart: %v", e)
	}
	if restartOut["status"] != "running" {
		t.Fatalf("restart = %v", restartOut)
	}
	snap, e = s.dispatch("state.get", nil)
	if e != nil {
		t.Fatal(e)
	}
	data, _ = snap["data"].(map[string]any)
	if data["active_profile"] != "alt" || data["pending_profile"] != nil {
		t.Errorf("state.get после restart: active=%v pending=%v", data["active_profile"], data["pending_profile"])
	}
	if !strings.Contains(mustJSON(t, data), `"active_profile":"alt"`) {
		t.Errorf("active_profile не применён: %s", mustJSON(t, data))
	}
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
