// Package storage — централизованное хранение состояния ядра
// (ADR-008): состояние с ревизией, атомарная запись, журнал операций.
package storage

import (
	"bufio"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sync"
)

// State — состояние профиля: ревизия + данные.
type State struct {
	Revision int            `json:"revision"`
	Data     map[string]any `json:"data"`
}

// Store — хранилище состояния (один файл state.json).
type Store struct {
	path string
	mu   sync.Mutex
}

// NewStore создаёт хранилище в каталоге dir.
func NewStore(dir string) *Store {
	return &Store{path: filepath.Join(dir, "state.json")}
}

// Path — путь файла состояния.
func (s *Store) Path() string { return s.path }

// Load читает состояние; отсутствующий файл — нулевое состояние
// (ревизия 0, пустые данные).
func (s *Store) Load() (*State, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.loadLocked()
}

func (s *Store) loadLocked() (*State, error) {
	data, err := os.ReadFile(s.path)
	if err != nil {
		if os.IsNotExist(err) {
			return &State{Revision: 0, Data: map[string]any{}}, nil
		}
		return nil, err
	}
	var st struct {
		Revision *int           `json:"revision"`
		Data     map[string]any `json:"data"`
	}
	if err := json.Unmarshal(data, &st); err != nil {
		return nil, fmt.Errorf("битое состояние %s: %w", s.path, err)
	}
	if st.Revision == nil || *st.Revision < 0 || st.Data == nil {
		return nil, fmt.Errorf("повреждены поля revision или data в %s", s.path)
	}
	return &State{Revision: *st.Revision, Data: st.Data}, nil
}

// Save атомарно записывает состояние с увеличенной ревизией
// (временный файл + замена, как endpoint.json Python-эталона).
// Возвращает новое состояние.
func (s *Store) Save(mutate func(st *State)) (*State, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, err := s.loadLocked()
	if err != nil {
		return nil, err
	}
	if st.Revision == math.MaxInt {
		return nil, fmt.Errorf("исчерпаны ревизии состояния")
	}
	next := st.Revision + 1
	if mutate != nil {
		mutate(st)
	}
	if st.Data == nil {
		return nil, fmt.Errorf("пустой объект данных состояния")
	}
	st.Revision = next
	data, err := json.Marshal(st)
	if err != nil {
		return nil, err
	}
	dir := filepath.Dir(s.path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	tmp, err := os.CreateTemp(dir, "state.json.tmp-*")
	if err != nil {
		return nil, err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return nil, err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return nil, err
	}
	if err := tmp.Close(); err != nil {
		return nil, err
	}
	if err := os.Rename(tmpName, s.path); err != nil {
		return nil, err
	}
	return st, nil
}

// Journal — журнал операций (JSONL, append-only): зеркало daemon/journal.py
// Python-эталона в минимальном виде.
type Journal struct {
	path string
	mu   sync.Mutex
}

// NewJournal создаёт журнал в каталоге dir.
func NewJournal(dir string) *Journal {
	return &Journal{path: filepath.Join(dir, "operations.jsonl")}
}

// Append добавляет запись журнала (JSONL, одна строка).
func (j *Journal) Append(entry map[string]any) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	data, err := json.Marshal(entry)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(j.path), 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(j.path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err = f.Write(append(data, '\n')); err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	return closeErr
}

// ReadLast читает последние n записей журнала (новые в конце файла).
func (j *Journal) ReadLast(n int) ([]map[string]any, error) {
	if n <= 0 {
		return nil, nil
	}
	var all []map[string]any
	err := j.scan(func(entry map[string]any) { all = append(all, entry) })
	if err != nil {
		return nil, err
	}
	if len(all) > n {
		all = all[len(all)-n:]
	}
	return all, nil
}

// FindOperation возвращает последнюю запись без накопления журнала в памяти.
func (j *Journal) FindOperation(id string) (map[string]any, error) {
	var found map[string]any
	err := j.scan(func(entry map[string]any) {
		if entry["operation_id"] == id {
			found = entry
		}
	})
	return found, err
}
func (j *Journal) scan(visit func(map[string]any)) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	f, err := os.Open(j.path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	defer f.Close()

	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for sc.Scan() {
		line := sc.Bytes()
		if len(line) == 0 {
			continue
		}
		var entry map[string]any
		if err := json.Unmarshal(line, &entry); err != nil {
			return fmt.Errorf("битая запись журнала: %w", err)
		}
		visit(entry)
	}
	if err := sc.Err(); err != nil {
		return err
	}
	return nil
}
