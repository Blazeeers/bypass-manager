package daemon

import (
	"context"
	"fmt"
	"math"
	"os"
	"strings"
	"testing"

	"github.com/Blazeeers/bypass-manager/internal/storage"
	"github.com/Blazeeers/bypass-manager/internal/supervisor"
	"github.com/Blazeeers/bypass-manager/internal/transport"
)

// TestConnectionStatusReconcileOnRestart — F4-06: сохранённый running не
// переживает перезапуск демона (сеанс не восстановим): при старте сбрасывается
// в stopped, ложного running нет.
func TestConnectionStatusReconcileOnRestart(t *testing.T) {
	dir := t.TempDir()
	newSrv := func() *Server {
		s, err := NewServer(dir)
		if err != nil {
			t.Fatal(err)
		}
		s.SetWorkerSpawn(func(ctx context.Context) (supervisor.Handle, error) {
			h := &readyHandle{ready: make(chan struct{}), done: make(chan error, 1)}
			close(h.ready)
			return h, nil
		})
		if err := s.Start(); err != nil {
			t.Fatal(err)
		}
		return s
	}
	s1 := newSrv()
	if _, err := s1.store.Save(func(st *storage.State) { setConnStatus(st, "running") }); err != nil {
		t.Fatal(err)
	}
	s1.Stop()
	s2 := newSrv()
	defer s2.Stop()
	snap, e := s2.dispatch("state.get", nil)
	if e != nil {
		t.Fatal(e)
	}
	data, _ := snap["data"].(map[string]any)
	conn, _ := data["connection"].(map[string]any)
	if conn["status"] != "stopped" {
		t.Errorf("connection.status = %v, хотим stopped (устаревший running сброшен при старте)", conn["status"])
	}
}

// TestConnectionStatusReconcileKeepsStopped — сброс не трогает stopped:
// повторный старт без сеанса не создаёт лишних записей.
func TestConnectionStatusReconcileKeepsStopped(t *testing.T) {
	dir := t.TempDir()
	s, err := NewServer(dir)
	if err != nil {
		t.Fatal(err)
	}
	s.SetWorkerSpawn(func(ctx context.Context) (supervisor.Handle, error) {
		h := &readyHandle{ready: make(chan struct{}), done: make(chan error, 1)}
		close(h.ready)
		return h, nil
	})
	if err := s.Start(); err != nil {
		t.Fatal(err)
	}
	defer s.Stop()
	st, err := s.store.Load()
	if err != nil {
		t.Fatal(err)
	}
	if st.Revision != 0 {
		t.Errorf("ревизия = %d, хотим 0 (сброс не срабатывает без running)", st.Revision)
	}
}

func TestReconcileFailureStopsStartup(t *testing.T) {
	for _, raw := range []string{"{", fmt.Sprintf(`{"revision":%d,"data":{"connection":{"status":"running"}}}`, math.MaxInt)} {
		dir := t.TempDir()
		s, err := NewServer(dir)
		if err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(s.store.Path(), []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
		err = s.Start()
		if err == nil {
			s.Stop()
			t.Fatal("unexpected startup")
		}
		if !strings.Contains(err.Error(), "сверка состояния") || s.supervisor != nil || transport.ReadEndpointFile(dir) != nil {
			t.Fatalf("startup was not stopped before IPC: %v", err)
		}
		lock := transport.NewProfileLock(dir)
		if err := lock.Acquire(); err != nil {
			t.Fatal(err)
		}
		lock.Release()
	}
}
