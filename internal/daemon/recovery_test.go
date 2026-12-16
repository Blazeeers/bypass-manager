package daemon

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/Blazeeers/bypass-manager/internal/kernel/operations"
	"github.com/Blazeeers/bypass-manager/internal/protocol"
	"github.com/Blazeeers/bypass-manager/internal/storage"
)

// F1-02: границы мутации — намерение (журнал), эффект (Store.Save), итог
// (журнал). Точки отказа имитируются записями журнала и состоянием каталога
// между экземплярами демона (перезапуск = новый Server в том же каталоге).

func patchParams(id string) map[string]any {
	return map[string]any{
		"operation_id":        id,
		"patch":               map[string]any{"mode": "all"},
		"expected_config_rev": json.Number("0"),
	}
}

func pendingEntry(id, method, digest string) map[string]any {
	return map[string]any{"operation_id": id, "method": method, "digest": digest, "status": "pending"}
}

// Авария между намерением и эффектом: повтор не выполняет действие вслепую,
// исход виден через operations.get.
func TestPatchRecoveryCrashBeforeEffect(t *testing.T) {
	dir := t.TempDir()
	params := patchParams("op-crash-1")
	s1, err := NewServer(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := s1.journal.Append(pendingEntry("op-crash-1", "settings.patch", operations.Fingerprint(params))); err != nil {
		t.Fatal(err)
	}
	// Перезапуск: новый экземпляр в том же каталоге.
	s2, err := NewServer(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, e := s2.dispatch("settings.patch", params); e == nil || e.Kind != protocol.KindOutcomeUnknown {
		t.Errorf("повтор после аварии = %v, хотим OUTCOME_UNKNOWN", e)
	}
	st, err := s2.store.Load()
	if err != nil {
		t.Fatal(err)
	}
	if st.Revision != 0 {
		t.Errorf("ревизия = %d, хотим 0 (эффект не выполнялся вслепую)", st.Revision)
	}
	out, e := s2.dispatch("operations.get", map[string]any{"operation_id": "op-crash-1"})
	if e != nil {
		t.Fatal(e)
	}
	if out["status"] != "pending" {
		t.Errorf("operations.get status = %v, хотим pending (исход явно виден)", out["status"])
	}
}

// Авария после эффекта, до итога: эффект виден в состоянии, повтор не
// применяет его дважды.
func TestPatchRecoveryCrashAfterEffect(t *testing.T) {
	dir := t.TempDir()
	params := patchParams("op-crash-2")
	s1, err := NewServer(dir)
	if err != nil {
		t.Fatal(err)
	}
	// Эффект уже применён (сбой между Store.Save и записью итога).
	if _, err := s1.store.Save(func(st *storage.State) { st.Data["mode"] = "all" }); err != nil {
		t.Fatal(err)
	}
	if err := s1.journal.Append(pendingEntry("op-crash-2", "settings.patch", operations.Fingerprint(params))); err != nil {
		t.Fatal(err)
	}
	s2, err := NewServer(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, e := s2.dispatch("settings.patch", params); e == nil || e.Kind != protocol.KindOutcomeUnknown {
		t.Errorf("повтор после аварии = %v, хотим OUTCOME_UNKNOWN", e)
	}
	st, err := s2.store.Load()
	if err != nil {
		t.Fatal(err)
	}
	if st.Revision != 1 {
		t.Errorf("ревизия = %d, хотим 1 (повтор без второго эффекта)", st.Revision)
	}
	if st.Data["mode"] != "all" {
		t.Errorf("эффект потеряен: mode = %v", st.Data["mode"])
	}
}

// Обрыв строки журнала: явный отказ, без тихого принятия мутации.
func TestPatchRecoveryTruncatedJournalLine(t *testing.T) {
	dir := t.TempDir()
	valid := `{"operation_id":"op-ok","method":"settings.patch","digest":"x","status":"completed","result":{}}` + "\n"
	truncated := `{"operation_id":"op-trunc","status":"pe`
	if err := os.WriteFile(filepath.Join(dir, "operations.jsonl"), []byte(valid+truncated), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := NewServer(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, e := s.dispatch("settings.patch", patchParams("op-trunc")); e == nil {
		t.Error("битый журнал: мутация принята тихонько, хотим явный отказ")
	}
	if _, e := s.dispatch("operations.get", map[string]any{"operation_id": "op-trunc"}); e == nil {
		t.Error("битый журнал: operations.get прошёл без ошибки")
	}
}

// Недоступная цель состояния: явный отказ до намерения; после исправления
// повтор выполняется чисто (намерение не зависло).
func TestPatchRecoveryStateTargetUnavailable(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "state.json"), 0o700); err != nil {
		t.Fatal(err)
	}
	s, err := NewServer(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, e := s.dispatch("settings.patch", patchParams("op-blocked")); e == nil {
		t.Error("недоступная цель: мутация принята, хотим явный отказ")
	}
	if rec, err := s.journal.FindOperation("op-blocked"); err != nil || rec != nil {
		t.Errorf("намерение зависло: %v, %v", rec, err)
	}
	// Исправление цели: повтор выполняется чисто.
	if err := os.Remove(filepath.Join(dir, "state.json")); err != nil {
		t.Fatal(err)
	}
	if _, e := s.dispatch("settings.patch", patchParams("op-blocked")); e != nil {
		t.Errorf("повтор после исправления: %v", e)
	}
}
