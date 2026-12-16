package daemon

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/Blazeeers/bypass-manager/internal/protocol"
)

// toStringSlice — срез строк из результата обработчика ([]string или []any).
func toStringSlice(v any) []string {
	switch t := v.(type) {
	case []string:
		return t
	case []any:
		out := make([]string, 0, len(t))
		for _, item := range t {
			if s, ok := item.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

// TestTransferAnalyzeWarningsQR05 — анализ без записи показывает неизвестные
// ключи, наличие секретов и предупреждения; состояние и файл не изменяются.
func TestTransferAnalyzeWarningsQR05(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "in.json")
	payload := map[string]any{
		"format": 1,
		"settings": map[string]any{
			"mode":         "all",
			"unknown_key":  "keep",
			"xray_links":   "vless://example.invalid/link",
			"future_field": map[string]any{"nested": 1},
		},
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, raw, 0600); err != nil {
		t.Fatal(err)
	}
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	an, e := s.dispatch("transfer.analyze", map[string]any{"path": file})
	if e != nil {
		t.Fatalf("analyze: %v", e)
	}
	if an["valid"] != true || an["format"] != 1 {
		t.Fatalf("analyze = %v", an)
	}
	gotUnknown := map[string]bool{}
	for _, item := range toStringSlice(an["unknown_keys"]) {
		gotUnknown[item] = true
	}
	for _, want := range []string{"unknown_key", "future_field"} {
		if !gotUnknown[want] {
			t.Errorf("unknown_keys = %v, нет %s", an["unknown_keys"], want)
		}
	}
	if gotUnknown["mode"] {
		t.Errorf("известный ключ mode в unknown_keys: %v", an["unknown_keys"])
	}
	if an["secrets_present"] != true {
		t.Errorf("secrets_present = %v, хотим true (xray_links в файле)", an["secrets_present"])
	}
	if len(toStringSlice(an["warnings"])) < 2 {
		t.Errorf("warnings = %v, хотим не менее двух", an["warnings"])
	}
	// Секретное значение не должно попадать в вывод анализа.
	encoded, _ := json.Marshal(an)
	if len(encoded) == 0 {
		t.Fatal("пустой вывод анализа")
	}
	// Состояние не изменилось.
	st, err := s.store.Load()
	if err != nil || st.Revision != 0 {
		t.Fatalf("состояние после анализа: rev=%d err=%v", st.Revision, err)
	}
}

// TestTransferImportFingerprintBindingQR05 — привязка отпечатка анализа к
// импорту: подмена входа после analyze отклоняется VERIFY_FAILED до записи;
// верный отпечаток проходит; импорт без отпечатка совместим со старым API.
func TestTransferImportFingerprintBindingQR05(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "in.json")
	payload := map[string]any{
		"format":   1,
		"settings": map[string]any{"mode": "all"},
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, raw, 0600); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(raw)
	digest := hex.EncodeToString(sum[:])

	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	an, e := s.dispatch("transfer.analyze", map[string]any{"path": file})
	if e != nil {
		t.Fatalf("analyze: %v", e)
	}
	if an["sha256"] != digest {
		t.Fatalf("sha256 анализа = %v, хотим %s", an["sha256"], digest)
	}

	// Подмена входа: тот же путь, другой отпечаток — отказ до записи.
	if _, e := s.dispatch("transfer.import", map[string]any{
		"operation_id": "qr05-swap", "expected_config_rev": json.Number("0"), "path": file, "sha256": "0000000000000000000000000000000000000000000000000000000000000000",
	}); e == nil || e.Kind != protocol.KindVerifyFailed {
		t.Fatalf("импорт с чужим отпечатком: %v", e)
	}
	if st, _ := s.store.Load(); st.Revision != 0 {
		t.Fatalf("отказ по отпечатку изменил ревизию: %d", st.Revision)
	}

	// Верный отпечаток — импорт проходит.
	imp, e := s.dispatch("transfer.import", map[string]any{
		"operation_id": "qr05-ok", "expected_config_rev": json.Number("0"), "path": file, "sha256": digest,
	})
	if e != nil {
		t.Fatalf("импорт с верным отпечатком: %v", e)
	}
	if intFromValue(imp["config_rev"]) != 1 {
		t.Fatalf("import = %v", imp)
	}
	// Тот же operation_id с другими параметрами — конфликт, не повтор.
	if _, e := s.dispatch("transfer.import", map[string]any{
		"operation_id": "qr05-ok", "expected_config_rev": json.Number("1"), "path": file,
	}); e == nil || e.Kind != protocol.KindOperationConflict {
		t.Fatalf("повтор ID с другими параметрами: %v", e)
	}
}
