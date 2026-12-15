// Package fs — файловая оркестрация переноса (F2-03): резервная копия,
// манифест, атомарная активация и идемпотентность импорта. Чистые функции
// переноса (internal/kernel/transfer) не трогают файлы; здесь — только
// файловые операции поверх них.
//
// Границы: резерв и манифест записываются до первой замены состояния;
// активация — атомарная (Store.Update: временный файл, Sync, Rename);
// повтор импорта того же файла не создаёт дублей (манифест по хешу);
// устаревший план (ревизия) отклоняется до первой записи.
package fs

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"math"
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
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, transfer.MaxBytes+1))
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
	if hasRoutes && !transfer.PublicSetting(transfer.RoutesKey, routes) {
		return nil, fmt.Errorf("секреты в маршрутах")
	}
	applied := []string{}
	skipped := []string{}
	merged := map[string]any{}
	for _, key := range knownKeys {
		value, ok := settings[key]
		if !ok {
			continue
		}
		if !transfer.PublicSetting(key, value) || key == transfer.RoutesKey {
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
	profile, err := filepath.Abs(store.Path())
	if err != nil {
		return nil, err
	}
	report := &Report{Backup: BackupPath(dir), Manifest: filepath.Join(dir, ManifestName), Applied: applied, Skipped: skipped}
	saved, err := store.Update(func(st *storage.State) (bool, error) {
		if st.Revision != expectedRev {
			return false, fmt.Errorf("устаревший план: ревизия %d, ожидаемая %d", st.Revision, expectedRev)
		}
		before, err := json.Marshal(st)
		if err != nil {
			return false, err
		}
		input := digest(raw)
		old, err := readManifest(dir, profile)
		if err != nil && !os.IsNotExist(err) {
			return false, err
		}
		if err == nil && old.Input == input {
			current := digest(before)
			if current == old.After {
				if _, err := old.backup(dir); err != nil {
					return false, err
				}
				report.Already = true
				return false, nil
			}
			if current != old.Before && current != old.Restored {
				return false, fmt.Errorf("после импорта профиль изменился")
			}
		}
		// The intent alone never confirms success. Only the matching atomic state
		// image (including its revision) proves activation or rollback.
		m := manifest{Profile: profile, Input: input, Before: digest(before), Timestamp: time.Now().Unix()}
		if st.Revision < math.MaxInt {
			if st.Revision < math.MaxInt-1 {
				restored, err := json.Marshal(storage.State{Revision: st.Revision + 2, Data: st.Data})
				if err != nil {
					return false, err
				}
				m.Restored = digest(restored)
			}
			for k, v := range merged {
				st.Data[k] = v
			}
			after, err := json.Marshal(storage.State{Revision: st.Revision + 1, Data: st.Data})
			if err != nil {
				return false, err
			}
			m.After = digest(after)
		}
		encoded, err := json.Marshal(m)
		if err != nil {
			return false, err
		}
		if err := atomicWrite(report.Backup, before); err != nil {
			return false, fmt.Errorf("резерв: %w", err)
		}
		if err := atomicWrite(report.Manifest, encoded); err != nil {
			return false, fmt.Errorf("манифест: %w", err)
		}
		return true, nil
	})
	if err != nil {
		return nil, err
	}
	report.Revision = saved.Revision
	return report, nil
}

type manifest struct {
	Profile   string `json:"profile"`
	Input     string `json:"hash"`
	Before    string `json:"before"`
	After     string `json:"after"`
	Restored  string `json:"restored"`
	Timestamp int64  `json:"timestamp"`
}

func digest(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }

func readManifest(dir, profile string) (manifest, error) {
	var m manifest
	b, err := os.ReadFile(filepath.Join(dir, ManifestName))
	if err != nil {
		return m, err
	}
	if json.Unmarshal(b, &m) != nil || m.Profile != profile || m.Before == "" || m.Input == "" {
		return m, fmt.Errorf("несовместимый манифест или другой профиль")
	}
	return m, nil
}

func (m manifest) backup(dir string) (*storage.State, error) {
	b, err := os.ReadFile(BackupPath(dir))
	if err != nil {
		return nil, err
	}
	var st storage.State
	if digest(b) != m.Before || json.Unmarshal(b, &st) != nil || st.Data == nil || st.Revision < 0 {
		return nil, fmt.Errorf("повреждён резерв")
	}
	return &st, nil
}

// Restore never rewinds the revision or overwrites later edits.
func Restore(store *storage.Store, dir string) error {
	profile, err := filepath.Abs(store.Path())
	if err != nil {
		return err
	}
	_, err = store.Update(func(st *storage.State) (bool, error) {
		m, err := readManifest(dir, profile)
		if err != nil {
			return false, err
		}
		backup, err := m.backup(dir)
		if err != nil {
			return false, err
		}
		b, err := json.Marshal(st)
		if err != nil {
			return false, err
		}
		switch digest(b) {
		case m.Before, m.Restored:
			return false, nil
		case m.After:
			st.Data = backup.Data
			return true, nil
		default:
			return false, fmt.Errorf("конфликт восстановления: профиль изменён")
		}
	})
	return err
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

func containsKey(list []string, key string) bool {
	for _, item := range list {
		if item == key {
			return true
		}
	}
	return false
}

// injectWriteFailure — точка инъекции отказов записи (QR05): если задана,
// atomicWrite завершается ошибкой для указанного пути до записи (имитация
// полного диска или обрыва фазы). nil — штатное поведение.
var injectWriteFailure func(path string) error

func atomicWrite(path string, data []byte) error {
	if injectWriteFailure != nil {
		if err := injectWriteFailure(path); err != nil {
			return err
		}
	}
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
