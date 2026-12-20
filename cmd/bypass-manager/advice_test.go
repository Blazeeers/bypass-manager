package main

import (
	"github.com/Blazeeers/bypass-manager/internal/daemon"
	"testing"
	"time"
)

func TestAdvice(t *testing.T) {
	a := advice{allow: map[string]bool{"a": true, "b": true}}
	now := time.Now()
	for _, id := range []string{"a", "b", "excluded"} {
		for i := 0; i < 8; i++ {
			a.observe(daemon.ExecutorCandidate{NodeID: id, CatalogRevision: 4}, "verified", time.Second, now)
		}
	}
	if len(a.history) != 2 || len(a.history["a"]) != 5 || a.best(4, now) != "a" || a.best(3, now) != "" || a.best(4, now.Add(time.Hour)) != "" {
		t.Fatal(a.history)
	}
	a.observe(daemon.ExecutorCandidate{NodeID: "a", CatalogRevision: 4}, "suspect", time.Second, now)
	if a.best(4, now) != "b" {
		t.Fatal("failed path recommended")
	}
}
