// Package install — переключение сборки (карточка I04): журнал фаз
// checked → staged → quiesced → backed_up → switched → verified → committed.
//
// Журнал переживает процесс (файловая запись на каждую фазу); подтверждение
// каждой фазы — файл-подтверждение в каталоге установки. Коммит — точка
// необратимости: только после verified открываются записи и освобождаются
// временные файлы; последний пригодный резерв сохраняется.
package install

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// Phase — фаза установки.
type Phase int

const (
	PhaseNone Phase = iota
	PhaseChecked
	PhaseStaged
	PhaseQuiesced
	PhaseBackedUp
	PhaseSwitched
	PhaseVerified
	PhaseCommitted
)

var phaseNames = map[Phase]string{
	PhaseNone:      "none",
	PhaseChecked:   "checked",
	PhaseStaged:    "staged",
	PhaseQuiesced:  "quiesced",
	PhaseBackedUp:  "backed_up",
	PhaseSwitched:  "switched",
	PhaseVerified:  "verified",
	PhaseCommitted: "committed",
}

func (p Phase) String() string {
	if name, ok := phaseNames[p]; ok {
		return name
	}
	return "unknown"
}

// PhaseFromString — фаза по имени журнала.
func PhaseFromString(name string) (Phase, bool) {
	for phase, n := range phaseNames {
		if n == name && phase != PhaseNone {
			return phase, true
		}
	}
	return PhaseNone, false
}

// Predecessors — допустимые предшественники фазы (карточка I04, шаг 1).
// checked — начало; committed — точка необратимости (дальше не переходим).
func Predecessors(p Phase) []Phase {
	switch p {
	case PhaseChecked:
		return []Phase{PhaseNone}
	case PhaseStaged:
		return []Phase{PhaseChecked}
	case PhaseQuiesced:
		return []Phase{PhaseStaged}
	case PhaseBackedUp:
		return []Phase{PhaseQuiesced}
	case PhaseSwitched:
		return []Phase{PhaseBackedUp}
	case PhaseVerified:
		return []Phase{PhaseSwitched}
	case PhaseCommitted:
		return []Phase{PhaseVerified}
	}
	return nil
}

// ConfirmPath — путь файла-подтверждения фазы в каталоге установки.
func ConfirmPath(dir, installID string, p Phase) string {
	return filepath.Join(dir, installID, p.String()+".confirm")
}

// Record — запись журнала фазы.
type Record struct {
	Phase     Phase  `json:"phase"`
	InstallID string `json:"install_id"`
	Version   string `json:"version"`
	At        int64  `json:"at"`
	Confirm   string `json:"confirm"`
}

// Journal — журнал фаз: запись переживает процесс (каждая фаза — файл).
type Journal struct {
	path string
	mu   sync.Mutex
}

// NewJournal — журнал в каталоге установки (создаёт каталог).
func NewJournal(dir string) (*Journal, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	return &Journal{path: filepath.Join(dir, "journal.jsonl")}, nil
}

// Append — запись фазы в журнал (write+close: переживает процесс).
func (j *Journal) Append(rec Record) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	f, err := os.OpenFile(j.path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	w := bufio.NewWriter(f)
	line, err := json.Marshal(rec)
	if err != nil {
		f.Close()
		return err
	}
	if _, err := w.Write(append(line, '\n')); err != nil {
		f.Close()
		return err
	}
	if err := w.Flush(); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// Read — все записи журнала (детерминированный порядок: фаза, затем файл).
func (j *Journal) Read() ([]Record, error) {
	f, err := os.Open(j.path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	defer f.Close()
	var records []Record
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var rec Record
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			return nil, fmt.Errorf("журнал: битая строка: %w", err)
		}
		records = append(records, rec)
	}
	return records, sc.Err()
}

// Last — последняя запись журнала (текущая фаза установки).
func (j *Journal) Last() (Record, bool) {
	records, err := j.Read()
	if err != nil || len(records) == 0 {
		return Record{}, false
	}
	return records[len(records)-1], true
}

// Transaction — одна установка: фазы с валидацией предшественников,
// действием и компенсацией (карточка I04, шаг 1). Действия и компенсации
// инъектируются вызывающей стороной (файловая система, процессы — за
// границей пакета).
type Transaction struct {
	installID     string
	version       string
	journal       *Journal
	dir           string
	actions       map[Phase]func() error
	compensations map[Phase]func() error
	now           func() int64
	current       Phase
}

// NewTransaction — транзакция установки в каталоге dir.
func NewTransaction(installID, version, dir string, j *Journal) *Transaction {
	return &Transaction{
		installID:     installID,
		version:       version,
		journal:       j,
		dir:           dir,
		actions:       map[Phase]func() error{},
		compensations: map[Phase]func() error{},
		now:           func() int64 { return 0 },
	}
}

// SetAction — действие фазы (инъекция: подготовка, остановка, переключение…).
func (t *Transaction) SetAction(p Phase, fn func() error) { t.actions[p] = fn }

// SetCompensation — компенсация фазы (откат действия).
func (t *Transaction) SetCompensation(p Phase, fn func() error) { t.compensations[p] = fn }

// SetClock — шов времени (тесты).
func (t *Transaction) SetClock(now func() int64) { t.now = now }

// Current — текущая фаза транзакции.
func (t *Transaction) Current() Phase { return t.current }

// Advance — перейти к фазе: валидация предшественника, действие, файл-
// подтверждение, запись журнала. Порядок фаз линеен; прыжок через фазу —
// ошибка.
func (t *Transaction) Advance(to Phase) error {
	allowed := Predecessors(to)
	ok := false
	for _, p := range allowed {
		if p == t.current {
			ok = true
			break
		}
	}
	if !ok {
		return fmt.Errorf("фаза %s: недопустимый переход из %s", to, t.current)
	}
	if fn := t.actions[to]; fn != nil {
		if err := fn(); err != nil {
			return fmt.Errorf("фаза %s: действие: %w", to, err)
		}
	}
	confirm := ConfirmPath(t.dir, t.installID, to)
	if err := os.MkdirAll(filepath.Dir(confirm), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(confirm, []byte(t.version+"\n"), 0o644); err != nil {
		return err
	}
	rec := Record{
		Phase: to, InstallID: t.installID, Version: t.version,
		At: t.now(), Confirm: confirm,
	}
	if err := t.journal.Append(rec); err != nil {
		return err
	}
	t.current = to
	return nil
}

// Compensate — откат текущей фазы (компенсация; журнал не пишется —
// восстановление решает по журналу и файлам, карточка I05).
func (t *Transaction) Compensate() error {
	fn := t.compensations[t.current]
	if fn == nil {
		return nil
	}
	return fn()
}

// Committed — установка завершена (точка необратимости пройдена).
func (t *Transaction) Committed() bool { return t.current == PhaseCommitted }

// PhaseOfConfirm — фаза по файлу-подтверждению (для восстановления).
func PhaseOfConfirm(name string) (Phase, bool) {
	base := strings.TrimSuffix(name, ".confirm")
	return PhaseFromString(base)
}

// SortedPhases — фазы по порядку (для отчётов и сверки).
func SortedPhases() []Phase {
	return []Phase{PhaseChecked, PhaseStaged, PhaseQuiesced, PhaseBackedUp,
		PhaseSwitched, PhaseVerified, PhaseCommitted}
}
