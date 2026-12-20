package storage

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"time"
)

// F02: хранилище секретов профиля. domain/secrets остаётся чистым
// (маскирование); здесь — файловое хранилище с межпроцессной блокировкой.
//
// Раскладка каталога секретов (защищённый каталог профиля):
//   - secrets.json — значения (атомарная замена: временный файл, Sync,
//     Rename); при сбое записи прежняя версия сохраняется;
//   - secrets.lock — постоянный объект блокировки (никогда не заменяется
//     при rename): блокировка охватывает чтение последней версии,
//     изменение и запись под одним объектом.
//
// Защита: каталог 0700, файл 0600 (Linux — права только владельца);
// симлинки и reparse points отклоняются; при недоступной обязательной
// защите — диагностируемый отказ (ErrSecretsInsecure). Ограничение прав
// НЕ является шифрованием: проект не требует шифрования хранилища
// (ADR-020: файловый формат профиля), ключ рядом с данными не создаётся.

// DefaultSecretsWait — предел ожидания блокировки по умолчанию.
const DefaultSecretsWait = 5 * time.Second

// Ошибки хранилища секретов (диагностируемые отказы).
var (
	// ErrSecretsBusy — блокировка занята другим экземпляром (тайм-аут ожидания).
	ErrSecretsBusy = errors.New("хранилище секретов занято")
	// ErrSecretsCorrupt — данные повреждены; пустым хранилищем не подменяются.
	ErrSecretsCorrupt = errors.New("хранилище секретов повреждено")
	// ErrSecretsInsecure — каталог/файл небезопасен (симлинк, reparse point,
	// права, владелец): работа с секретами отказана.
	ErrSecretsInsecure = errors.New("небезопасное хранилище секретов")
	// ErrSecretsNotFound — запись с таким ID отсутствует.
	ErrSecretsNotFound = errors.New("секрет не найден")
)

// SecretsStore — узкий интерфейс чтения/записи/удаления секретов по
// непрозрачному ID. Значение разрешается в момент использования; ID
// непрозрачен для вызывающей стороны (путь файла не возвращается).
type SecretsStore interface {
	Get(id string) (string, error)
	Set(id, value string) error
	Delete(id string) error
	ReplaceAll(values map[string]string) error
	IDs() ([]string, error)
}

// FileSecretsStore — файловое хранилище секретов в защищённом каталоге.
type FileSecretsStore struct {
	dir string
	// WaitLimit — предел ожидания блокировки (0 — DefaultSecretsWait).
	WaitLimit time.Duration
	// Швы тестов управляемых отказов (nil — штатные операции).
	syncFn   func(f *os.File) error
	renameFn func(src, dst string) error
}

// NewFileSecretsStore создаёт хранилище в каталоге dir (создаётся при
// первой операции с проверкой безопасности).
func NewFileSecretsStore(dir string) *FileSecretsStore {
	return &FileSecretsStore{dir: dir}
}

// SetFailureSeams задаёт швы сбоя записи (тесты отказов атомарной замены).
func (s *FileSecretsStore) SetFailureSeams(syncFn func(f *os.File) error, renameFn func(src, dst string) error) {
	s.syncFn = syncFn
	s.renameFn = renameFn
}

const (
	secretsFileName = "secrets.json"
	secretsLockName = "secrets.lock"
	secretsFileMode = 0o600
	secretsDirMode  = 0o700
)

func (s *FileSecretsStore) filePath() string { return filepath.Join(s.dir, secretsFileName) }
func (s *FileSecretsStore) lockPath() string { return filepath.Join(s.dir, secretsLockName) }

// Dir — каталог хранилища (для связанных защищённых данных: снимки отката).
func (s *FileSecretsStore) Dir() string { return s.dir }

func (s *FileSecretsStore) waitLimit() time.Duration {
	if s.WaitLimit > 0 {
		return s.WaitLimit
	}
	return DefaultSecretsWait
}

// secretsFile — формат secrets.json.
type secretsFile struct {
	Version int               `json:"version"`
	Values  map[string]string `json:"values"`
}

// ensureDir создаёт каталог секретов с защитой от симлинков/reparse points
// и проверяет права. Отказ — ErrSecretsInsecure (диагностируемый).
func (s *FileSecretsStore) ensureDir() error {
	if err := os.MkdirAll(s.dir, secretsDirMode); err != nil {
		return fmt.Errorf("%w: каталог: %v", ErrSecretsInsecure, err)
	}
	info, err := os.Lstat(s.dir)
	if err != nil {
		return fmt.Errorf("%w: каталог: %v", ErrSecretsInsecure, err)
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("%w: каталог не является обычным каталогом", ErrSecretsInsecure)
	}
	if err := checkReparsePoint(s.dir); err != nil {
		return err
	}
	// Принудительные права только владельца: MkdirAll не меняет права уже
	// существующего каталога (например, t.TempDir), а umask сужает mode.
	if err := enforceDirMode(s.dir); err != nil {
		return fmt.Errorf("%w: права каталога: %v", ErrSecretsInsecure, err)
	}
	info, err = os.Lstat(s.dir)
	if err != nil {
		return err
	}
	return checkDirOwnership(s.dir, info)
}

// readLocked читает файл секретов под захваченной блокировкой.
// Повреждённые данные — ErrSecretsCorrupt (не подменяются пустым хранилищем).
func (s *FileSecretsStore) readLocked() (map[string]string, error) {
	info, err := os.Lstat(s.filePath())
	if os.IsNotExist(err) {
		return map[string]string{}, nil
	}
	if err != nil {
		return nil, err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%w: файл секретов не обычный файл", ErrSecretsInsecure)
	}
	if err := checkReparsePoint(s.filePath()); err != nil {
		return nil, err
	}
	if err := checkFileOwnership(s.filePath(), info); err != nil {
		return nil, err
	}
	if err := checkFilePermissions(s.filePath()); err != nil {
		return nil, err
	}
	f, err := os.Open(s.filePath())
	if err != nil {
		return nil, err
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil || !os.SameFile(info, opened) {
		return nil, ErrSecretsInsecure
	}
	raw, err := io.ReadAll(f)
	if err != nil {
		return nil, err
	}
	var parsed secretsFile
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrSecretsCorrupt, err)
	}
	if parsed.Version != 1 {
		return nil, fmt.Errorf("%w: версия %d", ErrSecretsCorrupt, parsed.Version)
	}
	if parsed.Values == nil {
		parsed.Values = map[string]string{}
	}
	return parsed.Values, nil
}

// writeLocked атомарно записывает файл секретов (временный файл, Sync,
// Rename). Объект блокировки отдельный и постоянный: замена файла его
// не затрагивает. При сбое записи прежняя версия сохраняется.
func (s *FileSecretsStore) writeLocked(values map[string]string) error {
	data, err := json.Marshal(secretsFile{Version: 1, Values: values})
	if err != nil {
		return err
	}
	dir := filepath.Dir(s.filePath())
	tmp, err := os.CreateTemp(dir, secretsFileName+".tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if err := tmp.Chmod(secretsFileMode); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	sync := tmp.Sync
	if s.syncFn != nil {
		sync = func() error { return s.syncFn(tmp) }
	}
	if err := sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	rename := os.Rename
	if s.renameFn != nil {
		rename = s.renameFn
	}
	if err := rename(tmpName, s.filePath()); err != nil {
		return err
	}
	return checkFilePermissions(s.filePath())
}

// Get читает значение по ID под блокировкой.
func (s *FileSecretsStore) Get(id string) (string, error) {
	values, err := s.underLockValues(func() (map[string]string, error) { return s.readLocked() })
	if err != nil {
		return "", err
	}
	value, ok := values[id]
	if !ok {
		return "", ErrSecretsNotFound
	}
	return value, nil
}

// Set записывает значение по ID (чтение-изменение-запись под одной
// блокировкой).
func (s *FileSecretsStore) Set(id, value string) error {
	if id == "" {
		return errors.New("пустой ID секрета")
	}
	return s.underLock(func() (map[string]string, error) {
		values, err := s.readLocked()
		if err != nil {
			return nil, err
		}
		values[id] = value
		return values, s.writeLocked(values)
	})
}

// Delete удаляет запись по ID; отсутствующая запись — идемпотентный успех.
func (s *FileSecretsStore) Delete(id string) error {
	return s.underLock(func() (map[string]string, error) {
		values, err := s.readLocked()
		if err != nil {
			return nil, err
		}
		if _, ok := values[id]; !ok {
			return values, nil
		}
		delete(values, id)
		return values, s.writeLocked(values)
	})
}

// ReplaceAll пакетная замена: заданные ID записываются, остальные — удаляются
// (полная замена набора под одной блокировкой).
func (s *FileSecretsStore) ReplaceAll(values map[string]string) error {
	for id := range values {
		if id == "" {
			return errors.New("пустой ID секрета")
		}
	}
	return s.underLock(func() (map[string]string, error) {
		if _, err := s.readLocked(); err != nil {
			return nil, err
		}
		next := make(map[string]string, len(values))
		for id, value := range values {
			next[id] = value
		}
		return next, s.writeLocked(next)
	})
}

// IDs возвращает отсортированный список ID записей.
func (s *FileSecretsStore) IDs() ([]string, error) {
	values, err := s.underLockValues(func() (map[string]string, error) { return s.readLocked() })
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(values))
	for id := range values {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids, nil
}

// underLock выполняет операцию под межпроцессной блокировкой с пределом
// ожидания (ErrSecretsBusy по тайм-ауту).
func (s *FileSecretsStore) underLock(op func() (map[string]string, error)) error {
	_, err := s.underLockValues(op)
	return err
}

func (s *FileSecretsStore) underLockValues(op func() (map[string]string, error)) (map[string]string, error) {
	return s.underLockContext(context.Background(), op)
}

// underLockContext — блокировка с отменой по контексту и пределом ожидания.
func (s *FileSecretsStore) underLockContext(ctx context.Context, op func() (map[string]string, error)) (map[string]string, error) {
	if err := s.ensureDir(); err != nil {
		return nil, err
	}
	if info, e := os.Lstat(s.lockPath()); e == nil {
		if !info.Mode().IsRegular() || checkReparsePoint(s.lockPath()) != nil || checkFileOwnership(s.lockPath(), info) != nil {
			return nil, ErrSecretsInsecure
		}
	} else if !os.IsNotExist(e) {
		return nil, e
	}
	release, err := s.acquireLockContext(ctx, s.waitLimit())
	if err != nil {
		return nil, err
	}
	defer release()
	return op()
}

// Контекстные варианты операций: отмена ожидания блокировки (контекст)
// при том же пределом ожидания.
func (s *FileSecretsStore) GetContext(ctx context.Context, id string) (string, error) {
	values, err := s.underLockContext(ctx, func() (map[string]string, error) { return s.readLocked() })
	if err != nil {
		return "", err
	}
	value, ok := values[id]
	if !ok {
		return "", ErrSecretsNotFound
	}
	return value, nil
}

func (s *FileSecretsStore) SetContext(ctx context.Context, id, value string) error {
	if id == "" {
		return errors.New("пустой ID секрета")
	}
	_, err := s.underLockContext(ctx, func() (map[string]string, error) {
		values, err := s.readLocked()
		if err != nil {
			return nil, err
		}
		values[id] = value
		return values, s.writeLocked(values)
	})
	return err
}

func (s *FileSecretsStore) DeleteContext(ctx context.Context, id string) error {
	_, err := s.underLockContext(ctx, func() (map[string]string, error) {
		values, err := s.readLocked()
		if err != nil {
			return nil, err
		}
		delete(values, id)
		return values, s.writeLocked(values)
	})
	return err
}

func (s *FileSecretsStore) ReplaceAllContext(ctx context.Context, values map[string]string) error {
	for id := range values {
		if id == "" {
			return errors.New("пустой ID секрета")
		}
	}
	_, err := s.underLockContext(ctx, func() (map[string]string, error) {
		if _, err := s.readLocked(); err != nil {
			return nil, err
		}
		next := make(map[string]string, len(values))
		for id, value := range values {
			next[id] = value
		}
		return next, s.writeLocked(next)
	})
	return err
}

// HoldLock — шов межпроцессных тестов: удерживает блокировку хранилища
// до вызова release (или завершения процесса — ядро освобождает блокировку).
// Контекст ограничивает ожидание захвата.
func (s *FileSecretsStore) HoldLock(ctx context.Context) (func(), error) {
	if err := s.ensureDir(); err != nil {
		return nil, err
	}
	return s.acquireLockContext(ctx, s.waitLimit())
}

var _ SecretsStore = (*FileSecretsStore)(nil)
