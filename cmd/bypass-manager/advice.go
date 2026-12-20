package main

import (
	"github.com/Blazeeers/bypass-manager/internal/daemon"
	"sync"
	"time"
)

// Passive only: observes completed monitor cycles for manually used nodes.
// No endpoint, credentials, background probing or persistent history.
type sample struct {
	at   time.Time
	cost time.Duration
}
type advice struct {
	mu       sync.Mutex
	allow    map[string]bool
	revision int
	history  map[string][]sample
}

func (a *advice) observe(c daemon.ExecutorCandidate, state string, cost time.Duration, now time.Time) {
	if !a.allow[c.NodeID] {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if c.CatalogRevision < a.revision {
		return
	}
	if a.history == nil || a.revision != c.CatalogRevision {
		a.history = map[string][]sample{}
		a.revision = c.CatalogRevision
	}
	if state != "verified" || cost <= 0 {
		delete(a.history, c.NodeID)
		return
	}
	list := append(a.history[c.NodeID], sample{now, cost})
	if len(list) > 5 {
		list = list[len(list)-5:]
	}
	a.history[c.NodeID] = list
}
func (a *advice) best(rev int, now time.Time) string {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.revision != rev {
		return ""
	}
	id := ""
	var min time.Duration
	for k, list := range a.history {
		var total time.Duration
		var n int
		for _, s := range list {
			if age := now.Sub(s.at); age >= 0 && age <= 5*time.Minute {
				total += s.cost
				n++
			}
		}
		if n < 3 {
			continue
		}
		avg := total / time.Duration(n)
		if id == "" || avg < min || avg == min && k < id {
			id, min = k, avg
		}
	}
	return id
}
func (e *processExecutor) Recommendation(rev int) string { return e.advisor.best(rev, time.Now()) }
