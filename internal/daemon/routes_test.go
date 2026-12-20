package daemon

import (
	"context"
	"encoding/json"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/domain/routing"
	"github.com/Blazeeers/bypass-manager/internal/protocol"
)

// fakeDomainProber — фейковая проба доменов: результаты инъектируемы.
type fakeDomainProber struct {
	mu     sync.Mutex
	calls  int
	direct map[string]bool
	proxy  map[string]bool
}

func (f *fakeDomainProber) Check(ctx context.Context, domain, proxyAddr string, viaProxy bool, timeout time.Duration) (bool, string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	if viaProxy {
		return f.proxy[domain], ""
	}
	return f.direct[domain], ""
}

func (f *fakeDomainProber) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

// restartCounter — шов reconfigure со счётчиком.
func restartCounter() (func(map[string]any) (map[string]any, *protocol.Error), *atomic.Int32) {
	var n atomic.Int32
	return func(map[string]any) (map[string]any, *protocol.Error) {
		n.Add(1)
		return map[string]any{"ok": true}, nil
	}, &n
}

func auditDomains() int {
	return len(routing.DefaultAuditDomains())
}

// TestRoutesListShape — пустой сервер: форма routes.list.
func TestRoutesListShape(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	out, e := s.dispatch("routes.list", map[string]any{})
	if e != nil {
		t.Fatal(e)
	}
	if out["last_audit_ms"] != int64(0) {
		t.Errorf("last_audit_ms = %v", out["last_audit_ms"])
	}
	if out["snapshots"] != 0 {
		t.Errorf("snapshots = %v", out["snapshots"])
	}
	if overrides, ok := out["overrides"].([]map[string]any); !ok || len(overrides) != 0 {
		t.Errorf("overrides = %v", out["overrides"])
	}
}

// TestRoutesAuditDryRun — dry_run: пробы выполнены, слои/снимки не
// записаны.
func TestRoutesAuditDryRun(t *testing.T) {
	s, _, _ := routingTestServer(t)
	prober := &fakeDomainProber{direct: map[string]bool{"github.com": true}, proxy: map[string]bool{"instagram.com": true}}
	s.SetDomainProber(prober)
	out, e := s.dispatch("routes.audit", map[string]any{"operation_id": "op-routes-dry", "dry_run": true})
	if e != nil {
		t.Fatal(e)
	}
	if out["state"] != "queued" {
		t.Fatalf("routes.audit = %v", out)
	}
	waitFor(t, func() bool { return prober.count() == 2*auditDomains() })
	if len(s.loadLayers().Audit) != 0 {
		t.Errorf("dry_run записал слои: %v", s.loadLayers().Audit)
	}
	if len(s.loadSnapshots()) != 0 {
		t.Errorf("dry_run записал снимки")
	}
}

// TestRoutesAuditWrites — аудит пишет direct/proxy записи, reconfigure
// вызван, снимок создан.
func TestRoutesAuditWrites(t *testing.T) {
	s, _, _ := routingTestServer(t)
	prober := &fakeDomainProber{direct: map[string]bool{"github.com": true}, proxy: map[string]bool{"instagram.com": true}}
	s.SetDomainProber(prober)
	restarts, n := restartCounter()
	s.routingRestartFn = restarts
	if _, e := s.dispatch("routes.audit", map[string]any{"operation_id": "op-routes-1"}); e != nil {
		t.Fatal(e)
	}
	waitFor(t, func() bool { return n.Load() == 1 })
	layers := s.loadLayers()
	byDomain := map[string]routing.Path{}
	for _, o := range layers.Audit {
		byDomain[o.Domain] = o.Path
	}
	if byDomain["github.com"] != routing.PathDirect {
		t.Errorf("github = %v, хотим direct", byDomain["github.com"])
	}
	if byDomain["instagram.com"] != routing.PathProxy {
		t.Errorf("instagram = %v, хотим proxy", byDomain["instagram.com"])
	}
	if len(s.loadSnapshots()) != 1 {
		t.Errorf("снимков = %d, хотим 1", len(s.loadSnapshots()))
	}
	if s.lastAuditMS() == 0 {
		t.Error("last_audit_ms не записан")
	}
}

// TestRoutesUserStronger — user-маршрут сильнее аудита.
func TestRoutesUserStronger(t *testing.T) {
	s, _, _ := routingTestServer(t)
	st, err := s.store.Load()
	if err != nil {
		t.Fatal(err)
	}
	if _, e := s.dispatch("settings.patch", map[string]any{
		"operation_id":        "op-routes-user",
		"patch":               map[string]any{"xray_routes": map[string]any{"github.com": "proxy"}},
		"expected_config_rev": json.Number(strconv.Itoa(st.Revision)),
	}); e != nil {
		t.Fatal(e)
	}
	prober := &fakeDomainProber{direct: map[string]bool{"github.com": true}}
	s.SetDomainProber(prober)
	restarts, n := restartCounter()
	s.routingRestartFn = restarts
	if _, e := s.dispatch("routes.audit", map[string]any{"operation_id": "op-routes-2"}); e != nil {
		t.Fatal(e)
	}
	waitFor(t, func() bool { return s.lastAuditMS() != 0 })
	if n.Load() != 0 {
		t.Fatal("перезапуск без изменений")
	}
	for _, o := range s.loadLayers().Audit {
		if o.Domain == "github.com" {
			t.Errorf("audit перезаписал user-домен: %v", o)
		}
	}
}

// TestRoutesModeAllNoDirect — mode=all: direct-записи не пишутся.
func TestRoutesModeAllNoDirect(t *testing.T) {
	s, _, _ := routingTestServer(t)
	st, err := s.store.Load()
	if err != nil {
		t.Fatal(err)
	}
	if _, e := s.dispatch("settings.patch", map[string]any{
		"operation_id":        "op-routes-all",
		"patch":               map[string]any{"routing_mode": "all"},
		"expected_config_rev": json.Number(strconv.Itoa(st.Revision)),
	}); e != nil {
		t.Fatal(e)
	}
	prober := &fakeDomainProber{direct: map[string]bool{"github.com": true}}
	s.SetDomainProber(prober)
	restarts, n := restartCounter()
	s.routingRestartFn = restarts
	if _, e := s.dispatch("routes.audit", map[string]any{"operation_id": "op-routes-3"}); e != nil {
		t.Fatal(e)
	}
	waitFor(t, func() bool { return s.lastAuditMS() != 0 })
	if n.Load() != 0 {
		t.Fatal("перезапуск без изменений")
	}
	for _, o := range s.loadLayers().Audit {
		if o.Path == routing.PathDirect {
			t.Errorf("mode=all: direct-запись %v", o)
		}
	}
}

// TestRoutesRollback — откат возвращает слои и удаляет снимок.
func TestRoutesRollback(t *testing.T) {
	s, _, _ := routingTestServer(t)
	prober := &fakeDomainProber{direct: map[string]bool{"github.com": true}}
	s.SetDomainProber(prober)
	restarts, n := restartCounter()
	s.routingRestartFn = restarts
	if _, e := s.dispatch("routes.audit", map[string]any{"operation_id": "op-routes-4"}); e != nil {
		t.Fatal(e)
	}
	waitFor(t, func() bool { return n.Load() == 1 })
	if _, e := s.dispatch("routes.rollback", map[string]any{"operation_id": "op-routes-rb"}); e != nil {
		t.Fatal(e)
	}
	if len(s.loadLayers().Audit) != 0 {
		t.Errorf("слои не откачены: %v", s.loadLayers().Audit)
	}
	if len(s.loadSnapshots()) != 0 {
		t.Error("снимок не удалён")
	}
	if n.Load() != 2 {
		t.Errorf("reconfigure = %d, хотим 2 (audit + rollback)", n.Load())
	}
}

// TestRoutesRollbackEmpty — без снимков: INVALID_REQUEST.
func TestRoutesRollbackEmpty(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, e := s.dispatch("routes.rollback", map[string]any{"operation_id": "op-routes-rb0"}); e == nil || e.Kind != protocol.KindInvalidRequest {
		t.Errorf("rollback без снимков: %v", e)
	}
}

// TestRoutesApply — routes.apply передаёт параметры в reconfigure.
func TestRoutesApply(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	s.routingRestartFn = func(params map[string]any) (map[string]any, *protocol.Error) {
		got = params
		return map[string]any{"ok": true}, nil
	}
	if _, e := s.dispatch("routes.apply", map[string]any{"operation_id": "op-routes-a", "expected_config_rev": json.Number("0")}); e != nil {
		t.Fatal(e)
	}
	if got["operation_id"] != "op-routes-a" {
		t.Errorf("params = %v", got)
	}
	if _, e := s.dispatch("routes.apply", map[string]any{"operation_id": "op-routes-a"}); e == nil || e.Kind != protocol.KindInvalidParams {
		t.Errorf("apply без rev: %v", e)
	}
}
