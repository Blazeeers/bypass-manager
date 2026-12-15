package daemon

import (
	"context"
	"encoding/json"
	"os"
	"testing"
)

// TestNodeCycleAcceptanceQR06 — приёмка QR06: выбрать A, отложить B, удалить B,
// вернуться к A; исчезновение обоих узлов, отказ нового профиля и смена
// каталога одновременно со стартом. Желаемое, ожидающее и фактическое
// состояние различаются: active_node — выбор, pending_node — отложенное,
// applied_node — применённое сеансом.
func TestNodeCycleAcceptanceQR06(t *testing.T) {
	s, _ := startDaemonWithFakeWorker(t)
	rev := seedValidProfile(t, s) // rev=3, active_node=node-a

	// Старт на A: applied=node-a, поколение 1.
	start, e := s.dispatch("connection.start", map[string]any{
		"operation_id": "qr06-start-1", "expected_config_rev": json.Number(fmtRev(rev)),
	})
	if e != nil {
		t.Fatalf("start: %v", e)
	}
	if start["status"] != "running" || intFromValue(start["generation"]) != 1 {
		t.Fatalf("start = %v", start)
	}
	rev = revOf(t, start)

	// Каталог с B (rev 2).
	srcB := writeCatalogSource(t, `{"rev":2,"nodes":[{"id":"node-a","name":"Node A"},{"id":"node-b","name":"Node B"}]}`)
	jobID, _ := startCatalogUpdate(t, s, "qr06-cat-b", srcB, rev)
	waitJob(t, s, jobID)
	st, err := s.store.Load()
	if err != nil {
		t.Fatal(err)
	}
	rev = st.Revision

	// Отложить B при активном сеансе.
	sel, e := s.dispatch("connection.select", map[string]any{
		"operation_id": "qr06-sel-b", "node_id": "node-b",
		"expected_config_rev": json.Number(fmtRev(rev)), "catalog_rev": json.Number("2"),
	})
	if e != nil {
		t.Fatalf("select b: %v", e)
	}
	if sel["deferred"] != true || sel["pending_node"] != "node-b" || sel["applied_node"] != "node-a" {
		t.Fatalf("deferred select = %v", sel)
	}
	rev = revOf(t, sel)

	// Удалить B: каталог [A, C]; отложенный B исчезает, выбор остаётся A.
	srcC := writeCatalogSource(t, `{"rev":3,"nodes":[{"id":"node-a","name":"Node A"},{"id":"node-c","name":"Node C"}]}`)
	jobID, _ = startCatalogUpdate(t, s, "qr06-cat-c", srcC, rev)
	waitJob(t, s, jobID)
	st, _ = s.store.Load()
	rev = st.Revision
	if active, applied, pending := nodeState(t, s); active != "node-a" || applied != "node-a" || pending != nil {
		t.Fatalf("после удаления B: active=%v applied=%v pending=%v", active, applied, pending)
	}

	// Вернуться к A: отложить C, затем A; перезапуск применяет A (поколение 2).
	sel, e = s.dispatch("connection.select", map[string]any{
		"operation_id": "qr06-sel-c", "node_id": "node-c",
		"expected_config_rev": json.Number(fmtRev(rev)), "catalog_rev": json.Number("3"),
	})
	if e != nil {
		t.Fatalf("select c: %v", e)
	}
	rev = revOf(t, sel)
	sel, e = s.dispatch("connection.select", map[string]any{
		"operation_id": "qr06-sel-a", "node_id": "node-a",
		"expected_config_rev": json.Number(fmtRev(rev)), "catalog_rev": json.Number("3"),
	})
	if e != nil {
		t.Fatalf("select a: %v", e)
	}
	rev = revOf(t, sel)
	restart, e := s.dispatch("connection.restart", map[string]any{
		"operation_id": "qr06-restart", "expected_config_rev": json.Number(fmtRev(rev)),
	})
	if e != nil {
		t.Fatalf("restart: %v", e)
	}
	if intFromValue(restart["generation"]) != 2 {
		t.Fatalf("generation = %v", restart["generation"])
	}
	if active, applied, pending := nodeState(t, s); active != "node-a" || applied != "node-a" || pending != nil {
		t.Fatalf("после возврата к A: active=%v applied=%v pending=%v", active, applied, pending)
	}
	rev = revOf(t, restart)

	// Исчезновение обоих: каталог [C] — выбор A и отложенное состояние очищаются.
	srcOnlyC := writeCatalogSource(t, `{"rev":4,"nodes":[{"id":"node-c","name":"Node C"}]}`)
	jobID, _ = startCatalogUpdate(t, s, "qr06-cat-only-c", srcOnlyC, rev)
	job := waitJob(t, s, jobID)
	res, _ := job["result"].(map[string]any)
	if res["active_node_cleared"] != true {
		t.Fatalf("очистка выбора: %v", job["result"])
	}
	if active, applied, pending := nodeState(t, s); active != nil || applied != nil || pending != nil {
		t.Fatalf("исчезновение обоих: active=%v applied=%v pending=%v", active, applied, pending)
	}
	rev = revOf(t, res)

	// Остановка и отказ старта без выбранного узла.
	stop, e := s.dispatch("connection.stop", map[string]any{
		"operation_id": "qr06-stop", "expected_config_rev": json.Number(fmtRev(rev)),
	})
	if e != nil {
		t.Fatalf("stop: %v", e)
	}
	if stop["status"] != "stopped" {
		t.Fatalf("stop = %v", stop)
	}
	rev = revOf(t, stop)
	if _, e := s.dispatch("connection.start", map[string]any{
		"operation_id": "qr06-start-2", "expected_config_rev": json.Number(fmtRev(rev)),
	}); e == nil || e.Kind != "BUSY" {
		t.Fatalf("start без узла: %v", e)
	}

	// Отказ нового профиля: профиль не из списка.
	if _, e := s.dispatch("profiles.apply", map[string]any{
		"operation_id": "qr06-ghost", "profile_id": "ghost", "expected_config_rev": json.Number(fmtRev(rev)),
	}); e == nil || e.Kind != "INVALID_PARAMS" {
		t.Fatalf("profiles.apply неизвестного профиля: %v", e)
	}
}

// TestCatalogChangeDuringStartQR06 — смена каталога одновременно со стартом,
// оба порядка детерминированы инъекцией чтения источника:
//  1. чтение каталога блокировано, старт завершается первым — замена
//     отклоняется как устаревшая, каталог и применённый узел целы;
//  2. замена каталога завершается до старта — старт отклоняется (узел
//     исчез, выбор очищен), ложного сеанса нет.
func TestCatalogChangeDuringStartQR06(t *testing.T) {
	s, _ := startDaemonWithFakeWorker(t)
	rev := seedValidProfile(t, s)
	srcAB := writeCatalogSource(t, `{"rev":2,"nodes":[{"id":"node-a","name":"Node A"},{"id":"node-b","name":"Node B"}]}`)
	jobID, _ := startCatalogUpdate(t, s, "qr06-race-cat-ab", srcAB, rev)
	waitJob(t, s, jobID)
	st, _ := s.store.Load()
	rev = st.Revision

	// Порядок 1: смена каталога во время старта (чтение источника заблокировано).
	release := make(chan struct{})
	s.catalogRead = func(ctx context.Context, path string) ([]byte, error) {
		select {
		case <-release:
			return os.ReadFile(path)
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	srcNoA := writeCatalogSource(t, `{"rev":3,"nodes":[{"id":"node-b","name":"Node B"}]}`)
	catOut, catErr := s.dispatch("catalog.update", map[string]any{
		"operation_id": "qr06-race-cat", "expected_config_rev": json.Number(fmtRev(rev)), "source": srcNoA,
	})
	if catErr != nil {
		t.Fatalf("приём задания каталога: %v", catErr)
	}
	raceJob, _ := catOut["job_id"].(string)
	startOut, startErr := s.dispatch("connection.start", map[string]any{
		"operation_id": "qr06-race-start", "expected_config_rev": json.Number(fmtRev(rev)),
	})
	if startErr != nil {
		t.Fatalf("старт при блокированном чтении каталога: %v", startErr)
	}
	if startOut["status"] != "running" {
		t.Fatalf("start = %v", startOut)
	}
	close(release)
	job := waitJob(t, s, raceJob)
	if job["state"] != "failed" {
		t.Fatalf("замена каталога после старта должна быть устаревшей: %v", job)
	}
	st, _ = s.store.Load()
	catalog, _ := st.Data["catalog"].(map[string]any)
	nodes, _ := catalog["nodes"].([]any)
	if len(nodes) != 2 {
		t.Fatalf("каталог заменён несмотря на устаревший план: %v", nodes)
	}
	if applied, _ := st.Data["applied_node"].(string); applied != "node-a" {
		t.Fatalf("applied_node = %v, хотим node-a", applied)
	}

	// Порядок 2: замена каталога завершается до старта — старт отклоняется.
	s.catalogRead = nil
	st, _ = s.store.Load()
	rev = st.Revision
	srcOnlyB := writeCatalogSource(t, `{"rev":4,"nodes":[{"id":"node-b","name":"Node B"}]}`)
	catOut2, catErr2 := s.dispatch("catalog.update", map[string]any{
		"operation_id": "qr06-cat-only-b", "expected_config_rev": json.Number(fmtRev(rev)), "source": srcOnlyB,
	})
	if catErr2 != nil {
		t.Fatalf("каталог [B]: %v", catErr2)
	}
	waitJob(t, s, catOut2["job_id"].(string))
	st, _ = s.store.Load()
	rev = st.Revision
	// Сеанс из порядка 1 ещё работает: останавливаем, затем старт отклоняется.
	if _, e := s.dispatch("connection.stop", map[string]any{
		"operation_id": "qr06-stop-2", "expected_config_rev": json.Number(fmtRev(rev)),
	}); e != nil {
		t.Fatalf("stop: %v", e)
	}
	st, _ = s.store.Load()
	rev = st.Revision
	if _, e := s.dispatch("connection.start", map[string]any{
		"operation_id": "qr06-start-after-cat", "expected_config_rev": json.Number(fmtRev(rev)),
	}); e == nil || e.Kind != "BUSY" {
		t.Fatalf("старт после исчезновения узла: %v", e)
	}
}
