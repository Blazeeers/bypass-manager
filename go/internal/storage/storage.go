// Package storage — централизованное хранение состояния ядра
// (ADR-008): состояние с ревизией, атомарная запись, журнал операций.
package storage

import (
	"bufio"
	"encoding/json"
	"fmt"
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
	var st State
	if err := json.Unmarshal(data, &st); err != nil {
		return nil, fmt.Errorf("битое состояние %s: %w", s.path, err)
	}
	if st.Data == nil {
		st.Data = map[string]any{}
	}
	return &st, nil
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
	if mutate != nil {
		mutate(st)
	}
	st.Revision++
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
	defer f.Close()
	_, err = f.Write(append(data, '\n'))
	return err
}

// ReadLast читает последние n записей журнала (новые в конце файла).
func (j *Journal) ReadLast(n int) ([]map[string]any, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	f, err := os.Open(j.path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	defer f.Close()
	var all []map[string]any
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for sc.Scan() {
		line := sc.Bytes()
		if len(line) == 0 {
			continue
		}
		var entry map[string]any
		if err := json.Unmarshal(line, &entry); err != nil {
			return nil, fmt.Errorf("битая запись журнала: %w", err)
		}
		all = append(all, entry)
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	if len(all) > n {
		all = all[len(all)-n:]
	}
	return all, nil
}
