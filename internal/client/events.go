package client

import (
	"encoding/json"
	"fmt"
	"sync"

	"github.com/Blazeeers/bypass-manager/internal/protocol"
)

// EventStream получает события через отдельное соединение с
// channel=events. Сначала выполняются рукопожатие, events.subscribe, затем горутина чтения
// доставляет нотификации {"method":"event"} в канал Events.
//
// Соединение событий раздельно от командного: Call однопоточен и держит
// соединение под запрос/ответ; стрим событий — отдельный поток чтения.
type EventStream struct {
	client    *Client
	events    chan map[string]any
	done      chan struct{}
	closeOnce sync.Once
}

// DialEvents соединяется с демоном на канале событий и подписывается
// (afterSeq — номер события, после которого нужны новые; 0 — всё из буфера).
func DialEvents(dataDir string, afterSeq int64) (*EventStream, error) {
	return ResumeEvents(dataDir, "", afterSeq)
}

// ResumeEvents возобновляет поток только для сохранённого instance_id.
// Пустой идентификатор означает подписку на текущий запуск.
func ResumeEvents(dataDir, instanceID string, afterSeq int64) (*EventStream, error) {
	return subscribe(dataDir, instanceID, afterSeq, false)
}

// ResumeStats uses a separate cursor. Zero starts with the next measurement.
func ResumeStats(dataDir, instanceID string, afterSeq int64) (*EventStream, error) {
	return subscribe(dataDir, instanceID, afterSeq, true)
}
func subscribe(dataDir, instanceID string, afterSeq int64, stats bool) (*EventStream, error) {
	c, err := Dial(dataDir)
	if err != nil {
		return nil, err
	}
	token := c.Token(dataDir)
	hello, perr := c.Hello("bypass-events", "1.0", protocol.ChannelEvents, token)
	if perr != nil {
		c.Close()
		return nil, fmt.Errorf("hello (событийный канал): %w", perr)
	}
	if instanceID == "" {
		instanceID, _ = hello["instance_id"].(string)
	}
	params := map[string]any{"instance_id": instanceID, "after_seq": afterSeq}
	if stats {
		params["stats"] = true
	}
	if _, perr := c.Call("events.subscribe", params); perr != nil {
		c.Close()
		return nil, fmt.Errorf("events.subscribe: %w", perr)
	}
	es := &EventStream{
		client: c,
		events: make(chan map[string]any, protocol.MaxEventQueue),
		done:   make(chan struct{}),
	}
	go es.readLoop()
	return es, nil
}

// readLoop — читатель кадров соединения: нотификации method=event —
// в канал; прочие кадры (ответ на subscribe уже получен) игнорируются.
func (es *EventStream) readLoop() {
	defer es.Close()
	defer close(es.events)
	buf := make([]byte, 4096)
	for {
		select {
		case <-es.done:
			return
		default:
		}
		messages := es.client.pending
		es.client.pending = nil
		if len(messages) == 0 {
			n, err := es.client.conn.Read(buf)
			if n == 0 && err != nil {
				return
			}
			messages = es.client.reader.Feed(buf[:n])
			if es.client.reader.Overflowed() {
				return
			}
		}
		for _, msg := range messages {
			var decoded map[string]any
			if err := json.Unmarshal(msg, &decoded); err != nil {
				continue
			}
			method, _ := decoded["method"].(string)
			if method != "event" {
				continue
			}
			params, _ := decoded["params"].(map[string]any)
			if params == nil {
				params = map[string]any{}
			}
			select {
			case es.events <- params:
			case <-es.done:
				return
			}
		}
	}
}

// Events — канал событий (закрывается при Close или обрыве соединения).
func (es *EventStream) Events() <-chan map[string]any { return es.events }

// Done — канал завершения читателя.
func (es *EventStream) Done() <-chan struct{} { return es.done }

// Close закрывает соединение событийный поток.
func (es *EventStream) Close() error {
	var err error
	es.closeOnce.Do(func() { close(es.done); err = es.client.Close() })
	return err
}
