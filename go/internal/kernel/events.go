package kernel

import (
	"sync"
	"time"

	"github.com/Blazeeers/bypass-manager/go/internal/protocol"
)

// Event — событие шины (зеркало semantics Python-демона: seq, тип, данные).
type Event struct {
	Seq  int64
	Type string
	Data any
	Time time.Time
}

// Subscription — подписка на события.
type Subscription struct {
	id       uint64
	ch       chan Event
	overflow chan struct{}
}

// Events — канал событий подписки.
func (s *Subscription) Events() <-chan Event { return s.ch }

// Resynced — подписка переполнена и требует переподписки с after_seq
// (Python-эталон: переполнение очереди → RESYNC_REQUIRED).
func (s *Subscription) Resynced() bool {
	select {
	case <-s.overflow:
		return true
	default:
		return false
	}
}

// ErrResync — запрошенный after_seq уже вне буфера событий.
var ErrResync = &ResyncError{}

// ResyncError — ошибка переподписки.
type ResyncError struct{}

func (e *ResyncError) Error() string { return "требуется переподписка (resync)" }

// Bus — шина событий ядра: общий буфер (ring) + подписчики.
type Bus struct {
	mu      sync.Mutex
	events  []Event
	nextSeq int64
	subs    map[uint64]*Subscription
	nextID  uint64
	limit   int
}

// NewBus создаёт шину с буфером на protocol.MaxEventBuffer событий.
func NewBus() *Bus {
	return &Bus{
		subs:  map[uint64]*Subscription{},
		limit: protocol.MaxEventBuffer,
	}
}

// Publish добавляет событие в буфер и рассылает подписчикам.
// Переполнение очереди подписчика помечает её resynced (без блокировки).
func (b *Bus) Publish(evType string, data any) Event {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.nextSeq++
	ev := Event{Seq: b.nextSeq, Type: evType, Data: data, Time: time.Now()}
	b.events = append(b.events, ev)
	if len(b.events) > b.limit {
		b.events = b.events[len(b.events)-b.limit:]
	}
	for _, sub := range b.subs {
		if sub.Resynced() {
			continue
		}
		select {
		case sub.ch <- ev:
		default:
			close(sub.overflow)
		}
	}
	return ev
}

// Subscribe создаёт подписку; afterSeq — номер события, после которого
// нужны новые. Если after_seq уже вне буфера — ErrResync.
func (b *Bus) Subscribe(afterSeq int64, queue int) (*Subscription, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if queue <= 0 {
		queue = protocol.MaxEventQueue
	}
	if len(b.events) > 0 {
		oldest := b.events[0].Seq
		if afterSeq < oldest-1 {
			return nil, ErrResync
		}
	}
	if afterSeq < 0 || afterSeq > b.nextSeq || b.nextSeq-afterSeq > int64(queue) {
		return nil, ErrResync
	}
	b.nextID++
	sub := &Subscription{overflow: make(chan struct{}), id: b.nextID, ch: make(chan Event, queue)}
	b.subs[sub.id] = sub
	// История с after_seq (исключая его) — сразу в подписку.
	for _, ev := range b.events {
		if ev.Seq > afterSeq {
			sub.ch <- ev
		}
	}
	return sub, nil
}

// Unsubscribe снимает подписку.
func (b *Bus) Unsubscribe(sub *Subscription) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if s, ok := b.subs[sub.id]; ok && s == sub {
		delete(b.subs, sub.id)
		close(sub.ch)
	}
}

// OldestSeq — номер самого старого события в буфере (0 — буфер пуст).
func (b *Bus) OldestSeq() int64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.events) == 0 {
		return 0
	}
	return b.events[0].Seq
}

// Overflow закрывается при потере события у медленного клиента.
func (s *Subscription) Overflow() <-chan struct{} { return s.overflow }

// LatestSeq возвращает позицию для возобновления после чтения снимка.
func (b *Bus) LatestSeq() int64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.nextSeq
}
