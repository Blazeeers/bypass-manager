package reachability

import (
	"time"

	domain "github.com/Blazeeers/bypass-manager/internal/domain/reachability"
)

// PersistedRecord — запись, подлежащая персистентному кешу. Открытые адреса,
// пароли, PID и пути программ не сериализуются: хранилище само сопоставляет
// ключи с HMAC (internal/storage/reachability_cache.go).
type PersistedRecord struct {
	State         domain.State
	Preferred     domain.Path
	LastConfirmed domain.Path
	LastGood      time.Time
	TTL           time.Duration
}

// SnapshotStore — порт персистентного кеша (внедряется демоном через
// internal/storage). Load отбрасывает битые/будущие/чужие версии записи;
// Save атомарен. Ошибка диска не останавливает ядро (работа в RAM).
type SnapshotStore interface {
	Load() (map[domain.EndpointKey]PersistedRecord, error)
	Save(records map[domain.EndpointKey]PersistedRecord) error
}

// flushInterval — не чаще одного снимка в 60 с при изменениях (план §6).
const flushInterval = 60 * time.Second

// SetStore подключает персистентное хранилище и загружает начальные записи
// (ошибка загрузки — диагностика, работа в RAM). persist=false — не писать;
// прежний кеш удаляется демоном после применения настройки.
func (c *Coordinator) SetStore(store SnapshotStore, persist bool) {
	c.mu.Lock()
	c.store = store
	c.persist = persist
	c.mu.Unlock()
	if store == nil || !persist {
		return
	}
	records, err := store.Load()
	if err != nil || len(records) == 0 {
		return // битый/пустой кеш: чистый старт в RAM
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.clock.Now()
	for key, rec := range records {
		if rec.LastGood.IsZero() || rec.LastGood.After(now) {
			continue // будущая метка недостоверна
		}
		r := c.tracker.Record(key)
		r.State = rec.State
		r.Preferred = rec.Preferred
		r.LastConfirmed = rec.LastConfirmed
		c.touch(key)
	}
	c.dirty = false
}

// snapshotRecords — снимак записей для сохранения (только подтверждённые).
func (c *Coordinator) snapshotRecords() map[domain.EndpointKey]PersistedRecord {
	out := map[domain.EndpointKey]PersistedRecord{}
	for el := c.order.Front(); el != nil; el = el.Next() { // LRU: от свежих к старым
		key := el.Value.(domain.EndpointKey)
		r := c.tracker.Record(key)
		if r.LastConfirmed == "" {
			continue // не подтверждено — не сохраняем
		}
		ttl := c.ttlDirect
		lastGood := r.Direct.LastGood
		if r.LastConfirmed == domain.PathProxy {
			ttl = c.ttlProxy
			lastGood = r.Proxy.LastGood
		}
		out[key] = PersistedRecord{
			State: r.State, Preferred: r.Preferred, LastConfirmed: r.LastConfirmed,
			LastGood: lastGood, TTL: ttl,
		}
	}
	return out
}

// flush сохраняет кеш, если есть изменения и прошёл flushInterval.
func (c *Coordinator) flush() {
	c.writer.Lock()
	defer c.writer.Unlock()
	c.mu.Lock()
	if !c.persist || c.store == nil || !c.dirty {
		c.mu.Unlock()
		return
	}
	if !c.lastFlush.IsZero() && c.clock.Now().Sub(c.lastFlush) < flushInterval {
		c.mu.Unlock()
		return
	}
	records := c.snapshotRecords()
	c.lastFlush = c.clock.Now()
	c.dirty = false
	c.mu.Unlock()
	if err := c.store.Save(records); err != nil {
		c.mu.Lock()
		c.dirty = true
		c.mu.Unlock()
	} // ошибка диска: ядро продолжает в RAM
}

// Coalesce live traffic without disk I/O or periodic polling on idle sessions.
func (c *Coordinator) persistLoop() {
	defer close(c.flushed)
	var timer *time.Timer
	var tick <-chan time.Time
	for {
		select {
		case <-c.stopFlush:
			if timer != nil {
				timer.Stop()
			}
			c.mu.Lock()
			c.lastFlush = time.Time{}
			c.mu.Unlock()
			c.flush()
			return
		case <-c.wakeFlush:
			if tick != nil {
				continue
			}
			c.mu.Lock()
			delay := flushInterval - c.clock.Now().Sub(c.lastFlush)
			c.mu.Unlock()
			if delay > 0 {
				timer = time.NewTimer(delay)
				tick = timer.C
				continue
			}
			c.flush()
		case <-tick:
			tick = nil
			c.flush()
		}
	}
}

// SaveOnStop — дополнительный снимок при штатной остановке в бюджете 1 с
// (план §6). Вызывается из Stop до остановки планировщика.
func (c *Coordinator) SaveOnStop() {
	c.mu.Lock()
	store, persist := c.store, c.persist
	c.mu.Unlock()
	if store == nil || !persist {
		return
	}
	done := make(chan struct{})
	go func() {
		c.mu.Lock()
		c.lastFlush = time.Time{}
		c.mu.Unlock()
		c.flush()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
	}
}

// Restore materializes a hashed entry only after a real request for this key.
func (c *Coordinator) Restore(key domain.EndpointKey, path domain.Path, at time.Time, ttl time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.persist || !path.Valid() || c.index[key] != nil || at.After(c.clock.Now()) || !at.Add(ttl).After(c.clock.Now()) {
		return
	}
	c.touch(key)
	r := c.tracker.Record(key)
	r.Preferred = path
	r.LastConfirmed = path
	ev := &r.Direct
	r.State = domain.StateDirectOK
	if path == domain.PathProxy {
		ev = &r.Proxy
		r.State = domain.StateProxyOK
		r.HoldUntil = at.Add(ttl)
	}
	ev.LastGood = at
	ev.ExpiresAt = at.Add(ttl)
}
