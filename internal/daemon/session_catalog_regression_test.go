package daemon

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/protocol"
	"github.com/Blazeeers/bypass-manager/internal/storage"
)

func TestDSReadyBeforeStart(t *testing.T) {
	s, _ := startDaemonWithFakeWorker(t)
	rev := seedValidProfile(t, s)
	before := s.workerGen.Load()
	out, e := s.dispatch("connection.start", map[string]any{"operation_id": "ds-test", "expected_config_rev": json.Number(fmtRev(rev))})
	if e != nil {
		t.Fatal(e)
	}
	if out["status"] != "running" || before+1 != s.workerGen.Load() {
		t.Fatalf("running without fresh Ready, workerGen=%d", before)
	}
}
func TestDSRejectedTransition(t *testing.T) {
	s, _ := startDaemonWithFakeWorker(t)
	a, _ := s.store.Load()
	if _, err := s.saveSessionTransition(SessionRunning, ObsSupervisorWorker); err == nil {
		t.Fatal("unexpected success")
	}
	b, _ := s.store.Load()
	if a.Revision != b.Revision {
		t.Fatalf("rejected transition rev %d -> %d", a.Revision, b.Revision)
	}
}
func TestDSStopping(t *testing.T) {
	s, _ := startDaemonWithFakeWorker(t)
	st, err := s.store.Save(func(st *storage.State) { setConnStatus(st, SessionStopping) })
	if err != nil {
		t.Fatal(err)
	}
	out, e := s.dispatch("connection.stop", map[string]any{"operation_id": "ds-stop", "expected_config_rev": json.Number(fmtRev(st.Revision))})
	if out != nil || e == nil || e.Kind != protocol.KindOutcomeUnknown {
		t.Fatalf("stop во время stopping: out=%v err=%v, хотим OUTCOME_UNKNOWN", out, e)
	}
	if data, _ := e.Data.(map[string]any); data["status"] != SessionStopping {
		t.Fatalf("data = %v, хотим status=stopping", e.Data)
	}
	if rec, _ := s.journal.FindOperation("ds-stop"); rec != nil {
		t.Fatalf("stop во время stopping записал журнал: %v", rec)
	}
	b, _ := s.store.Load()
	if connStatus(b) != SessionStopping {
		t.Fatalf("stopped=%v, хотим stopping", connStatus(b))
	}
}
func TestDSRecoveryTwice(t *testing.T) {
	dir := t.TempDir()
	s := newServerWithFakeWorker(t, dir)
	_, err := s.store.Save(func(st *storage.State) { setConnStatus(st, SessionStarting) })
	if err != nil {
		t.Fatal(err)
	}
	s.Stop()
	s2 := newServerWithFakeWorker(t, dir)
	a, _ := s2.store.Load()
	s2.Stop()
	s3 := newServerWithFakeWorker(t, dir)
	defer s3.Stop()
	b, _ := s3.store.Load()
	if connStatus(a) != SessionRecovery || connStatus(b) != SessionRecovery || a.Revision != b.Revision {
		t.Fatalf("no resolution: %s -> %s", connStatus(a), connStatus(b))
	}
}

func TestDSLateRead(t *testing.T) {
	for _, mode := range []string{"cancel", "timeout"} {
		t.Run(mode, func(t *testing.T) {
			s, err := NewServer(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			started := make(chan struct{})
			s.catalogTimeout = 2 * time.Second
			if mode == "timeout" {
				s.catalogTimeout = 30 * time.Millisecond
			}
			s.catalogRead = func(ctx context.Context, path string) ([]byte, error) {
				close(started)
				<-ctx.Done()
				return []byte(`{"rev":8,"nodes":[{"id":"late","name":"Late"}]}`), nil
			}
			id, _ := startCatalogUpdate(t, s, "ds-late", "synthetic", 0)
			select {
			case <-started:
			case <-time.After(time.Second):
				t.Fatal("read never started")
			}
			if mode == "cancel" {
				out, e := s.dispatch("jobs.cancel", map[string]any{"operation_id": "ds-cancel", "job_id": id})
				if e != nil || out["cancel_requested"] != true {
					t.Fatal(out, e)
				}
			}
			j := waitJob(t, s, id)
			st, err := s.store.Load()
			if err != nil {
				t.Fatal(err)
			}
			want := "failed"
			if mode == "cancel" {
				want = "cancelled"
			}
			if st.Revision != 0 || j["state"] != want {
				t.Fatalf("state=%v revision=%d catalog=%v", j["state"], st.Revision, st.Data["catalog"])
			}
		})
	}
}
func TestDSTrailingBracket(t *testing.T) {
	const src = `{"rev":1,"nodes":[{"id":"a","name":"A"}]}`
	for _, tail := range []string{"]", "}", "{}", "null", "garbage"} {
		if _, err := parseCatalogCandidate([]byte(src + tail)); err == nil {
			t.Errorf("accepted suffix %q", tail)
		}
	}
	if _, err := parseCatalogCandidate([]byte(src + " \n")); err != nil {
		t.Fatal(err)
	}
}

func TestDSBlockedReader(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := readCatalogWithin(ctx, func(context.Context, string) ([]byte, error) { <-release; return nil, nil }, "")
		done <- err
	}()
	select {
	case err := <-done:
		if err != context.DeadlineExceeded {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("reader blocked job past deadline")
	}
}

func TestDSCatalogPendingGone(t *testing.T) {
	s, _ := startDaemonWithFakeWorker(t)
	rev := seedValidProfile(t, s)
	out, e := s.dispatch("settings.patch", map[string]any{
		"operation_id": "ng-catalog2",
		"patch": map[string]any{"catalog": map[string]any{"rev": json.Number("2"), "nodes": []any{
			map[string]any{"id": "node-a", "name": "Node A"}, map[string]any{"id": "node-b", "name": "Node B"},
		}}},
		"expected_config_rev": json.Number(fmtRev(rev)),
	})
	if e != nil {
		t.Fatalf("catalog2: %v", e)
	}
	rev = revOf(t, out)
	start, e := s.dispatch("connection.start", map[string]any{"operation_id": "ng-start", "expected_config_rev": json.Number(fmtRev(rev))})
	if e != nil {
		t.Fatalf("start: %v", e)
	}
	rev = revOf(t, start)
	sel, e := s.dispatch("connection.select", map[string]any{
		"operation_id": "ng-select-b", "node_id": "node-b", "expected_config_rev": json.Number(fmtRev(rev)), "catalog_rev": json.Number("2"),
	})
	if e != nil {
		t.Fatalf("select node-b: %v", e)
	}
	rev = revOf(t, sel)
	src := writeCatalogSource(t, `{"rev":3,"nodes":[{"id":"node-a","name":"Node A"},{"id":"node-c","name":"Node C"}]}`)
	id, _ := startCatalogUpdate(t, s, "ng-catalog3", src, rev)
	j := waitJob(t, s, id)
	if j["state"] != "succeeded" {
		t.Fatal(j)
	}
	st, err := s.store.Load()
	if err != nil {
		t.Fatal(err)
	}
	rev = st.Revision
	if _, e := s.dispatch("connection.restart", map[string]any{"operation_id": "ng-restart", "expected_config_rev": json.Number(fmtRev(rev))}); e != nil {
		t.Fatalf("restart: %v", e)
	}
	if active, applied, pending := nodeState(t, s); active != "node-a" || applied != "node-a" || pending != nil {
		t.Fatalf("после исчезновения узла: active=%v applied=%v pending=%v", active, applied, pending)
	}
	snap, e := s.dispatch("state.get", nil)
	if e != nil {
		t.Fatal(e)
	}
	data, _ := snap["data"].(map[string]any)
	if data["active_node"] != "node-a" || data["applied_node"] != "node-a" {
		t.Errorf("state.get: active=%v applied=%v", data["active_node"], data["applied_node"])
	}
}
