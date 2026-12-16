// Package storage — централизованное хранение состояния ядра
// (ADR-008): состояние с ревизией, атомарная запись, журнал операций.
package storage

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sync"
	"time"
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
// (временный файл, синхронизация и замена).
// Возвращает новое состояние.
func (s *Store) Save(mutate func(st *State)) (*State, error) {
	return s.Update(func(st *State) (bool, error) {
		if st.Revision == math.MaxInt {
			return false, fmt.Errorf("исчерпаны ревизии состояния")
		}
		if mutate != nil {
			mutate(st)
		}
		return true, nil
	})
}

// Update keeps validation, preparation and publication under the same store lock.
// Returning false leaves the file unchanged. The callback must not re-enter Store.
func (s *Store) Update(prepare func(*State) (bool, error)) (*State, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, err := s.loadLocked()
	if err != nil {
		return nil, err
	}
	revision := st.Revision
	write, err := prepare(st)
	if err != nil {
		return nil, err
	}
	if !write {
		return st, nil
	}
	if revision == math.MaxInt {
		return nil, fmt.Errorf("исчерпаны ревизии состояния")
	}
	next := revision + 1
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

// Journal хранит записи операций в формате JSONL.
type Journal struct {
	path string
	mu   sync.Mutex
}

// NewJournal создаёт журнал в каталоге dir.
func NewJournal(dir string) *Journal {
	return &Journal{path: filepath.Join(dir, "operations.jsonl")}
}

// Append добавляет запись журнала (JSONL, одна строка). Записям без
// метки времени добавляется ts (unix-наносекунды) — для очистки по сроку
// хранения (Compact).
func (j *Journal) Append(entry map[string]any) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	if _, ok := entry["ts"]; !ok {
		entry["ts"] = time.Now().UnixNano()
	}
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

// Compact переписывает журнал, оставляя записи в пределах срока хранения
// (retention), намерения без итога (status=pending — активные операции не
// удаляются) и записи без метки времени (легаси — срок не оценить).
// Замена атомарна (временный файл, синхронизация, rename): при сбое журнал
// остаётся прежним. Битая запись — ошибка без перезаписи. Возвращает число
// удалённых записей. Вызывается под блокировкой журнала.
func (j *Journal) Compact(retention time.Duration) (int, error) {
	data, err := os.ReadFile(j.path)
	if err != nil {
		if os.IsNotExist(err) {
			return 0, nil
		}
		return 0, err
	}
	now := time.Now().UnixNano()
	var buf []byte
	removed := 0
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(make([]byte, 64*1024), 1024*1024)
	for sc.Scan() {
		line := sc.Bytes()
		if len(line) == 0 {
			continue
		}
		var entry map[string]any
		if err := json.Unmarshal(line, &entry); err != nil {
			return 0, fmt.Errorf("битая запись журнала: %w", err)
		}
		// Метка времени: json.Unmarshal без UseNumber даёт float64;
		// точность до наносекунд не критична для срока в сутки.
		if entry["status"] != "pending" {
			var n int64
			switch v := entry["ts"].(type) {
			case float64:
				n = int64(v)
			case json.Number:
				n, _ = v.Int64()
			default:
				n = 0 // нет метки — легаси, не удаляем
			}
			if entry["ts"] != nil && now-n > int64(retention) {
				removed++
				continue
			}
		}
		buf = append(buf, line...)
		buf = append(buf, '\n')
	}
	if err := sc.Err(); err != nil {
		return 0, err
	}
	if removed == 0 {
		return 0, nil
	}
	tmp, err := os.CreateTemp(filepath.Dir(j.path), "operations.jsonl.tmp-*")
	if err != nil {
		return 0, err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := tmp.Write(buf); err != nil {
		tmp.Close()
		return 0, err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return 0, err
	}
	if err := tmp.Close(); err != nil {
		return 0, err
	}
	if err := os.Rename(tmpName, j.path); err != nil {
		return 0, err
	}
	return removed, nil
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
