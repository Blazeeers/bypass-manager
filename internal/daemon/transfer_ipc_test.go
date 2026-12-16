package daemon

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Blazeeers/bypass-manager/internal/protocol"
)

func TestTransferIPCRoundTrip(t *testing.T) {
	dir1 := t.TempDir()
	s1, err := NewServer(dir1)
	if err != nil {
		t.Fatal(err)
	}
	seed, e := s1.dispatch("settings.patch", map[string]any{
		"operation_id": "tx-seed",
		"patch": map[string]any{
			"mode":     "all",
			"api_key":  "TX-CANARY-SECRET",
			"profiles": []any{map[string]any{"id": "default", "name": "Default"}},
			"catalog":  map[string]any{"rev": json.Number("1"), "nodes": []any{map[string]any{"id": "node-a", "name": "Node A"}}},
		},
		"expected_config_rev": json.Number("0"),
	})
	if e != nil {
		t.Fatalf("seed: %v", e)
	}
	rev := revOf(t, seed)
	exportPath := filepath.Join(t.TempDir(), "profile-transfer.json")
	exp, e := s1.dispatch("transfer.export", map[string]any{
		"operation_id": "tx-exp", "expected_config_rev": json.Number(fmtRev(rev)), "path": exportPath,
	})
	if e != nil {
		t.Fatalf("transfer.export: %v", e)
	}
	if exp["path"] != exportPath || intFromValue(exp["config_rev"]) != rev || exp["format"] != 1 || exp["include_secrets"] != false {
		t.Fatalf("export result = %v", exp)
	}
	raw, err := os.ReadFile(exportPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "TX-CANARY-SECRET") || strings.Contains(string(raw), "api_key") {
		t.Fatalf("секрет попал в безопасный экспорт: %s", raw)
	}
	sum := sha256.Sum256(raw)
	an, e := s1.dispatch("transfer.analyze", map[string]any{"path": exportPath})
	if e != nil {
		t.Fatalf("transfer.analyze: %v", e)
	}
	if an["valid"] != true || an["sha256"] != hex.EncodeToString(sum[:]) || intFromValue(an["bytes"]) != len(raw) || an["routes"] != true {
		t.Fatalf("analyze = %v", an)
	}
	var keys []string
	switch v := an["settings_keys"].(type) {
	case []string:
		keys = v
	case []any:
		for _, k := range v {
			if s, ok := k.(string); ok {
				keys = append(keys, s)
			}
		}
	}
	gotKeys := map[string]bool{}
	for _, k := range keys {
		gotKeys[k] = true
	}
	for _, want := range []string{"mode", "profiles", "catalog"} {
		if !gotKeys[want] {
			t.Errorf("settings_keys = %v, нет %s", an["settings_keys"], want)
		}
	}
	if gotKeys["api_key"] {
		t.Errorf("api_key в анализе экспорта: %v", an["settings_keys"])
	}
	// Экспорт не изменил состояние и ревизию.
	st1, err := s1.store.Load()
	if err != nil || st1.Revision != rev {
		t.Fatalf("rev после экспорта = %d, хотим %d (%v)", st1.Revision, rev, err)
	}

	// Чистый профиль: импорт через IPC-обработчик в другом Store.
	dir2 := t.TempDir()
	s2, err := NewServer(dir2)
	if err != nil {
		t.Fatal(err)
	}
	imp, e := s2.dispatch("transfer.import", map[string]any{
		"operation_id": "tx-imp", "expected_config_rev": json.Number("0"), "path": exportPath,
	})
	if e != nil {
		t.Fatalf("transfer.import: %v", e)
	}
	if imp["already"] != false || intFromValue(imp["config_rev"]) != 1 {
		t.Fatalf("import = %v", imp)
	}
	var applied []string
	switch v := imp["applied"].(type) {
	case []string:
		applied = v
	case []any:
		for _, k := range v {
			if s, ok := k.(string); ok {
				applied = append(applied, s)
			}
		}
	}
	for _, want := range []string{"mode", "profiles", "catalog"} {
		if !containsItem(applied, want) {
			t.Errorf("applied = %v, нет %s", applied, want)
		}
	}
	for _, p := range []any{imp["backup"], imp["manifest"]} {
		if _, err := os.Stat(p.(string)); err != nil {
			t.Errorf("файл резерва/манифеста: %v", err)
		}
	}
	st2, err := s2.store.Load()
	if err != nil {
		t.Fatal(err)
	}
	if st2.Revision != 1 || st2.Data["mode"] != "all" || st2.Data["api_key"] != nil {
		t.Fatalf("состояние после импорта: rev=%d data=%v", st2.Revision, st2.Data)
	}
	// Повтор того же operation_id — исторический ответ без второго эффекта.
	rep, e := s2.dispatch("transfer.import", map[string]any{
		"operation_id": "tx-imp", "expected_config_rev": json.Number("0"), "path": exportPath,
	})
	if e != nil || intFromValue(rep["config_rev"]) != 1 || rep["already"] != false {
		t.Fatalf("повтор того же ID: %v %v", rep, e)
	}
	if st, _ := s2.store.Load(); st.Revision != 1 {
		t.Errorf("ревизия после повторного импорта = %d, хотим 1", st.Revision)
	}
	// Устаревший план — STALE_REVISION до записи.
	if _, e := s2.dispatch("transfer.import", map[string]any{
		"operation_id": "tx-imp-stale", "expected_config_rev": json.Number("0"), "path": exportPath,
	}); e == nil || e.Kind != protocol.KindStaleRevision {
		t.Fatalf("устаревший план импорта: %v", e)
	}
	// Битый файл — VERIFY_FAILED, состояние не меняется.
	badPath := filepath.Join(t.TempDir(), "bad.json")
	if err := os.WriteFile(badPath, []byte("{not json"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, e := s2.dispatch("transfer.analyze", map[string]any{"path": badPath}); e == nil || e.Kind != protocol.KindVerifyFailed {
		t.Fatalf("analyze битого файла: %v", e)
	}
	if _, e := s2.dispatch("transfer.import", map[string]any{
		"operation_id": "tx-bad", "expected_config_rev": json.Number("1"), "path": badPath,
	}); e == nil || e.Kind != protocol.KindVerifyFailed {
		t.Fatalf("import битого файла: %v", e)
	}
	if st, _ := s2.store.Load(); st.Revision != 1 || st.Data["mode"] != "all" {
		t.Fatalf("битый импорт изменил состояние: rev=%d data=%v", st.Revision, st.Data)
	}
	// Возврат к резерву импорта: новая ревизия, данные исходные.
	res, e := s2.dispatch("transfer.restore", map[string]any{
		"operation_id": "tx-rest", "expected_config_rev": json.Number("1"), "import_id": "tx-imp",
	})
	if e != nil {
		t.Fatalf("transfer.restore: %v", e)
	}
	if res["restored"] != true || intFromValue(res["config_rev"]) != 2 {
		t.Fatalf("restore = %v", res)
	}
	stAfter, err := s2.store.Load()
	if err != nil {
		t.Fatal(err)
	}
	if stAfter.Revision != 2 {
		t.Errorf("ревизия после возврата = %d, хотим 2 (новая ревизия, не откат номера)", stAfter.Revision)
	}
	if _, ok := stAfter.Data["mode"]; ok {
		t.Errorf("после возврата mode остался: %v", stAfter.Data)
	}
	if _, ok := stAfter.Data["profiles"]; ok {
		t.Errorf("после возврата profiles остались: %v", stAfter.Data)
	}
	// Повтор возврата тем же ID — исторический ответ; новым ID — без изменения ревизии.
	again, e := s2.dispatch("transfer.restore", map[string]any{
		"operation_id": "tx-rest", "expected_config_rev": json.Number("1"), "import_id": "tx-imp",
	})
	if e != nil || again["restored"] != true {
		t.Fatalf("повтор restore тем же ID: %v %v", again, e)
	}
	again2, e := s2.dispatch("transfer.restore", map[string]any{
		"operation_id": "tx-rest-2", "expected_config_rev": json.Number("2"), "import_id": "tx-imp",
	})
	if e != nil || again2["restored"] != true || intFromValue(again2["config_rev"]) != 2 {
		t.Fatalf("повтор restore новым ID: %v %v", again2, e)
	}
	if st, _ := s2.store.Load(); st.Revision != 2 {
		t.Errorf("ревизия после идемпотентного возврата = %d, хотим 2", st.Revision)
	}
}
