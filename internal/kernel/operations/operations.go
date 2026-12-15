// Package operations — журнал операций ядра: optimistic concurrency,
// идемпотентные ключи мутаций и outbox событий (карточка D03, GO-PLAN §3.2).
//
// Чистая логика в памяти; персистентность (журнал на диск, восстановление
// после аварии) — интеграция со storage (D02/D08). Секреты в ключ и отпечаток
// не попадают: отпечаток нормализованных параметров готовит вызывающая
// сторона (маскирование — B04).
package operations

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"sync"
)

// Key — идентичность операции: область владельца, вид команды, целевое
// поколение. Отпечаток параметров — отдельное поле записи (тот же ключ с
// иными параметрами даёт конфликт).
type Key struct {
	OwnerScope       string
	CommandType      string
	TargetGeneration int64
}

// String — человекочитаемый ключ.
func (k Key) String() string {
	return fmt.Sprintf("%s/%s/gen%d", k.OwnerScope, k.CommandType, k.TargetGeneration)
}

// Status — статус записи операции.
type Status int

const (
	StatusPending Status = iota
	StatusApplied
	StatusConflict
	StatusReconciling // результат неизвестен — требует сверки, не повторять вслепую
)

// String — имя статуса (совпадает со строками журнала recovery.OpRecord).
func (s Status) String() string {
	switch s {
	case StatusPending:
		return "pending"
	case StatusApplied:
		return "applied"
	case StatusConflict:
		return "conflict"
	case StatusReconciling:
		return "reconciling"
	}
	return "unknown"
}

// Record — запись журнала операций.
type Record struct {
	Key          Key
	ParamsDigest string
	Status       Status
	Result       map[string]any
	Revision     int64
}

// OutboxEvent — событие для доставки (монотонная ревизия, D07).
type OutboxEvent struct {
	Revision int64
	Type     string
	Key      Key
}

// Fingerprint — отпечаток нормализованных параметров (детерминированный,
// без открытых секретов: вызывающая сторона передаёт уже нормализованные
// данные; здесь — sha256 по каноническому JSON).
func Fingerprint(params map[string]any) string {
	canonical := canonicalJSON(params)
	sum := sha256.Sum256([]byte(canonical))
	return hex.EncodeToString(sum[:])
}

// canonicalJSON — детерминированный JSON: ключи отсортированы (порядок
// в marshal не гарантирован, поэтому пересобираем вручную).
func canonicalJSON(v map[string]any) string {
	keys := make([]string, 0, len(v))
	for k := range v {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var buf []byte
	buf = append(buf, '{')
	for i, k := range keys {
		if i > 0 {
			buf = append(buf, ',')
		}
		kb, _ := json.Marshal(k)
		buf = append(buf, kb...)
		buf = append(buf, ':')
		vb, _ := json.Marshal(v[k])
		buf = append(buf, vb...)
	}
	buf = append(buf, '}')
	return string(buf)
}

// Journal — журнал операций: один писатель, optimistic concurrency по
// ревизии, идемпотентность по ключу, outbox с монотонной ревизией.
type Journal struct {
	mu       sync.Mutex
	byKey    map[string]*Record
	revision int64
	outbox   []OutboxEvent
}

// NewJournal создаёт пустой журнал (ревизия 0).
func NewJournal() *Journal {
	return &Journal{byKey: map[string]*Record{}}
}

// Revision — текущая монотонная ревизия.
func (j *Journal) Revision() int64 {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.revision
}

// ErrConflict — ключ с иными параметрами при существующей операции.
var ErrConflict = fmt.Errorf("операции: конфликт ключа")

// ErrStaleRevision — ожидаемая ревизия не совпала.
var ErrStaleRevision = fmt.Errorf("операции: устаревшая ревизия")

// Apply идемпотентно применяет операцию:
//   - тот же ключ, статус Applied → возврат существующей записи без повторного
//     эффекта (повтор завершённой операции возвращает историю);
//   - тот же ключ с иным отпечатком параметров → ErrConflict;
//   - статус Reconciling (результат неизвестен) → ErrConflict, не повторять
//     эффект вслепую;
//   - ожидаемая ревизия не совпала с текущей → ErrStaleRevision;
//   - иначе: эффект выполняется один раз, запись Applied, ревизия +1, outbox.
func (j *Journal) Apply(key Key, paramsDigest string, expectedRevision int64, effect func() (map[string]any, error)) (Record, error) {
	j.mu.Lock()
	defer j.mu.Unlock()

	k := key.String()
	if existing, ok := j.byKey[k]; ok {
		if existing.ParamsDigest != paramsDigest {
			return *existing, ErrConflict // тот же ключ, иные параметры
		}
		if existing.Status == StatusApplied {
			return *existing, nil // повтор завершённой операции — без эффекта
		}
		return *existing, ErrConflict // Pending/Reconciling — требует сверки
	}
	if expectedRevision != j.revision {
		return Record{}, ErrStaleRevision
	}

	rec := &Record{Key: key, ParamsDigest: paramsDigest, Status: StatusPending, Revision: j.revision + 1}
	j.byKey[k] = rec
	result, err := effect()
	if err != nil {
		rec.Status = StatusReconciling
		return *rec, err
	}
	rec.Status = StatusApplied
	rec.Result = result
	j.revision = rec.Revision
	j.outbox = append(j.outbox, OutboxEvent{Revision: j.revision, Type: key.CommandType, Key: key})
	out := *rec
	return out, nil
}

// Outbox — события для доставки с монотонной ревизией (копия срезом).
func (j *Journal) Outbox() []OutboxEvent {
	j.mu.Lock()
	defer j.mu.Unlock()
	out := make([]OutboxEvent, len(j.outbox))
	copy(out, j.outbox)
	return out
}

// Get — запись операции по ключу (nil, если нет).
func (j *Journal) Get(key Key) (Record, bool) {
	j.mu.Lock()
	defer j.mu.Unlock()
	rec, ok := j.byKey[key.String()]
	if !ok {
		return Record{}, false
	}
	return *rec, true
}
