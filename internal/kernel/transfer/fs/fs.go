// Package fs — файловая оркестрация переноса (F2-03): резервная копия,
// манифест, атомарная активация и идемпотентность импорта. Чистые функции
// переноса (internal/kernel/transfer) не трогают файлы; здесь — только
// файловые операции поверх них.
//
// Границы: резерв и манифест записываются до первой замены состояния;
// активация — атомарная (Store.Save: временный файл, Sync, Rename);
// повтор импорта того же файла не создаёт дублей (манифест по хешу);
// устаревший план (ревизия) отклоняется до первой записи.
package fs

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/kernel/transfer"
	"github.com/Blazeeers/bypass-manager/internal/storage"
)

// Имена файлов резерва и манифеста в каталоге переноса.
const (
	BackupName   = "transfer-backup.json"
	ManifestName = "transfer-manifest.json"
)

// Report — итог импорта: применённые ключи, пропуски, резерв и манифест.
type Report struct {
	Applied  []string `json:"applied"`
	Skipped  []string `json:"skipped"`
	Already  bool     `json:"already"`
	Backup   string   `json:"backup"`
	Manifest string   `json:"manifest"`
	Revision int      `json:"revision"`
}

// Export записывает файл переноса атомарно: формат, настройки (известные
// ключи, секреты по флагу), маршруты. Исходное состояние не изменяется.
func Export(store *storage.Store, path string, knownKeys []string, includeSecrets bool) error {
	st, err := store.Load()
	if err != nil {
		return err
	}
	payload := map[string]any{
		"format":   transfer.FormatVersion,
		"settings": transfer.SettingsFrom(st.Data, includeSecrets, knownKeys),
		"routes":   transfer.RoutesForExport(st.Data, includeSecrets),
	}
	data, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	return atomicWrite(path, data)
}

// Import читает файл переноса и переносит настройки в хранилище:
// проверка формата и размера, устаревший план — отказ до записи,
// повтор того же файла — без дублей (манифест по хешу), резерв и манифест
// до первой замены, активация атомарна. Ключи не из knownKeys и секреты
// пропускаются с заметкой в Skipped; тихой подмены нет.
func Import(store *storage.Store, dir string, path string, expectedRev int, knownKeys []string) (*Report, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("чтение файла переноса: %w", err)
	}
	data, _, reason := transfer.Decode(raw)
	if reason != "" {
		return nil, fmt.Errorf("файл переноса: %s", reason)
	}
	if err := checkFormat(data); err != nil {
		return nil, err
	}
	settings, ok := data["settings"].(map[string]any)
	if !ok {
		return nil, fmt.Errorf("файл переноса: settings не объект")
	}
	routes, hasRoutes := data["routes"]
	if hasRoutes {
		switch routes.(type) {
		case map[string]any, string:
		default:
			return nil, fmt.Errorf("файл переноса: routes не объект и не строка")
		}
	}
	st, err := store.Load()
	if err != nil {
		return nil, err
	}
	// Устаревший план — отказ до первой записи (ни резерва, ни манифеста).
	if st.Revision != expectedRev {
		return nil, fmt.Errorf("устаревший план: ревизия %d, ожидаемая %d", st.Revision, expectedRev)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	hash := sha256.Sum256(raw)
	hashStr := hex.EncodeToString(hash[:])
	manifestPath := filepath.Join(dir, ManifestName)
	// Идемпотентность: тот же файл уже импортирован — без дублей.
	if prev, err := os.ReadFile(manifestPath); err == nil {
		var man struct {
			Hash string `json:"hash"`
		}
		if json.Unmarshal(prev, &man) == nil && man.Hash == hashStr {
			return &Report{Already: true, Manifest: manifestPath, Backup: BackupPath(dir), Revision: st.Revision}, nil
		}
	}
	// Резерв до первой замены: копия текущего состояния (отсутствующий
	// state.json — пустой профиль, резерв не создаётся).
	backup := BackupPath(dir)
	if _, err := os.Stat(store.Path()); err == nil {
		if err := atomicCopy(store.Path(), backup); err != nil {
			return nil, fmt.Errorf("резерв: %w", err)
		}
	}
	// Сборка слияния: известные ключи; секреты и незнакомые — в пропуск.
	applied := []string{}
	skipped := []string{}
	merged := map[string]any{}
	for _, key := range knownKeys {
		value, ok := settings[key]
		if !ok {
			continue
		}
		if isSecretKey(key) {
			skipped = append(skipped, key)
			continue
		}
		merged[key] = value
		applied = append(applied, key)
	}
	for key := range settings {
		if !containsKey(knownKeys, key) {
			skipped = append(skipped, key)
		}
	}
	if hasRoutes {
		merged[transfer.RoutesKey] = routes
		applied = append(applied, transfer.RoutesKey)
	}
	// Манифест до активации.
	manifest := map[string]any{
		"hash":      hashStr,
		"format":    transfer.FormatVersion,
		"applied":   applied,
		"skipped":   skipped,
		"timestamp": time.Now().Unix(),
	}
	manData, err := json.Marshal(manifest)
	if err != nil {
		return nil, err
	}
	if err := atomicWrite(manifestPath, manData); err != nil {
		return nil, fmt.Errorf("манифест: %w", err)
	}
	// Активация: атомарная запись под блокировкой хранилища.
	saved, err := store.Save(func(next *storage.State) {
		for key, value := range merged {
			next.Data[key] = value
		}
	})
	if err != nil {
		return nil, fmt.Errorf("активация: %w", err)
	}
	return &Report{Applied: applied, Skipped: skipped, Backup: backup, Manifest: manifestPath, Revision: saved.Revision}, nil
}

// Restore возвращает состояние из резервной копии (атомарная замена);
// копия должна разбираться совместимым читателем.
func Restore(store *storage.Store, dir string) error {
	backup := BackupPath(dir)
	data, err := os.ReadFile(backup)
	if err != nil {
		return fmt.Errorf("резерв: %w", err)
	}
	var st struct {
		Revision *int           `json:"revision"`
		Data     map[string]any `json:"data"`
	}
	if err := json.Unmarshal(data, &st); err != nil {
		return fmt.Errorf("резерв не разбирается: %w", err)
	}
	if st.Revision == nil || *st.Revision < 0 || st.Data == nil {
		return fmt.Errorf("резерв: повреждены revision или data")
	}
	return atomicWrite(store.Path(), data)
}

// BackupPath — путь резервной копии в каталоге переноса.
func BackupPath(dir string) string { return filepath.Join(dir, BackupName) }

// checkFormat — версия формата переноса: неизвестная или старшая — явный
// отказ (Decode разбирает числа как float64).
func checkFormat(data map[string]any) error {
	format, ok := data["format"]
	if !ok {
		return fmt.Errorf("файл переноса: нет поля format")
	}
	num, ok := format.(float64)
	if !ok {
		return fmt.Errorf("поле format: ожидалось число")
	}
	if num != float64(transfer.FormatVersion) {
		return fmt.Errorf("формат переноса %v не поддерживается (ожидался %d)", num, transfer.FormatVersion)
	}
	return nil
}

func isSecretKey(key string) bool {
	for _, secret := range transfer.SecretKeys {
		if key == secret {
			return true
		}
	}
	return false
}

func containsKey(list []string, key string) bool {
	for _, item := range list {
		if item == key {
			return true
		}
	}
	return false
}

func atomicWrite(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, path)
}

func atomicCopy(src, dst string) error {
	data, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	return atomicWrite(dst, data)
}
