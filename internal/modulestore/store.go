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
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"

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
	dir string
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
	m, err := validatePackage(pkgDir)
	if err != nil {
		return Entry{}, err
	}
	target := s.moduleDir(m.ID)
	if _, err := os.Stat(target); err == nil {
		return Entry{}, fmt.Errorf("модуль %q уже установлен (сначала remove)", m.ID)
	} else if !errors.Is(err, os.ErrNotExist) {
		return Entry{}, err
	}
	// Копирование файлов пакета в реестр (только файлы из манифеста).
	if err := os.MkdirAll(target, 0o700); err != nil {
		return Entry{}, err
	}
	for _, f := range m.Files {
		src := filepath.Join(pkgDir, filepath.FromSlash(f.Path))
		dst := filepath.Join(target, filepath.FromSlash(f.Path))
		if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
			return Entry{}, err
		}
		if err := copyFile(src, dst); err != nil {
			return Entry{}, err
		}
	}
	// Манифест + состояние.
	manifestBytes, err := json.Marshal(m)
	if err != nil {
		return Entry{}, err
	}
	if err := os.WriteFile(filepath.Join(target, "manifest.json"), manifestBytes, 0o600); err != nil {
		return Entry{}, err
	}
	if err := s.setState(m.ID, StateInstalled, pkgDir, 1); err != nil {
		return Entry{}, err
	}
	return Entry{Manifest: m, State: StateInstalled, Source: pkgDir, Revision: 1}, nil
}

// validatePackage — чтение и проверка манифеста пакета + digest каждого файла.
func validatePackage(pkgDir string) (mod.Manifest, error) {
	raw, err := os.ReadFile(filepath.Join(pkgDir, "manifest.json"))
	if err != nil {
		return mod.Manifest{}, fmt.Errorf("манифест пакета: %w", err)
	}
	m, err := mod.Parse(raw)
	if err != nil {
		return mod.Manifest{}, err
	}
	for _, f := range m.Files {
		data, err := os.ReadFile(filepath.Join(pkgDir, filepath.FromSlash(f.Path)))
		if err != nil {
			return mod.Manifest{}, fmt.Errorf("файл пакета %q: %w", f.Path, err)
		}
		sum := sha256.Sum256(data)
		if hex.EncodeToString(sum[:]) != f.SHA256 {
			return mod.Manifest{}, fmt.Errorf("файл %q: digest не совпадает с манифестом", f.Path)
		}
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
	if _, err := s.Get(id); err != nil {
		return err
	}
	return os.RemoveAll(s.moduleDir(id))
}

// Enable — включить модуль (state → installed), увеличив ревизию.
func (s *Store) Enable(id string) error {
	e, err := s.Get(id)
	if err != nil {
		return err
	}
	return s.setState(id, StateInstalled, e.Source, e.Revision+1)
}

// Disable — отключить модуль (state → disabled), увеличив ревизию.
func (s *Store) Disable(id string) error {
	e, err := s.Get(id)
	if err != nil {
		return err
	}
	return s.setState(id, StateDisabled, e.Source, e.Revision+1)
}

// Get — запись реестра по ID.
func (s *Store) Get(id string) (Entry, error) {
	target := s.moduleDir(id)
	raw, err := os.ReadFile(filepath.Join(target, "manifest.json"))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return Entry{}, fmt.Errorf("%w: %s", ErrNotFound, id)
		}
		return Entry{}, err
	}
	var m mod.Manifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return Entry{}, fmt.Errorf("манифест %q: %w", id, err)
	}
	state, source, revision, err := s.getState(id)
	if err != nil {
		return Entry{}, err
	}
	return Entry{Manifest: m, State: state, Source: source, Revision: revision}, nil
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
	return filepath.Join(s.moduleDir(id), filepath.FromSlash(e.Manifest.Entry)), nil
}

func (s *Store) getState(id string) (state, source string, revision int, err error) {
	raw, err := os.ReadFile(s.statePath(id))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return StateInstalled, "", 0, nil // без state.json — установлен по умолчанию
		}
		return "", "", 0, err
	}
	var st struct {
		State    string `json:"state"`
		Source   string `json:"source"`
		Revision int    `json:"revision"`
	}
	if err := json.Unmarshal(raw, &st); err != nil {
		return "", "", 0, fmt.Errorf("state %q: %w", id, err)
	}
	if st.State != StateInstalled && st.State != StateDisabled {
		return "", "", 0, fmt.Errorf("state %q: неизвестное состояние %q", id, st.State)
	}
	return st.State, st.Source, st.Revision, nil
}

func (s *Store) setState(id, state, source string, revision int) error {
	raw, err := json.Marshal(struct {
		State    string `json:"state"`
		Source   string `json:"source"`
		Revision int    `json:"revision"`
	}{State: state, Source: source, Revision: revision})
	if err != nil {
		return err
	}
	return os.WriteFile(s.statePath(id), raw, 0o600)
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
		if e.IsDir() {
			ids = append(ids, e.Name())
		}
	}
	sort.Strings(ids)
	return ids, nil
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o700)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}
