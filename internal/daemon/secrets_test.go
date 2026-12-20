package daemon

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/Blazeeers/bypass-manager/internal/storage"
)

// F02: миграция чувствительных ключей состояния в хранилище секретов,
// связывание обработчиков и отсутствие утечек маркера.

const secretMarker = "MARKER-F02-SECRET-VALUE-7391"

func startServerWithSecrets(t *testing.T, data map[string]any) (*Server, string) {
	t.Helper()
	dir := t.TempDir()
	s, err := NewServer(dir)
	if err != nil {
		t.Fatal(err)
	}
	s.SetWorkerSpawn(fakeSpawnForUpdate)
	if len(data) > 0 {
		if _, err := s.Store().Save(func(st *storage.State) {
			for k, v := range data {
				st.Data[k] = v
			}
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Stop)
	return s, dir
}

func assertNoMarkerInFile(t *testing.T, path string) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return
		}
		t.Fatal(err)
	}
	if strings.Contains(string(raw), secretMarker) {
		// Значение не печатается: только путь и факт утечки.
		t.Errorf("маркер секрета обнаружен в %s", path)
	}
}

// TestSecretsMigration — Start переносит чувствительные ключи в хранилище:
// значения читаются через хранилище, открытые поля отсутствуют, ссылки видны.
func TestSecretsMigration(t *testing.T) {
	s, dir := startServerWithSecrets(t, map[string]any{
		"mode":             "all",
		"api_key":          secretMarker,
		"subscription_url": "https://user:" + secretMarker + "@sub.example.invalid/feed",
		"xray_links":       "vless://uuid-" + secretMarker + "@host:443",
	})
	// Значения в хранилище.
	for _, id := range []string{"api_key", "subscription_url", "xray_links"} {
		got, err := s.secrets.Get(id)
		if err != nil {
			t.Fatalf("Get %s: %v", id, err)
		}
		if got == "" {
			t.Errorf("%s: пустое значение в хранилище", id)
		}
	}
	// Открытые поля в состоянии отсутствуют; ссылки есть.
	st, err := s.store.Load()
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"api_key", "subscription_url", "xray_links"} {
		if _, ok := st.Data[id]; ok {
			t.Errorf("открытое поле %s осталось в состоянии", id)
		}
		if !hasSecretRef(st, id) {
			t.Errorf("нет ссылки на %s в sensitive_refs", id)
		}
	}
	// settings.get: api_key маскируется (ключ виден по ссылке).
	out, e := s.dispatch("settings.get", map[string]any{})
	if e != nil {
		t.Fatal(e)
	}
	settings, _ := out["settings"].(map[string]any)
	if settings["api_key"] != maskedSettings {
		t.Errorf("api_key = %v, хотим маскирование", settings["api_key"])
	}
	// state.get: sensitive_refs публичны, значения — нет.
	snap, e := s.dispatch("state.get", nil)
	if e != nil {
		t.Fatal(e)
	}
	data, _ := snap["data"].(map[string]any)
	refs, _ := data["sensitive_refs"].([]any)
	if len(refs) == 0 {
		t.Errorf("sensitive_refs пусты: %v", data)
	}
	// Утечек маркера нет: состояние, журнал, публичные выходы.
	assertNoMarkerInFile(t, filepath.Join(dir, "state.json"))
	assertNoMarkerInFile(t, filepath.Join(dir, "operations.jsonl"))
	if raw, _ := json.Marshal(snap); strings.Contains(string(raw), secretMarker) {
		t.Error("маркер в выводе state.get")
	}
	// Снимок отката лежит в защищённом каталоге секретов.
	snapshots, _ := filepath.Glob(filepath.Join(dir, "secrets", "migration-snapshots", "*.json"))
	if len(snapshots) == 0 {
		t.Error("снимок отката миграции не сохранён")
	}
}

// TestSecretsMigrationRepeat — повторный запуск: миграция идемпотентна,
// значения сохраняются, дубликаты не создаются.
func TestSecretsMigrationRepeat(t *testing.T) {
	dir := t.TempDir()
	s1, err := NewServer(dir)
	if err != nil {
		t.Fatal(err)
	}
	s1.SetWorkerSpawn(fakeSpawnForUpdate)
	if _, err := s1.Store().Save(func(st *storage.State) {
		st.Data["api_key"] = secretMarker
	}); err != nil {
		t.Fatal(err)
	}
	if err := s1.Start(); err != nil {
		t.Fatal(err)
	}
	first, err := s1.secrets.Get("api_key")
	if err != nil || first == "" {
		t.Fatalf("первый прогон: %q, %v", first, err)
	}
	s1.Stop()
	s2, err := NewServer(dir)
	if err != nil {
		t.Fatal(err)
	}
	s2.SetWorkerSpawn(fakeSpawnForUpdate)
	if err := s2.Start(); err != nil {
		t.Fatal(err)
	}
	defer s2.Stop()
	second, err := s2.secrets.Get("api_key")
	if err != nil || second != first {
		t.Fatalf("повторный прогон: %q, %v (хотим %q)", second, err, first)
	}
	st, _ := s2.store.Load()
	if _, ok := st.Data["api_key"]; ok {
		t.Error("открытое поле api_key вернулось после повтора")
	}
	ids, _ := s2.secrets.IDs()
	if len(ids) != 1 {
		t.Errorf("IDs после повтора = %v, хотим одну запись", ids)
	}
}

// TestSecretsPatchGoesToStore — settings.patch с api_key пишет в хранилище;
// открытое поле в состояние не попадает.
func TestSecretsPatchGoesToStore(t *testing.T) {
	s, dir := startServerWithSecrets(t, map[string]any{"mode": "all"})
	out, e := s.dispatch("settings.patch", map[string]any{
		"operation_id":        "op-secret-patch",
		"patch":               map[string]any{"api_key": secretMarker},
		"expected_config_rev": json.Number("1"),
	})
	if e != nil {
		t.Fatal(e)
	}
	_ = out
	got, err := s.secrets.Get("api_key")
	if err != nil || got != secretMarker {
		t.Fatalf("значение в хранилище = %q, %v", got, err)
	}
	st, _ := s.store.Load()
	if _, ok := st.Data["api_key"]; ok {
		t.Error("api_key в открытом состоянии после патча")
	}
	if !hasSecretRef(st, "api_key") {
		t.Error("нет ссылки на api_key")
	}
	assertNoMarkerInFile(t, filepath.Join(dir, "state.json"))
	assertNoMarkerInFile(t, filepath.Join(dir, "operations.jsonl"))
	// Чтение маскирует.
	res, e := s.dispatch("settings.get", map[string]any{"keys": []any{"api_key"}})
	if e != nil {
		t.Fatal(e)
	}
	settings, _ := res["settings"].(map[string]any)
	if settings["api_key"] != maskedSettings {
		t.Errorf("api_key = %v, хотим маскирование", settings["api_key"])
	}
}

// TestSecretsImportToFile — transfer.import с чувствительным ключом кладёт
// значение в хранилище (в состояние не попадает).
func TestSecretsImportToFile(t *testing.T) {
	s, dir := startServerWithSecrets(t, map[string]any{"mode": "all"})
	st, _ := s.store.Load()
	file := filepath.Join(t.TempDir(), "transfer.json")
	payload, _ := json.Marshal(map[string]any{
		"format":   1,
		"settings": map[string]any{"mode": "all", "api_key": secretMarker},
	})
	if err := os.WriteFile(file, payload, 0o600); err != nil {
		t.Fatal(err)
	}
	_, e := s.dispatch("transfer.import", map[string]any{
		"operation_id":        "op-secret-import",
		"path":                file,
		"expected_config_rev": json.Number(strconv.Itoa(st.Revision)),
	})
	if e != nil {
		t.Fatal(e)
	}
	got, err := s.secrets.Get("api_key")
	if err != nil || got != secretMarker {
		t.Fatalf("секрет из файла = %q, %v", got, err)
	}
	st2, _ := s.store.Load()
	if _, ok := st2.Data["api_key"]; ok {
		t.Error("api_key из файла попал в открытое состояние")
	}
	if !hasSecretRef(st2, "api_key") {
		t.Error("нет ссылки на импортированный api_key")
	}
	assertNoMarkerInFile(t, filepath.Join(dir, "state.json"))
}
