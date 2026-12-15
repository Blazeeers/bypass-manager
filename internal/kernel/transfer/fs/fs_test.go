package fs

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"testing"

	"github.com/Blazeeers/bypass-manager/internal/kernel/transfer"
	"github.com/Blazeeers/bypass-manager/internal/storage"
)

var known = []string{"routing_mode", "youtube_via_vpn", "xray_links"}

func writeState(t *testing.T, dir string, revision int, data map[string]any) {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"revision": revision, "data": data})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "state.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

func readState(t *testing.T, dir string) (int, map[string]any) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	var st struct {
		Revision int            `json:"revision"`
		Data     map[string]any `json:"data"`
	}
	if err := json.Unmarshal(raw, &st); err != nil {
		t.Fatal(err)
	}
	return st.Revision, st.Data
}

// Экспорт: файл валиден, оригинал не тронут, повторные экспорты
// детерминированы (F2-05, шаг export).
func TestExportAtomicAndDeterministic(t *testing.T) {
	profile := t.TempDir()
	writeState(t, profile, 3, map[string]any{
		"routing_mode":    "all",
		"youtube_via_vpn": true,
		"xray_links":      "vless://11111111-2222-3333-4444-555555555555@example.invalid:443?security=none#a",
		"unknown_setting": "x",
	})
	store := storage.NewStore(profile)
	path := filepath.Join(t.TempDir(), "export.json")
	if err := Export(store, path, known, false); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var payload map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatal(err)
	}
	if payload["format"] == nil {
		t.Error("нет поля format")
	}
	settings, _ := payload["settings"].(map[string]any)
	if _, ok := settings["xray_links"]; ok {
		t.Error("секрет покинул safe-экспорт")
	}
	if settings["routing_mode"] != "all" {
		t.Errorf("routing_mode = %v", settings["routing_mode"])
	}
	if _, ok := settings["unknown_setting"]; ok {
		t.Error("неизвестный ключ попал в экспорт")
	}
	// Повторный экспорт детерминирован.
	again := filepath.Join(t.TempDir(), "export2.json")
	if err := Export(store, again, known, false); err != nil {
		t.Fatal(err)
	}
	raw2, _ := os.ReadFile(again)
	var p2 map[string]any
	json.Unmarshal(raw2, &p2)
	delete(payload, "format")
	delete(p2, "format")
	b1, _ := json.Marshal(payload)
	b2, _ := json.Marshal(p2)
	if string(b1) != string(b2) {
		t.Errorf("повторный экспорт расходится:\n%s\n%s", b1, b2)
	}
	// Оригинал не изменён.
	if rev, _ := readState(t, profile); rev != 3 {
		t.Errorf("ревизия оригинала изменилась: %d", rev)
	}
}

// Импорт: резерв и манифест до первой замены; активация атомарна;
// применённые ключи записаны (F2-03).
func TestImportBackupManifestActivation(t *testing.T) {
	profile := t.TempDir()
	writeState(t, profile, 1, map[string]any{"routing_mode": "blocked"})
	store := storage.NewStore(profile)
	transferDir := filepath.Join(profile, "transfer")
	// Файл переноса.
	file := filepath.Join(t.TempDir(), "import.json")
	payload := map[string]any{
		"format":   transfer.FormatVersion,
		"settings": map[string]any{"routing_mode": "all", "youtube_via_vpn": true, "xray_links": "vless://secret", "unknown": "x"},
	}
	raw, _ := json.Marshal(payload)
	if err := os.WriteFile(file, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	report, err := Import(store, transferDir, file, 1, known)
	if err != nil {
		t.Fatal(err)
	}
	if report.Already {
		t.Error("первый импорт помечен как повторный")
	}
	if len(report.Applied) != 2 {
		t.Errorf("applied = %v, хотим 2 (routing_mode, youtube_via_vpn)", report.Applied)
	}
	// Секрет и неизвестный ключ пропущены с заметкой.
	if len(report.Skipped) != 2 {
		t.Errorf("skipped = %v, хотим 2 (xray_links, unknown)", report.Skipped)
	}
	// Резерв и манифест существуют.
	if _, err := os.Stat(BackupPath(transferDir)); err != nil {
		t.Errorf("резерв не создан: %v", err)
	}
	if _, err := os.Stat(filepath.Join(transferDir, ManifestName)); err != nil {
		t.Errorf("манифест не создан: %v", err)
	}
	// Состояние обновлено, ревизия +1.
	rev, data := readState(t, profile)
	if rev != 2 {
		t.Errorf("ревизия = %d, хотим 2", rev)
	}
	if data["routing_mode"] != "all" || data["youtube_via_vpn"] != true {
		t.Errorf("настройки не применены: %v", data)
	}
	if _, ok := data["xray_links"]; ok {
		t.Error("секрет записан в состояние")
	}
}

// Повтор импорта того же файла — без дублей (F2-03).
func TestImportIdempotent(t *testing.T) {
	profile := t.TempDir()
	writeState(t, profile, 0, map[string]any{})
	store := storage.NewStore(profile)
	transferDir := filepath.Join(profile, "transfer")
	file := filepath.Join(t.TempDir(), "import.json")
	raw, _ := json.Marshal(map[string]any{
		"format":   transfer.FormatVersion,
		"settings": map[string]any{"routing_mode": "all"},
	})
	if err := os.WriteFile(file, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	first, err := Import(store, transferDir, file, 0, known)
	if err != nil {
		t.Fatal(err)
	}
	if first.Revision != 1 {
		t.Fatalf("ревизия = %d", first.Revision)
	}
	second, err := Import(store, transferDir, file, 1, known)
	if err != nil {
		t.Fatal(err)
	}
	if !second.Already {
		t.Error("повтор не распознан как already")
	}
	rev, _ := readState(t, profile)
	if rev != 1 {
		t.Errorf("ревизия после повтора = %d, хотим 1 (без дублей)", rev)
	}
}

// Устаревший план отклоняется до первой записи: ни резерва, ни манифеста,
// состояние не тронуто (F2-02).
func TestImportStalePlanRejected(t *testing.T) {
	profile := t.TempDir()
	writeState(t, profile, 5, map[string]any{"routing_mode": "all"})
	store := storage.NewStore(profile)
	transferDir := filepath.Join(profile, "transfer")
	file := filepath.Join(t.TempDir(), "import.json")
	raw, _ := json.Marshal(map[string]any{
		"format":   transfer.FormatVersion,
		"settings": map[string]any{"routing_mode": "blocked"},
	})
	if err := os.WriteFile(file, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Import(store, transferDir, file, 4, known); err == nil {
		t.Fatal("устаревший план принят")
	}
	if _, err := os.Stat(transferDir); err == nil {
		t.Error("каталог переноса создан при отказе по ревизии")
	}
	rev, data := readState(t, profile)
	if rev != 5 || data["routing_mode"] != "all" {
		t.Errorf("состояние изменено при отказе: %d %v", rev, data)
	}
}

// Повреждённый файл и чужой формат — явный отказ без записи (F2-01/F2-03).
func TestImportCorruptAndNewerFormat(t *testing.T) {
	profile := t.TempDir()
	writeState(t, profile, 0, map[string]any{})
	store := storage.NewStore(profile)
	transferDir := filepath.Join(profile, "transfer")
	// Битый JSON.
	bad := filepath.Join(t.TempDir(), "bad.json")
	if err := os.WriteFile(bad, []byte(`{"format":1,"settings":{`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Import(store, transferDir, bad, 0, known); err == nil {
		t.Error("битый файл принят")
	}
	// Формат старший — явный отказ (тихая подмена недопустима).
	newer := filepath.Join(t.TempDir(), "newer.json")
	raw, _ := json.Marshal(map[string]any{
		"format":   transfer.FormatVersion + 1,
		"settings": map[string]any{"routing_mode": "all"},
	})
	if err := os.WriteFile(newer, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Import(store, transferDir, newer, 0, known); err == nil {
		t.Error("формат старшего плана принят")
	}
	if _, err := os.Stat(transferDir); err == nil {
		t.Error("каталог переноса создан при отказе по формату")
	}
	rev, _ := readState(t, profile)
	if rev != 0 {
		t.Errorf("ревизия изменилась: %d", rev)
	}
}

// Отказ активации (исчерпаны ревизии): состояние не тронуто, резерв
// читаем совместимым читателем, Restore возвращает прежнюю версию (F2-04).
func TestImportActivationFailureRestore(t *testing.T) {
	profile := t.TempDir()
	writeState(t, profile, math.MaxInt, map[string]any{"routing_mode": "all"})
	store := storage.NewStore(profile)
	transferDir := filepath.Join(profile, "transfer")
	file := filepath.Join(t.TempDir(), "import.json")
	raw, _ := json.Marshal(map[string]any{
		"format":   transfer.FormatVersion,
		"settings": map[string]any{"routing_mode": "blocked"},
	})
	if err := os.WriteFile(file, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Import(store, transferDir, file, math.MaxInt, known); err == nil {
		t.Fatal("активация при исчерпанных ревизиях должна отказывать")
	}
	// Состояние не тронуто.
	rev, data := readState(t, profile)
	if rev != math.MaxInt || data["routing_mode"] != "all" {
		t.Errorf("состояние изменено при сбое активации: %d %v", rev, data)
	}
	// Резерв читаем совместимым читателем.
	backupRaw, err := os.ReadFile(BackupPath(transferDir))
	if err != nil {
		t.Fatal(err)
	}
	var backup struct {
		Revision int            `json:"revision"`
		Data     map[string]any `json:"data"`
	}
	if err := json.Unmarshal(backupRaw, &backup); err != nil {
		t.Fatalf("резерв не разбирается: %v", err)
	}
	if backup.Revision != math.MaxInt {
		t.Errorf("резерв: ревизия = %d", backup.Revision)
	}
	// Restore возвращает прежнюю версию.
	if err := Restore(store, transferDir); err != nil {
		t.Fatal(err)
	}
	rev2, data2 := readState(t, profile)
	if rev2 != math.MaxInt || data2["routing_mode"] != "all" {
		t.Errorf("после Restore: %d %v", rev2, data2)
	}
}

// Отказ резерва (каталог переноса — файл): состояние не тронуто (F2-04).
func TestImportBackupFailure(t *testing.T) {
	profile := t.TempDir()
	writeState(t, profile, 2, map[string]any{"routing_mode": "all"})
	store := storage.NewStore(profile)
	blocker := filepath.Join(profile, "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "import.json")
	raw, _ := json.Marshal(map[string]any{
		"format":   transfer.FormatVersion,
		"settings": map[string]any{"routing_mode": "blocked"},
	})
	if err := os.WriteFile(file, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Import(store, blocker, file, 2, known); err == nil {
		t.Fatal("импорт при недоступном каталоге резерва должен отказывать")
	}
	rev, data := readState(t, profile)
	if rev != 2 || data["routing_mode"] != "all" {
		t.Errorf("состояние изменено при сбое резерва: %d %v", rev, data)
	}
}

// Полный цикл F2-05: export → чистый профиль → import → применение →
// перезапуск (новое чтение того же состояния).
func TestTransferCycle(t *testing.T) {
	source := t.TempDir()
	writeState(t, source, 7, map[string]any{
		"routing_mode":    "all",
		"youtube_via_vpn": true,
		"xray_links":      "vless://11111111-2222-3333-4444-555555555555@example.invalid:443?security=none#a",
	})
	exportPath := filepath.Join(t.TempDir(), "cycle.json")
	if err := Export(storage.NewStore(source), exportPath, known, true); err != nil {
		t.Fatal(err)
	}
	// Чистый профиль.
	target := t.TempDir()
	targetStore := storage.NewStore(target)
	transferDir := filepath.Join(target, "transfer")
	report, err := Import(targetStore, transferDir, exportPath, 0, known)
	if err != nil {
		t.Fatal(err)
	}
	if report.Already || len(report.Applied) == 0 {
		t.Errorf("импорт в чистый профиль: %v", report)
	}
	// Применение: настройки видны в состоянии.
	rev, data := readState(t, target)
	if rev != 1 || data["routing_mode"] != "all" || data["youtube_via_vpn"] != true {
		t.Errorf("применение: %d %v", rev, data)
	}
	// Перезапуск: новое чтение того же состояния.
	restarted := storage.NewStore(target)
	st, err := restarted.Load()
	if err != nil {
		t.Fatal(err)
	}
	if st.Revision != 1 || st.Data["routing_mode"] != "all" {
		t.Errorf("после перезапуска: %d %v", st.Revision, st.Data)
	}
}
