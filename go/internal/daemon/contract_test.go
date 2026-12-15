package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"github.com/Blazeeers/bypass-manager/go/internal/kernel/jobs"
	"github.com/Blazeeers/bypass-manager/go/internal/kernel/operations"
	"github.com/Blazeeers/bypass-manager/go/internal/protocol"
	"os"
	"sync"
	"testing"
)

func TestContractV1(t *testing.T) {
	raw, err := os.ReadFile("../../../contracts/ipc/v1/registry.json")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(bytes.ReplaceAll(raw, []byte("\r\n"), []byte("\n")), bytes.ReplaceAll(registryJSON, []byte("\r\n"), []byte("\n"))) {
		t.Fatal("go generate ./internal/daemon")
	}
	var spec struct{ Methods map[string]json.RawMessage }
	if err = json.Unmarshal(raw, &spec); err != nil {
		t.Fatal(err)
	}
	if len(spec.Methods) != len(AllMethods()) {
		t.Fatalf("contract: %d, registry: %d", len(spec.Methods), len(AllMethods()))
	}
	for name := range spec.Methods {
		if _, ok := GetMethod(name); !ok {
			t.Error(name)
		}
	}
}
func TestCancelOperationReplay(t *testing.T) {
	dir := t.TempDir()
	s, err := NewServer(dir)
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	id, err := s.jobsQueue.Submit("test", func(c context.Context, j *jobs.Job) error {
		select {
		case <-ctx.Done():
		case <-c.Done():
		}
		return c.Err()
	})
	if err != nil {
		t.Fatal(err)
	}
	p := map[string]any{"job_id": id, "operation_id": "op-1"}
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			out, e := s.dispatch("jobs.cancel", p)
			if e != nil || out["job_id"] != id {
				t.Errorf("cancel %v %v", out, e)
			}
		}()
	}
	wg.Wait()
	next, err := NewServer(dir)
	if err != nil {
		t.Fatal(err)
	}
	out, e := next.dispatch("operations.get", map[string]any{"operation_id": "op-1"})
	if e != nil || out["status"] != "completed" || out["operation_id"] != "op-1" {
		t.Fatalf("status %v %v", out, e)
	}
	if v, e := next.dispatch("jobs.cancel", p); e != nil || v["job_id"] != id {
		t.Fatalf("replay %v %v", v, e)
	}
	p["job_id"] = "another"
	if _, e := next.dispatch("jobs.cancel", p); e == nil || e.Kind != protocol.KindOperationConflict {
		t.Fatalf("expected conflict: %v", e)
	}
}

func TestIncompleteCancellationDoesNotRepeat(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	params := map[string]any{"operation_id": "interrupted", "job_id": "job-1"}
	if err = s.journal.Append(map[string]any{"operation_id": "interrupted", "method": "jobs.cancel", "status": "pending", "digest": operations.Fingerprint(params)}); err != nil {
		t.Fatal(err)
	}
	if _, e := s.dispatch("jobs.cancel", params); e == nil || e.Kind != protocol.KindOutcomeUnknown {
		t.Fatalf("unsafe retry: %v", e)
	}
}
func TestUnavailableContractMethods(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range AllMethods() {
		if IsFeatureUnavailable(name) {
			if _, e := s.dispatch(name, map[string]any{}); e == nil || e.Kind != protocol.KindFeatureUnavailable {
				t.Errorf("%s: %v", name, e)
			}
		}
	}
}
