package daemon

import (
	"encoding/json"
	"testing"
)

// TestAuditEndpointMissingThenFixed — R04.4: узел без адреса при подключённом
// исполнителе отклоняется до эффекта (ложного running нет); после добавления
// адреса запуск подтверждается исполнителем. Повторное чтение статуса
// ревизию не меняет.
func TestAuditEndpointMissingThenFixed(t *testing.T) {
	s, _ := startDaemonWithFakeWorker(t)
	ex := &fakeExecutor{}
	s.SetSessionExecutor(ex)
	rev := seedValidProfile(t, s) // узел node-a без адреса
	if _, e := qrCall(s, "start", rev); e == nil {
		t.Fatal("старт на узле без адреса: ожидался отказ")
	}
	if ex.Status().Running {
		t.Fatalf("исполнитель запущен для узла без адреса: %v", ex.Status())
	}
	// Повторное чтение статуса ревизию не меняет.
	st0, err := s.store.Load()
	if err != nil {
		t.Fatal(err)
	}
	if _, e := s.dispatch("core.health", nil); e != nil {
		t.Fatal(e)
	}
	st1, err := s.store.Load()
	if err != nil {
		t.Fatal(err)
	}
	if st0.Revision != st1.Revision {
		t.Fatalf("чтение статуса изменило ревизию: %d -> %d", st0.Revision, st1.Revision)
	}
	// Исправление: адрес узла в каталоге.
	src := writeCatalogSource(t, `{"rev":2,"nodes":[{"id":"node-a","name":"Node A","endpoint":"127.0.0.1:9"}]}`)
	jobID, _ := startCatalogUpdate(t, s, "audit-fix-endpoint", src, st1.Revision)
	waitJob(t, s, jobID)
	st, err := s.store.Load()
	if err != nil {
		t.Fatal(err)
	}
	out, e := s.dispatch("connection.start", map[string]any{
		"operation_id":        "audit-start-fixed",
		"expected_config_rev": json.Number(fmtRev(st.Revision)),
	})
	if e != nil {
		t.Fatal(e)
	}
	if out["status"] != SessionRunning || !ex.Status().Running {
		t.Fatalf("старт после исправления: %v executor=%v", out, ex.Status())
	}
}
