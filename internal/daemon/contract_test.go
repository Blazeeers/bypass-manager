package daemon

import (
	"context"
	"encoding/json"
	"os"
	"reflect"
	"sync"
	"testing"

	"github.com/Blazeeers/bypass-manager/internal/kernel/jobs"
	"github.com/Blazeeers/bypass-manager/internal/kernel/operations"
	"github.com/Blazeeers/bypass-manager/internal/protocol"
)

func TestContractV1(t *testing.T) {
	raw, err := os.ReadFile("../../contracts/ipc/v1/registry.json")
	if err != nil {
		t.Fatal(err)
	}
	var spec struct {
		Methods  map[string]json.RawMessage
		API      int                        `json:"api_version"`
		Data     int                        `json:"data_schema"`
		Snapshot int                        `json:"snapshot_schema"`
		Errors   map[protocol.ErrorKind]int `json:"error_codes"`
		Limits   map[string]int             `json:"message_limits"`
	}
	if err = json.Unmarshal(raw, &spec); err != nil {
		t.Fatal(err)
	}
	if spec.API != protocol.APIVersion || spec.Data != protocol.DataSchema || spec.Snapshot != protocol.SnapshotSchema {
		t.Fatal("версии схем расходятся с IPC")
	}
	if !reflect.DeepEqual(spec.Errors, protocol.ErrorCodes) {
		t.Fatal("коды ошибок расходятся с IPC")
	}
	limits := map[string]int{"max_message_bytes": protocol.MaxMessageBytes, "max_depth": protocol.MaxDepth, "max_pending_requests": protocol.MaxPendingRequests, "max_event_queue": protocol.MaxEventQueue, "max_connections": protocol.MaxConnections, "max_event_buffer": protocol.MaxEventBuffer}
	if !reflect.DeepEqual(spec.Limits, limits) {
		t.Fatal("лимиты расходятся с IPC")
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

// TestAllMethodsReachable — все методы контракта достижимы единственным
// путём диспетчеризации (rpc.Registry): ни METHOD_NOT_FOUND, ни
// «обработчик не реализован» (Q4-G01). Состав: 67 core + 9 updater = 76
// (P2: modules.runtime.*, modules.profiles.*, modules.settings.*,
// modules.credentials.get; P0.2.3: routing.state; P0.5.3: health.get/run;
// P1.1.2: routes.*; P1.2.2: networks.list; P1.2.3: zapret.*; P1.5.1:
// tgws.restart; P1.5.2: droute.install/uninstall; P1.6.2:
// migration.tray.plan/apply; reachability: status/explain/reset;
// routing.respond: подтверждение routing.action_required; quality.test:
// отменяемая диагностическая загрузка с бюджетом; service_catalog.import:
// доверенный импорт пакета каталога сервисов и откат; connection.import.*:
// предпросмотр и подтверждение импорта ссылок в приватный набор узлов;
// subscriptions.*: управление подписками (список, ручное обновление,
// патч, удаление)).
func TestAllMethodsReachable(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if len(AllMethods()) != 85 {
		t.Fatalf("методов = %d, хотим 85", len(AllMethods()))
	}
	for _, name := range AllMethods() {
		_, e := s.dispatch(name, map[string]any{})
		if e == nil {
			continue // метод принял пустые параметры
		}
		switch e.Kind {
		case protocol.KindFeatureUnavailable, protocol.KindInvalidParams, protocol.KindInvalidRequest:
		default:
			t.Errorf("%s: неожиданный код %v: %v", name, e.Kind, e.Message)
		}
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
