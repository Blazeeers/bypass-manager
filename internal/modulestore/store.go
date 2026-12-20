// Package modulestore — локальный реестр установленных модулей (M04.6):
// установка из пакета (проверка манифеста contracts/modules/v1 + digest
// файлов), удаление, включение/отключение, список, состояние. Каталог
// модулей задаётся вызывающей стороной (вне домашнего каталога — M05.1).
// Пакет — чистая файловая логика без Daemon/CLI; запуск процесса —
// internal/modulehost (M05).
package modulestore

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	mod "github.com/Blazeeers/bypass-manager/contracts/modules/v1"
)

// Состояния модуля в реестре.
const (
	StateInstalled = "installed" // установлен и включён
	StateDisabled  = "disabled"  // установлен, но отключён
)

// ErrNotFound — модуль не установлен.
var ErrNotFound = errors.New("модуль не установлен")

// Entry — запись реестра: манифест + состояние + источник установки + ревизия.
// Revision — счётчик мутаций состояния (растёт при каждом Enable/Disable);
// Source — каталог пакета-источника. Поля добавлены в M06; старый state.json
// без них читается как revision=0, source="".
type Entry struct {
	Manifest mod.Manifest
	State    string
	Source   string
	Revision int
}

// Store — реестр модулей в каталоге dir.
type Store struct {
	switchHook func(string) // crash-test barrier, nil in production
	dir        string
}

func New(dir string) *Store {
	return &Store{dir: dir}
}

// Dir — каталог реестра.
func (s *Store) Dir() string { return s.dir }

func (s *Store) moduleDir(id string) string {
	return filepath.Join(s.dir, id)
}

func (s *Store) statePath(id string) string {
	return filepath.Join(s.moduleDir(id), "state.json")
}

// Install — установить модуль из пакета pkgDir (manifest.json + файлы).
// Проверяет манифест (contracts/modules/v1) и digest каждого файла; копирует
// файлы в реестр. Повторная установка того же ID отклоняется (сначала Remove).
func (s *Store) Install(pkgDir string) (Entry, error) {
	return s.Put(pkgDir, "", false, "")
}

// validatePackage — чтение и проверка манифеста пакета + digest каждого файла.
func validatePackage(pkgDir string) (mod.Manifest, error) {
	info, err := os.Lstat(filepath.Join(pkgDir, "manifest.json"))
	if err != nil || !info.Mode().IsRegular() || info.Size() > 1<<20 {
		return mod.Manifest{}, errors.New("invalid package manifest")
	}
	raw, err := os.ReadFile(filepath.Join(pkgDir, "manifest.json"))
	if err != nil {
		return mod.Manifest{}, fmt.Errorf("манифест пакета: %w", err)
	}
	m, err := mod.Parse(raw)
	if err != nil {
		return mod.Manifest{}, err
	}
	if !filepath.IsLocal(m.ID) {
		return mod.Manifest{}, errors.New("invalid module id")
	}
	found := false
	for _, f := range m.Files {
		if f.Path == m.Entry {
			found = true
		}
		rel := filepath.FromSlash(f.Path)
		if !filepath.IsLocal(rel) || strings.HasPrefix(rel, ".") || strings.EqualFold(rel, "manifest.json") || strings.EqualFold(rel, "state.json") {
			return mod.Manifest{}, errors.New("reserved package path")
		}
		name := pkgDir
		for _, part := range strings.Split(f.Path, "/") {
			name = filepath.Join(name, part)
			st, err := os.Lstat(name)
			if err != nil || st.Mode()&os.ModeSymlink != 0 {
				return mod.Manifest{}, errors.New("invalid package file")
			}
		}
		st, err := os.Stat(name)
		if err != nil || !st.Mode().IsRegular() || st.Size() != f.Size {
			return mod.Manifest{}, errors.New("invalid package size")
		}
		in, err := os.Open(name)
		if err != nil {
			return mod.Manifest{}, err
		}
		h := sha256.New()
		n, readErr := io.Copy(h, io.LimitReader(in, f.Size+1))
		closeErr := in.Close()
		if readErr != nil || closeErr != nil || n != f.Size {
			return mod.Manifest{}, errors.New("package read or size mismatch")
		}
		if hex.EncodeToString(h.Sum(nil)) != f.SHA256 {
			return mod.Manifest{}, fmt.Errorf("файл %q: digest не совпадает с манифестом", f.Path)
		}
	}
	if !found {
		return mod.Manifest{}, errors.New("entry missing from file list")
	}
	return m, nil
}

// ValidatePackage — проверка пакета (манифест + digest файлов) без установки.
// Используется, чтобы не начинать деструктивную операцию при заведомо битом
// пакете (например, откат модуля).
func ValidatePackage(pkgDir string) error {
	_, err := validatePackage(pkgDir)
	return err
}

// Remove — удалить модуль из реестра.
func (s *Store) Remove(id string) error {
	unlock, err := s.lock()
	if err != nil {
		return err
	}
	defer unlock()
	release, err := s.Lease(id)
	if err != nil {
		return err
	}
	defer release()
	e, err := s.Get(id)
	if err != nil {
		return err
	}
	if err = s.check(e.Manifest, false); err != nil {
		return err
	}
	return os.RemoveAll(s.moduleDir(id))
}

// Enable — включить модуль (state → installed), увеличив ревизию.
func (s *Store) Enable(id string) error {
	return s.change(id, StateInstalled)
}

// Disable — отключить модуль (state → disabled), увеличив ревизию.
func (s *Store) Disable(id string) error {
	return s.change(id, StateDisabled)
}

// Get — запись реестра по ID.
func (s *Store) Get(id string) (Entry, error) {
	p, err := s.readPointer(id)
	if err != nil {
		return Entry{}, err
	}
	target := filepath.Join(s.moduleDir(id), p.Slot)
	raw, err := os.ReadFile(filepath.Join(target, "manifest.json"))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return Entry{}, fmt.Errorf("%w: %s", ErrNotFound, id)
		}
		return Entry{}, err
	}
	m, err := mod.Parse(raw)
	if err != nil || m.ID != id {
		return Entry{}, errors.New("invalid installed manifest")
	}
	if p.Digest != "" {
		d, err := mod.ManifestDigest(m)
		if err != nil || d != p.Digest {
			return Entry{}, errors.New("installed manifest changed")
		}
	}
	return Entry{Manifest: m, State: p.State, Source: p.Source, Revision: p.Revision}, nil
}

// List — записи реестра, отсортированные по ID.
func (s *Store) List() ([]Entry, error) {
	ids, err := idsIn(s.dir)
	if err != nil {
		return nil, err
	}
	out := make([]Entry, 0, len(ids))
	for _, id := range ids {
		e, err := s.Get(id)
		if err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, nil
}

// Slot — активный каталог пакета модуля в реестре (корень состава:
// файлы манифеста + manifest.json). Для модулей без слотов (v1-раскладка)
// возвращает каталог модуля. Ошибки: модуль не установлен / запись невалидна.
func (s *Store) Slot(id string) (string, error) {
	p, err := s.readPointer(id)
	if err != nil {
		return "", err
	}
	if p.Slot == "" {
		return s.moduleDir(id), nil
	}
	return filepath.Join(s.moduleDir(id), p.Slot), nil
}

// Runnable — абсолютный путь к точке входа модуля, если он установлен и
// включён; иначе ошибка (не установлен / отключён). Точка входа — из
// манифеста (entry), относительно каталога модуля.
func (s *Store) Runnable(id string) (string, error) {
	e, err := s.Get(id)
	if err != nil {
		return "", err
	}
	if e.State != StateInstalled {
		return "", fmt.Errorf("модуль %q отключён (включи сначала)", id)
	}
	p, err := s.readPointer(id)
	if err != nil || p.Revision != e.Revision || p.State != StateInstalled {
		return "", errors.New("module changed")
	}
	dir := filepath.Join(s.moduleDir(id), p.Slot)
	m, err := validatePackage(dir)
	if err != nil {
		return "", err
	}
	d, err := mod.ManifestDigest(m)
	if err != nil || (p.Digest != "" && p.Digest != d) || m.ID != id {
		return "", errors.New("module id mismatch")
	}
	return filepath.Join(dir, filepath.FromSlash(m.Entry)), nil
}

func idsIn(dir string) ([]string, error) {
	ents, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	var ids []string
	for _, e := range ents {
		if e.IsDir() && mod.ValidName(e.Name()) {
			ids = append(ids, e.Name())
		}
	}
	sort.Strings(ids)
	return ids, nil
}

func copyFile(src, dst string, size int64) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o700)
	if err != nil {
		return err
	}
	if n, err := io.Copy(out, io.LimitReader(in, size+1)); err != nil || n != size {
		out.Close()
		return errors.New("copy failed or module changed")
	}
	if err := out.Sync(); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}
