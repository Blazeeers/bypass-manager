package daemon

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/protocol"
)

func writeCatalogSource(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "catalog.json")
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func waitJob(t *testing.T, s *Server, jobID string) map[string]any {
	t.Helper()
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		out, e := s.dispatch("jobs.get", map[string]any{"job_id": jobID})
		if e != nil {
			t.Fatalf("jobs.get: %v", e)
		}
		switch out["state"] {
		case "succeeded", "failed", "cancelled":
			return out
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("задание %s не завершилось вовремя", jobID)
	return nil
}

func startCatalogUpdate(t *testing.T, s *Server, op, source string, rev int) (string, map[string]any) {
	t.Helper()
	out, e := s.dispatch("catalog.update", map[string]any{
		"operation_id": op, "expected_config_rev": json.Number(fmtInt(rev)), "source": source,
	})
	if e != nil {
		t.Fatalf("catalog.update %s: %v", op, e)
	}
	if out["state"] != "queued" || out["job_id"] == nil {
		t.Fatalf("catalog.update result = %v", out)
	}
	return out["job_id"].(string), out
}

// TestCatalogUpdateSuccessAndPersistence — DS2-01: успешное обновление через
// очередь jobs, ревизия каталога и сохранение после перезапуска демона.
func TestCatalogUpdateSuccessAndPersistence(t *testing.T) {
	dir := t.TempDir()
	s, err := NewServer(dir)
	if err != nil {
		t.Fatal(err)
	}
	src := writeCatalogSource(t, `{"rev":5,"nodes":[{"id":"n1","name":"Node 1"},{"id":"n2","name":"Node 2"}]}`)
	jobID, _ := startCatalogUpdate(t, s, "cat-1", src, 0)
	job := waitJob(t, s, jobID)
	if job["state"] != "succeeded" {
		t.Fatalf("job = %v", job)
	}
	res, _ := job["result"].(map[string]any)
	if intFromValue(res["catalog_rev"]) != 5 || intFromValue(res["config_rev"]) != 1 || intFromValue(res["nodes_count"]) != 2 || res["active_node_cleared"] != false {
		t.Fatalf("job result = %v", job["result"])
	}
	nodes, e := s.dispatch("connection.nodes", nil)
	if e != nil {
		t.Fatal(e)
	}
	if intFromValue(nodes["catalog_rev"]) != 5 || intFromValue(nodes["config_rev"]) != 1 {
		t.Fatalf("connection.nodes = %v", nodes)
	}
	if list, _ := nodes["nodes"].([]any); len(list) != 2 {
		t.Fatalf("nodes = %v", nodes["nodes"])
	}
	// Повтор того же operation_id — исторический ответ, новое задание не создаётся.
	again, _ := startCatalogUpdate(t, s, "cat-1", src, 0)
	_ = again
	// Перезапуск демона: каталог сохранился.
	s2, err := NewServer(dir)
	if err != nil {
		t.Fatal(err)
	}
	nodes2, e := s2.dispatch("connection.nodes", nil)
	if e != nil {
		t.Fatal(e)
	}
	if intFromValue(nodes2["catalog_rev"]) != 5 || intFromValue(nodes2["config_rev"]) != 1 {
		t.Fatalf("после перезапуска: %v", nodes2)
	}
}

// TestCatalogUpdateValidationKeepsOld — DS2-01: дубликаты, пустой каталог,
// неизвестные поля/типы, слишком много узлов отклоняются; прежний каталог и
// ревизия не меняются; чувствительные значения не попадают в диагностику.
func TestCatalogUpdateValidationKeepsOld(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, e := s.dispatch("settings.patch", map[string]any{
		"operation_id":        "cat-seed",
		"patch":               map[string]any{"catalog": map[string]any{"rev": json.Number("1"), "nodes": []any{map[string]any{"id": "old", "name": "Old"}}}},
		"expected_config_rev": json.Number("0"),
	}); e != nil {
		t.Fatal(e)
	}
	many := make([]string, 0, 501)
	for i := 0; i < 501; i++ {
		many = append(many, `{"id":"n`+fmtInt(i)+`","name":"N"}`)
	}
	cases := map[string]string{
		"dup":     `{"rev":2,"nodes":[{"id":"a","name":"A"},{"id":"a","name":"B"}]}`,
		"empty":   `{"rev":2,"nodes":[]}`,
		"unknown": `{"rev":2,"nodes":[{"id":"a","name":"A"}],"extra":"CANARY"}`,
		"badtype": `{"rev":2,"nodes":[{"id":1,"name":"CANARY"}]}`,
		"negrev":  `{"rev":-1,"nodes":[{"id":"a","name":"A"}]}`,
		"emptyid": `{"rev":2,"nodes":[{"id":"  ","name":"CANARY"}]}`,
		"broken":  `{not json CANARY`,
		"toomany": `{"rev":2,"nodes":[` + strings.Join(many, ",") + `]}`,
	}
	i := 0
	for name, content := range cases {
		i++
		src := writeCatalogSource(t, content)
		jobID, _ := startCatalogUpdate(t, s, "cat-bad-"+name, src, 1)
		job := waitJob(t, s, jobID)
		if job["state"] != "failed" {
			t.Errorf("%s: ожидался failed, получено %v", name, job)
		}
		if errStr, _ := job["error"].(string); strings.Contains(errStr, "CANARY") {
			t.Errorf("%s: значение источника попало в диагностику: %q", name, errStr)
		}
	}
	nodes, _ := s.dispatch("connection.nodes", nil)
	if intFromValue(nodes["catalog_rev"]) != 1 || intFromValue(nodes["config_rev"]) != 1 {
		t.Fatalf("отказы изменили каталог: %v", nodes)
	}
	if list, _ := nodes["nodes"].([]any); len(list) != 1 {
		t.Fatalf("прежний каталог потерян: %v", nodes["nodes"])
	}
}

// TestCatalogUpdateStaleAndConcurrency — DS2-01: два клиента с одной
// ревизией — ровно одно обновление; второй получает устаревший план;
// устаревший expected_config_rev отклоняется до постановки задания.
func TestCatalogUpdateStaleAndConcurrency(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	srcA := writeCatalogSource(t, `{"rev":2,"nodes":[{"id":"a","name":"A"}]}`)
	srcB := writeCatalogSource(t, `{"rev":2,"nodes":[{"id":"b","name":"B"}]}`)
	// Оба клиента проходят предпроверку ревизии до замены: чтение источника
	// медленное, чтобы задания гарантированно выполнялись конкурентно.
	s.catalogRead = func(ctx context.Context, path string) ([]byte, error) {
		select {
		case <-time.After(150 * time.Millisecond):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		return os.ReadFile(path)
	}
	if _, e := s.dispatch("catalog.update", map[string]any{
		"operation_id": "cat-stale-pre", "expected_config_rev": json.Number("9"), "source": srcA,
	}); e == nil || e.Kind != protocol.KindStaleRevision {
		t.Fatalf("устаревшая ревизия до задания: %v", e)
	}
	jobA, _ := startCatalogUpdate(t, s, "cat-a", srcA, 0)
	jobB, _ := startCatalogUpdate(t, s, "cat-b", srcB, 0)
	ja, jb := waitJob(t, s, jobA), waitJob(t, s, jobB)
	okCount, staleCount := 0, 0
	for _, j := range []map[string]any{ja, jb} {
		if j["state"] == "succeeded" {
			okCount++
		} else if errStr, _ := j["error"].(string); strings.Contains(errStr, "устаревший план") {
			staleCount++
		}
	}
	if okCount != 1 || staleCount != 1 {
		t.Fatalf("гонка двух клиентов: A=%v B=%v", ja, jb)
	}
	nodes, _ := s.dispatch("connection.nodes", nil)
	if intFromValue(nodes["catalog_rev"]) != 2 || intFromValue(nodes["config_rev"]) != 1 {
		t.Fatalf("итоговый каталог: %v", nodes)
	}
}

// TestCatalogUpdateClearsRemovedActiveNode — DS2-01: удаление выбранного
// узла из нового каталога очищает active/applied/pending-узлы и явно видно
// в результате задания.
func TestCatalogUpdateClearsRemovedActiveNode(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, e := s.dispatch("settings.patch", map[string]any{
		"operation_id": "cn-seed",
		"patch": map[string]any{"catalog": map[string]any{"rev": json.Number("1"), "nodes": []any{
			map[string]any{"id": "n1", "name": "N1"}, map[string]any{"id": "n2", "name": "N2"},
		}}},
		"expected_config_rev": json.Number("0"),
	}); e != nil {
		t.Fatal(e)
	}
	if _, e := s.dispatch("connection.select", map[string]any{
		"operation_id": "cn-select", "node_id": "n1", "expected_config_rev": json.Number("1"), "catalog_rev": json.Number("1"),
	}); e != nil {
		t.Fatal(e)
	}
	src := writeCatalogSource(t, `{"rev":2,"nodes":[{"id":"n3","name":"Node 3"}]}`)
	jobID, _ := startCatalogUpdate(t, s, "cn-update", src, 2)
	job := waitJob(t, s, jobID)
	if job["state"] != "succeeded" {
		t.Fatalf("job = %v", job)
	}
	res, _ := job["result"].(map[string]any)
	if res["active_node_cleared"] != true || intFromValue(res["catalog_rev"]) != 2 || intFromValue(res["config_rev"]) != 3 {
		t.Fatalf("result = %v", job["result"])
	}
	active, applied, pending := nodeState(t, s)
	if active != nil || applied != nil || pending != nil {
		t.Fatalf("узлы не очищены: active=%v applied=%v pending=%v", active, applied, pending)
	}
	nodes, _ := s.dispatch("connection.nodes", nil)
	if intFromValue(nodes["catalog_rev"]) != 2 || len(nodes["nodes"].([]any)) != 1 {
		t.Fatalf("каталог после удаления узла: %v", nodes)
	}
}

// TestCatalogUpdateCancelAndTimeout — DS2-01: отмена задания и тайм-аут
// источника оставляют прежний каталог; задание завершается не-success.
func TestCatalogUpdateCancelAndTimeout(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, e := s.dispatch("settings.patch", map[string]any{
		"operation_id":        "ct-seed",
		"patch":               map[string]any{"catalog": map[string]any{"rev": json.Number("1"), "nodes": []any{map[string]any{"id": "old", "name": "Old"}}}},
		"expected_config_rev": json.Number("0"),
	}); e != nil {
		t.Fatal(e)
	}
	// Инъекция медленного источника: ждёт отмену/тайм-аут контекста.
	s.catalogRead = func(ctx context.Context, path string) ([]byte, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	s.catalogTimeout = 2 * time.Second
	src := writeCatalogSource(t, `{"rev":9,"nodes":[{"id":"x","name":"X"}]}`)
	jobID, _ := startCatalogUpdate(t, s, "ct-cancel", src, 1)
	// Дожидаемся, пока задание начнёт выполняться.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		out, _ := s.dispatch("jobs.get", map[string]any{"job_id": jobID})
		if out["state"] == "running" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	cres, e := s.dispatch("jobs.cancel", map[string]any{"operation_id": "ct-cancel-op", "job_id": jobID})
	if e != nil || cres["cancel_requested"] != true {
		t.Fatalf("jobs.cancel: %v %v", cres, e)
	}
	jc := waitJob(t, s, jobID)
	if jc["state"] == "succeeded" {
		t.Fatalf("отменённое задание завершилось успехом: %v", jc)
	}
	nodes, _ := s.dispatch("connection.nodes", nil)
	if intFromValue(nodes["catalog_rev"]) != 1 || intFromValue(nodes["config_rev"]) != 1 {
		t.Fatalf("отмена изменила каталог: %v", nodes)
	}
	// Тайм-аут источника.
	s.catalogTimeout = 60 * time.Millisecond
	jobT, _ := startCatalogUpdate(t, s, "ct-timeout", src, 1)
	jt := waitJob(t, s, jobT)
	if jt["state"] != "failed" {
		t.Fatalf("тайм-аут job = %v", jt)
	}
	if errStr, _ := jt["error"].(string); !strings.Contains(errStr, "тайм-аут") {
		t.Errorf("тайм-аут error = %q", errStr)
	}
	nodes, _ = s.dispatch("connection.nodes", nil)
	if intFromValue(nodes["catalog_rev"]) != 1 || intFromValue(nodes["config_rev"]) != 1 {
		t.Fatalf("тайм-аут изменил каталог: %v", nodes)
	}
}
