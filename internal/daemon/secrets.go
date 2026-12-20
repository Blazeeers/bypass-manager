package daemon

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/kernel/transfer"
	"github.com/Blazeeers/bypass-manager/internal/observability"
	"github.com/Blazeeers/bypass-manager/internal/storage"
)

// F02: хранилище секретов профиля (FileSecretsStore) и миграция из открытого
// состояния. domain/secrets остаётся чистым (маскирование); значения живут в
// защищённом каталоге <профиль>/secrets под межпроцессной блокировкой.
//
// Ссылка в общем состоянии: secret_refs — список ID чувствительных ключей
// (без значений). После миграции рабочее чтение старого открытого поля
// отсутствует: значение разрешается в момент использования через хранилище.

// migrationSnapshotTTL — срок жизни защищённого снимка отката миграции.
const migrationSnapshotTTL = 7 * 24 * time.Hour

const (
	// sensitiveRefsKey — имя ключа ссылок в состоянии. Имя не должно
	// совпадать с паттерном маскирования (secret|token|...), иначе список
	// ссылок маскировался бы целиком.
	sensitiveRefsKey     = "sensitive_refs"
	migrationSnapshotDir = "migration-snapshots"
)

// isSecretKey — ключ переносится в хранилище: учётные данные узлов
// (xray_links), чувствительные части URI и подписок (subscription_url,
// subscription, xray_subscription), api_key и ключи с чувствительным именем.
// Отдельные ключи доверия и IPC-токены в состояние не входят и не переносятся.
func isSecretKey(key string) bool {
	for _, name := range transfer.SecretKeys {
		if key == name {
			return true
		}
	}
	for _, name := range transfer.OmarchySecretKeys {
		if key == name {
			return true
		}
	}
	return observability.MaskKey(key)
}

// secretRefs читает список ссылок на секреты из состояния.
func secretRefs(st *storage.State) []string {
	list, _ := st.Data[sensitiveRefsKey].([]any)
	refs := make([]string, 0, len(list))
	for _, item := range list {
		if id, ok := item.(string); ok && id != "" {
			refs = append(refs, id)
		}
	}
	sort.Strings(refs)
	return refs
}

// hasSecretRef — есть ли ссылка на ID в состоянии.
func hasSecretRef(st *storage.State, id string) bool {
	for _, ref := range secretRefs(st) {
		if ref == id {
			return true
		}
	}
	return false
}

// setSecretRef атомарно добавляет ссылку в состояние (под вызывающей
// блокировкой операции: вызывается внутри store.Update/Save).
func setSecretRef(st *storage.State, id string) {
	refs := map[string]bool{}
	for _, ref := range secretRefs(st) {
		refs[ref] = true
	}
	refs[id] = true
	list := make([]any, 0, len(refs))
	for ref := range refs {
		list = append(list, ref)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].(string) < list[j].(string) })
	st.Data[sensitiveRefsKey] = list
}

// migrateSecretsToStore — повторяемая миграция F02: чувствительные строковые
// ключи state.Data → хранилище секретов. Шаги: чтение старого профиля без
// изменения → защищённые записи → проверка обратного чтения → атомарное
// переключение ссылок (старые поля удаляются тем же Update) → только затем
// устаревшие поля отсутствуют. Сбой на любом шаге не теряет данные: до
// переключения состояние не меняется. Снимок отката (защищённый, ограниченный
// срок) сохраняется до переключения.
func (s *Server) migrateSecretsToStore() error {
	st, err := s.store.Load()
	if err != nil {
		return err
	}
	moved := map[string]string{}
	for key, value := range st.Data {
		if !isSecretKey(key) {
			continue
		}
		text, ok := value.(string)
		if !ok || strings.TrimSpace(text) == "" {
			continue
		}
		moved[key] = text
	}
	s.cleanupMigrationSnapshots()
	if len(moved) == 0 {
		// Нечего переносить: ссылки уже есть (повтор) или секретов нет.
		return nil
	}
	// Защищённый совместимый снимок до переключения (откат, ограниченный срок).
	if err := s.saveMigrationSnapshot(st); err != nil {
		return err
	}
	// Записи в хранилище + проверка обратного чтения.
	for id, value := range moved {
		if err := s.secrets.Set(id, value); err != nil {
			return fmt.Errorf("запись секрета %s: %w", id, err)
		}
		back, err := s.resolveSecret(id)
		if err != nil {
			return fmt.Errorf("обратное чтение секрета %s: %w", id, err)
		}
		if back != value {
			return fmt.Errorf("секрет %s не прошёл проверку обратного чтения", id)
		}
	}
	// Атомарное переключение ссылок: старые поля удаляются тем же Update.
	if _, err := s.store.Update(func(next *storage.State) (bool, error) {
		for id := range moved {
			delete(next.Data, id)
			setSecretRef(next, id)
		}
		return true, nil
	}); err != nil {
		return err
	}
	return nil
}

// saveMigrationSnapshot сохраняет защищённый снимок состояния до миграции
// (каталог секретов, 0600; срок жизни — migrationSnapshotTTL).
func (s *Server) saveMigrationSnapshot(st *storage.State) error {
	dir := filepath.Join(s.secrets.Dir(), migrationSnapshotDir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	data, err := json.Marshal(st)
	if err != nil {
		return err
	}
	name := fmt.Sprintf("snapshot-%d.json", time.Now().UnixNano())
	path := filepath.Join(dir, name)
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// cleanupMigrationSnapshots удаляет снимки с истёкшим сроком жизни.
func (s *Server) cleanupMigrationSnapshots() {
	dir := filepath.Join(s.secrets.Dir(), migrationSnapshotDir)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		info, err := entry.Info()
		if err != nil || time.Since(info.ModTime()) > migrationSnapshotTTL {
			_ = os.Remove(filepath.Join(dir, entry.Name()))
		}
	}
}

// resolveSecret разрешает значение секрета в момент использования.
func (s *Server) resolveSecret(id string) (string, error) {
	return s.secrets.Get(id)
}

// importSecretsFromFile — F02: чувствительные ключи файла переноса в
// хранилище секретов + ссылки в состояние. Идемпотентно (Set и ссылки
// не дублируются); битый файл игнорируется (импорт его уже отклонил).
func (s *Server) importSecretsFromFile(path string) error {
	raw, err := readTransferInput(path)
	if err != nil {
		return err
	}
	data, _, reason := transfer.Decode(raw)
	if reason != "" {
		return nil
	}
	settings, _ := data["settings"].(map[string]any)
	secretValues := map[string]string{}
	for key, value := range settings {
		if !isSecretKey(key) {
			continue
		}
		text, ok := value.(string)
		if !ok || strings.TrimSpace(text) == "" {
			continue
		}
		secretValues[key] = text
	}
	if len(secretValues) == 0 {
		return nil
	}
	for id, value := range secretValues {
		if err := s.secrets.Set(id, value); err != nil {
			return err
		}
	}
	_, err = s.store.Update(func(st *storage.State) (bool, error) {
		for id := range secretValues {
			setSecretRef(st, id)
		}
		return true, nil
	})
	return err
}
