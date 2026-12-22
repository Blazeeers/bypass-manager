package main

import "time"

// networkEventCoalescer — объединение серии уведомлений о смене сети в один
// пересмотр (§5): пересмотр наступает один раз после тихого окна quiet от
// последнего уведомления, но не позже max от первого. Чистая логика без
// таймеров — проверяется детерминированно (netrecover_test.go).
type networkEventCoalescer struct {
	quiet, max  time.Duration
	first, last time.Time
	armed       bool
}

// notify регистрирует уведомление в момент now и возвращает момент, когда
// пересмотр станет должен.
func (c *networkEventCoalescer) notify(now time.Time) time.Time {
	if !c.armed {
		c.first, c.armed = now, true
	}
	c.last = now
	return c.deadline()
}

func (c *networkEventCoalescer) deadline() time.Time {
	d := c.last.Add(c.quiet)
	if m := c.first.Add(c.max); m.Before(d) {
		d = m
	}
	return d
}

func (c *networkEventCoalescer) due(now time.Time) bool {
	return c.armed && !now.Before(c.deadline())
}

func (c *networkEventCoalescer) reset() { c.armed = false }
