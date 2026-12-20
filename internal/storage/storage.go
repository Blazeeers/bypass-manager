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
	path     string
	mu       sync.Mutex
	syncFn   func(f *os.File) error      // шов тестов: сбой синхронизации (nil — f.Sync)
	renameFn func(src, dst string) error // шов тестов: сбой замены файла (nil — os.Rename)
}

// NewStore создаёт хранилище в каталоге dir.
func NewStore(dir string) *Store {
	return &Store{path: filepath.Join(dir, "state.json")}
}

// Path — путь файла состояния.
func (s *Store) Path() string { return s.path }

// SetFailureSeams задаёт швы управляемого сбоя точки записи состояния
// (тесты отказов: синхронизация и атомарная замена). nil — штатные
// f.Sync и os.Rename. Вызывается до записи; чтение швов — под той же
// блокировкой, что и запись.
func (s *Store) SetFailureSeams(syncFn func(f *os.File) error, renameFn func(src, dst string) error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.syncFn = syncFn
	s.renameFn = renameFn
}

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
	sync := tmp.Sync
	if s.syncFn != nil {
		sync = func() error { return s.syncFn(tmp) }
	}
	if err := sync(); err != nil {
		tmp.Close()
		return nil, err
	}
	if err := tmp.Close(); err != nil {
		return nil, err
	}
	rename := os.Rename
	if s.renameFn != nil {
		rename = s.renameFn
	}
	if err := rename(tmpName, s.path); err != nil {
		return nil, err
	}
	return st, nil
}

// Journal хранит записи операций в формате JSONL.
type Journal struct {
	path     string
	mu       sync.Mutex
	syncFn   func(f *os.File) error      // шов тестов: сбой синхронизации (nil — f.Sync)
	renameFn func(src, dst string) error // шов тестов: сбой замены файла (nil — os.Rename)
	closeFn  func(f *os.File) error      // шов тестов: сбой закрытия файла (nil — f.Close)
	nowFn    func() time.Time            // шов тестов: фиксированные часы срока хранения (nil — time.Now)
}

// NewJournal создаёт журнал в каталоге dir.
func NewJournal(dir string) *Journal {
	return &Journal{path: filepath.Join(dir, "operations.jsonl")}
}

// Append добавляет запись журнала (JSONL, одна строка). Записям без
// метки времени добавляется ts (unix-наносекунды) — для очистки по сроку
// хранения (Compact). Метка ставится при записи и не мутирует карту
// вызывающей стороны: повторное использование записи не переносит время
// намерения на итог (срок хранения исчисляется от времени записи).
func (j *Journal) Append(entry map[string]any) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	rec := entry
	if _, ok := entry["ts"]; !ok {
		rec = make(map[string]any, len(entry)+1)
		for k, v := range entry {
			rec[k] = v
		}
		rec["ts"] = time.Now().UnixNano()
	}
	data, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(j.path), 0o700); err != nil {
		return err
	}
	// Разделитель строки до новой записи (J02): хвост без завершающего LF
	// не склеивается со следующей записью. Невалидный хвост изолируется с
	// сохранением исходных байтов отдельно; при ошибке запись не
	// подтверждается.
	if err := j.ensureSeparatorLocked(); err != nil {
		return err
	}
	f, err := os.OpenFile(j.path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err = f.Write(append(data, '\n')); err == nil {
		if j.syncFn != nil {
			err = j.syncFn(f)
		} else {
			err = f.Sync()
		}
	}
	// Швы Sync/Close (J01): управляемые отказы точки записи журнала.
	doClose := f.Close
	if j.closeFn != nil {
		doClose = func() error { return j.closeFn(f) }
	}
	closeErr := doClose()
	if err != nil {
		return err
	}
	return closeErr
}

// ensureSeparatorLocked добавляет разделитель строк, если хвост журнала не
// завершается переводом строки (вызывается под j.mu). Обычный случай (хвост
// завершён LF) проверяется за O(1) — чтение последнего байта; полный разбор
// хвоста только когда разделителя нет. Валидный хвост без LF получает
// разделитель; невалидный хвост (обрыв JSON) — исходные байты сохраняются
// отдельно (operations.jsonl.corrupt-*) и хвост изолируется перезаписью.
// Повреждение середины с завершающим LF на Append не-detектируется (это не
// склейка); явный отказ при повреждении даёт путь чтения (scan) — эффекты с
// ненадёжной историей блокируются на чтении.
func (j *Journal) ensureSeparatorLocked() error {
	f, err := os.Open(j.path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	st, err := f.Stat()
	if err != nil {
		f.Close()
		return err
	}
	if st.Size() == 0 {
		f.Close()
		return nil
	}
	// O(1): последний байт. Завершён разделителем — обычный случай.
	last := make([]byte, 1)
	if _, err := f.ReadAt(last, st.Size()-1); err != nil {
		f.Close()
		return err
	}
	if last[0] == '\n' {
		f.Close()
		return nil
	}
	f.Close()
	// Разделителя нет: полный разбор хвоста.
	data, err := os.ReadFile(j.path)
	if err != nil {
		return err
	}
	records, tailIsolated, perr := parseJournal(data)
	if perr != nil {
		// Повреждение середины (хвост без LF): запись не подтверждается.
		return perr
	}
	if tailIsolated {
		// Невалидный хвост: исходные байты сохраняются отдельно до
		// восстановления (изоляция хвоста перезаписью).
		backup := fmt.Sprintf("%s.corrupt-%d", j.path, time.Now().UnixNano())
		if werr := os.WriteFile(backup, data, 0o600); werr != nil {
			return werr
		}
		return j.rewriteLocked(records)
	}
	// Валидный хвост без LF: добавить разделитель.
	af, err := os.OpenFile(j.path, os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	if _, err := af.Write([]byte{'\n'}); err != nil {
		af.Close()
		return err
	}
	if err := af.Sync(); err != nil {
		af.Close()
		return err
	}
	return af.Close()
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

// Compact переписывает журнал, определяя судьбу цепочки по operation_id
// и последней достоверной записи:
//   - реальные pending (итог не зафиксирован), легаси без метки времени и
//     конфликтные цепочки (разные digest для одного ID) сохраняются целиком;
//   - известный финал (completed/failed/conflict) сохраняется до утверждения
//     политики идемпотентности — удаление итога допускало молчаливый повтор
//     старого эффекта;
//   - у намерений (pending) подтверждённых цепочек с истёкшим сроком
//     хранения удаляется намерение, итог остаётся.
//
// Оборванный хвост изолируется при перезаписи; чтение при оборванном хвосте
// и при битой записи в середине даёт явный отказ (эффекты с ненадёжной
// историей блокируются). Замена атомарна (временный файл, синхронизация,
// rename): при сбое исходник сохраняется, журнал остаётся прежним и
// читаемым. Возвращает число удалённых записей.
func (j *Journal) Compact(retention time.Duration) (int, error) {
	data, err := os.ReadFile(j.path)
	if err != nil {
		if os.IsNotExist(err) {
			return 0, nil
		}
		return 0, err
	}
	records, tailIsolated, err := parseJournal(data)
	if err != nil {
		return 0, err
	}
	now := time.Now().UnixNano()
	if j.nowFn != nil {
		now = j.nowFn().UnixNano()
	}
	type chain struct {
		idx     []int
		digests map[string]bool
	}
	chains := map[string]*chain{}
	var order []string
	for i, rec := range records {
		id, _ := rec["operation_id"].(string)
		c, ok := chains[id]
		if !ok {
			c = &chain{digests: map[string]bool{}}
			chains[id] = c
			order = append(order, id)
		}
		c.idx = append(c.idx, i)
		if d, _ := rec["digest"].(string); d != "" {
			c.digests[d] = true
		}
	}
	drop := map[int]bool{}
	removed := 0
	for _, id := range order {
		c := chains[id]
		last := records[c.idx[len(c.idx)-1]]
		lastStatus, _ := last["status"].(string)
		decided := lastStatus == "completed" || lastStatus == "failed" || lastStatus == "conflict"
		legacy := false
		for _, i := range c.idx {
			if records[i]["ts"] == nil {
				legacy = true
			}
		}
		// Реальный pending, легаси и конфликт digest — сохраняются целиком.
		if !decided || legacy || len(c.digests) > 1 {
			continue
		}
		// Подтверждённая цепочка: финал сохраняется всегда; намерение
		// удаляется только по истечении срока хранения (от времени записи
		// финала — точка отсчёта зафиксирована).
		var ts int64
		switch v := last["ts"].(type) {
		case float64:
			ts = int64(v)
		case json.Number:
			ts, _ = v.Int64()
		}
		if now-ts <= int64(retention) {
			continue
		}
		for _, i := range c.idx {
			if st, _ := records[i]["status"].(string); st == "pending" {
				drop[i] = true
				removed++
			}
		}
	}
	if removed == 0 && !tailIsolated {
		return 0, nil
	}
	var kept []map[string]any
	for i, rec := range records {
		if drop[i] {
			continue
		}
		kept = append(kept, rec)
	}
	if err := j.rewriteLocked(kept); err != nil {
		return 0, err
	}
	return removed, nil
}

// rewriteLocked атомарно перезаписывает журнал (временный файл,
// синхронизация, rename): при сбое исходник сохраняется и журнал остаётся
// прежним и читаемым. Вызывается под j.mu.
func (j *Journal) rewriteLocked(records []map[string]any) error {
	var buf []byte
	for _, rec := range records {
		line, err := json.Marshal(rec)
		if err != nil {
			return err
		}
		buf = append(buf, line...)
		buf = append(buf, '\n')
	}
	tmp, err := os.CreateTemp(filepath.Dir(j.path), "operations.jsonl.tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := tmp.Write(buf); err != nil {
		tmp.Close()
		return err
	}
	sync := tmp.Sync
	if j.syncFn != nil {
		sync = func() error { return j.syncFn(tmp) }
	}
	if err := sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	rename := os.Rename
	if j.renameFn != nil {
		rename = j.renameFn
	}
	return rename(tmpName, j.path)
}

// parseJournal разбирает JSONL целиком для перезаписи (Compact): оборванный
// хвост (последняя неполная строка без завершающего перевода строки)
// изолируется, битая запись в середине — ошибка. Путь чтения (scan) хвост
// не изолирует: при оборванном хвосте чтение даёт явный отказ.
func parseJournal(data []byte) ([]map[string]any, bool, error) {
	lines := bytes.Split(data, []byte{'\n'})
	truncated := len(data) > 0 && data[len(data)-1] != '\n'
	var records []map[string]any
	tailIsolated := false
	for i, line := range lines {
		if len(line) == 0 {
			continue
		}
		var entry map[string]any
		if err := json.Unmarshal(line, &entry); err != nil {
			if truncated && i == len(lines)-1 {
				tailIsolated = true // оборванный хвост изолирован при перезаписи
				continue
			}
			return nil, false, fmt.Errorf("битая запись журнала: %w", err)
		}
		records = append(records, entry)
	}
	return records, tailIsolated, nil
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
