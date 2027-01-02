package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/component"
	"github.com/Blazeeers/bypass-manager/internal/protocol"
)

// fakeNodeProber — детерминированный проер: задержка на пару и класс ошибки.
type fakeNodeProber struct {
	delay  time.Duration
	errCls string
}

func (f *fakeNodeProber) CheckNode(ctx context.Context, node component.Node, kind string) NodeCheckResult {
	if f.delay > 0 {
		select {
		case <-time.After(f.delay):
		case <-ctx.Done():
			return NodeCheckResult{Kind: kind, Error: "cancelled"}
		}
	}
	res := NodeCheckResult{Kind: kind, OK: f.errCls == "", LatencyMS: 7, CheckedAt: time.Now().UTC().Format(time.RFC3339)}
	res.Error = f.errCls
	return res
}

const nodeCheckTestAddr = "198.51.100.7"

func nodeCheckNodesJSON(ids ...string) string {
	var b strings.Builder
	b.WriteString("{")
	for i, id := range ids {
		if i > 0 {
			b.WriteString(",")
		}
		fmt.Fprintf(&b, "%q:{\"engine\":\"xray\",\"outbound\":{\"protocol\":\"vless\",\"settings\":{\"vnext\":[{\"address\":%q,\"port\":443}]}},\"probe\":\"https://example.com/check\",\"tun\":false}", id, nodeCheckTestAddr)
	}
	b.WriteString("}")
	return b.String()
}

func newNodeCheckServer(t *testing.T, prober NodeProber, ids ...string) *Server {
	t.Helper()
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	nodes := make([]any, 0, len(ids))
	for _, id := range ids {
		nodes = append(nodes, map[string]any{"id": id, "name": "Node " + id})
	}
	if _, e := s.dispatch("settings.patch", map[string]any{
		"operation_id":        "op-seed-node-checks",
		"patch":               map[string]any{"catalog": map[string]any{"rev": json.Number("1"), "nodes": nodes}},
		"expected_config_rev": json.Number("0"),
	}); e != nil {
		t.Fatal(e)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "nodes.json"), []byte(nodeCheckNodesJSON(ids...)), 0600); err != nil {
		t.Fatal(err)
	}
	s.SetComponentsDir(dir)
	if prober != nil {
		s.SetNodeProber(prober)
	}
	return s
}

func waitNodeCheckDone(t *testing.T, s *Server, opID string) map[string]any {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		out, e := s.dispatch("connection.node_test", map[string]any{"operation_id": opID, "action": "status"})
		if e != nil {
			t.Fatal(e)
		}
		if out["state"] != "running" {
			return out
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("прогон проверок не завершился")
	return nil
}

func resultsOf(t *testing.T, out map[string]any) []NodeCheckResult {
	t.Helper()
	raw, err := json.Marshal(out["results"])
	if err != nil {
		t.Fatal(err)
	}
	var res []NodeCheckResult
	if err := json.Unmarshal(raw, &res); err != nil {
		t.Fatal(err)
	}
	return res
}

// TestConnectionNodeTest — start/status/cancel, идемпотентность, конфликт,
// лимит узлов, неизвестный node_id, запись node_checks и checks в
// connection.nodes, маскировка адреса.
func TestConnectionNodeTest(t *testing.T) {
	// Без проера — FEATURE_UNAVAILABLE.
	s := newNodeCheckServer(t, nil, "node-1")
	if _, e := s.dispatch("connection.node_test", map[string]any{"operation_id": "op-unavail"}); e == nil || e.Kind != protocol.KindFeatureUnavailable {
		t.Fatalf("без проера: %v", e)
	}

	s = newNodeCheckServer(t, &fakeNodeProber{}, "node-1", "node-2")
	out, e := s.dispatch("connection.node_test", map[string]any{"operation_id": "op-nc-1"})
	if e != nil {
		t.Fatal(e)
	}
	if out["total"] != 4 || out["state"] != "running" {
		t.Fatalf("снимок = %v", out)
	}
	out = waitNodeCheckDone(t, s, "op-nc-1")
	if out["state"] != "done" || out["done"] != 4 || out["total"] != 4 {
		t.Fatalf("итог = %v", out)
	}
	res := resultsOf(t, out)
	if len(res) != 4 {
		t.Fatalf("results = %d", len(res))
	}
	for _, r := range res {
		if r.NodeID == "" || (r.Kind != "tcp" && r.Kind != "request") || !r.OK || r.CheckedAt == "" {
			t.Errorf("результат = %+v", r)
		}
	}

	// Повтор start с тем же operation_id и параметрами — тот же снимок.
	out2, e := s.dispatch("connection.node_test", map[string]any{"operation_id": "op-nc-1"})
	if e != nil {
		t.Fatal(e)
	}
	if out2["state"] != "done" || out2["done"] != 4 {
		t.Fatalf("повтор = %v", out2)
	}
	// Тот же operation_id с другими параметрами — конфликт.
	if _, e := s.dispatch("connection.node_test", map[string]any{"operation_id": "op-nc-1", "kind": "tcp"}); e == nil || e.Kind != protocol.KindOperationConflict {
		t.Fatalf("конфликт: %v", e)
	}
	// Неизвестный operation_id — INVALID_PARAMS.
	if _, e := s.dispatch("connection.node_test", map[string]any{"operation_id": "ghost", "action": "status"}); e == nil || e.Kind != protocol.KindInvalidParams {
		t.Fatalf("status без задачи: %v", e)
	}
	// Неизвестный node_id — INVALID_PARAMS.
	if _, e := s.dispatch("connection.node_test", map[string]any{"operation_id": "op-nc-ghost", "node_id": "ghost"}); e == nil || e.Kind != protocol.KindInvalidParams {
		t.Fatalf("неизвестный узел: %v", e)
	}
	// kind=tcp — только tcp-пары.
	out, e = s.dispatch("connection.node_test", map[string]any{"operation_id": "op-nc-tcp", "kind": "tcp"})
	if e != nil {
		t.Fatal(e)
	}
	out = waitNodeCheckDone(t, s, "op-nc-tcp")
	if out["total"] != 2 {
		t.Fatalf("tcp total = %v", out)
	}
	for _, r := range resultsOf(t, out) {
		if r.Kind != "tcp" {
			t.Errorf("kind = %v", r.Kind)
		}
	}

	// checks в connection.nodes + маскировка адреса узла.
	out, e = s.dispatch("connection.nodes", map[string]any{})
	if e != nil {
		t.Fatal(e)
	}
	raw, err := json.Marshal(out)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), nodeCheckTestAddr) {
		t.Errorf("адрес узла просочился в connection.nodes: %s", raw)
	}
	checks, _ := out["checks"].(map[string]any)
	per, _ := checks["node-1"].(map[string]any)
	if _, ok := per["tcp"]; !ok {
		t.Errorf("checks node-1 = %v", checks)
	}
	if _, ok := per["request"]; !ok {
		t.Errorf("checks node-1 = %v", checks)
	}

	// Узел каталога без записи в nodes.json — класс no_endpoint.
	// Ревизияsettings сдвигается сохранениями node_checks — берём фактическую.
	nodesOut, e := s.dispatch("connection.nodes", map[string]any{})
	if e != nil {
		t.Fatal(e)
	}
	if _, e := s.dispatch("settings.patch", map[string]any{
		"operation_id": "op-seed-ghost",
		"patch": map[string]any{"catalog": map[string]any{
			"rev":   json.Number("1"),
			"nodes": []any{map[string]any{"id": "node-1", "name": "Node node-1"}, map[string]any{"id": "node-ghost", "name": "Ghost"}},
		}},
		"expected_config_rev": json.Number(fmt.Sprintf("%v", nodesOut["config_rev"])),
	}); e != nil {
		t.Fatal(e)
	}
	out, e = s.dispatch("connection.node_test", map[string]any{"operation_id": "op-nc-load", "node_id": "node-ghost", "kind": "tcp"})
	if e != nil {
		t.Fatal(e)
	}
	out = waitNodeCheckDone(t, s, "op-nc-load")
	res = resultsOf(t, out)
	if len(res) != 1 || res[0].OK || res[0].Error != "no_endpoint" {
		t.Fatalf("загрузка узла = %+v", res)
	}
	if res[0].NodeID != "node-ghost" || res[0].CheckedAt == "" || res[0].Kind != "tcp" {
		t.Errorf("no_endpoint результат без node_id/checked_at/kind: %+v", res[0])
	}
	st, lerr := s.store.Load()
	if lerr != nil {
		t.Fatal(lerr)
	}
	savedChecks, _ := st.Data["node_checks"].(map[string]any)
	ghostPer, _ := savedChecks["node-ghost"].(map[string]any)
	if ghostPer == nil {
		t.Fatalf("node_checks[node-ghost] отсутствует: %v", savedChecks)
	}
	raw, merr := json.Marshal(ghostPer["tcp"])
	if merr != nil {
		t.Fatal(merr)
	}
	var saved NodeCheckResult
	if uerr := json.Unmarshal(raw, &saved); uerr != nil {
		t.Fatal(uerr)
	}
	if saved.NodeID != "node-ghost" || saved.CheckedAt == "" || saved.Kind != "tcp" {
		t.Errorf("сохранённый node_checks[node-ghost][tcp] = %+v", saved)
	}
}

func TestConnectionNodeTestLimit(t *testing.T) {
	ids := make([]string, 0, 201)
	for i := range 201 {
		ids = append(ids, fmt.Sprintf("node-%03d", i))
	}
	s := newNodeCheckServer(t, &fakeNodeProber{}, ids...)
	if _, e := s.dispatch("connection.node_test", map[string]any{"operation_id": "op-nc-limit"}); e == nil || e.Kind != protocol.KindInvalidParams {
		t.Fatalf("лимит узлов: %v", e)
	}
}

func TestConnectionNodeTestCancel(t *testing.T) {
	s := newNodeCheckServer(t, &fakeNodeProber{delay: 400 * time.Millisecond}, "node-1", "node-2")
	if _, e := s.dispatch("connection.node_test", map[string]any{"operation_id": "op-nc-cancel"}); e != nil {
		t.Fatal(e)
	}
	time.Sleep(50 * time.Millisecond)
	out, e := s.dispatch("connection.node_test", map[string]any{"operation_id": "op-nc-cancel", "action": "cancel"})
	if e != nil {
		t.Fatal(e)
	}
	if out["state"] != "cancelled" {
		t.Fatalf("отмена = %v", out)
	}
	if done, _ := out["done"].(int); done > 0 {
		for _, r := range resultsOf(t, out) {
			if r.Error != "" && r.Error != "cancelled" {
				t.Errorf("класс ошибки = %q", r.Error)
			}
		}
	}
	// Повторный cancel уже завершённого прогона — снимок.
	if out2, e := s.dispatch("connection.node_test", map[string]any{"operation_id": "op-nc-cancel", "action": "cancel"}); e != nil || out2["state"] != "cancelled" {
		t.Fatalf("повторный cancel = %v %v", out2, e)
	}
}

// TestConnectionNodeCheckMasking — Error результата остаётся классом:
// проер не кладёт в него адреса и сырые ошибки.
func TestConnectionNodeCheckMasking(t *testing.T) {
	s := newNodeCheckServer(t, &fakeNodeProber{errCls: "refused"}, "node-1")
	out, e := s.dispatch("connection.node_test", map[string]any{"operation_id": "op-nc-mask", "kind": "tcp"})
	if e != nil {
		t.Fatal(e)
	}
	out = waitNodeCheckDone(t, s, "op-nc-mask")
	res := resultsOf(t, out)
	if len(res) != 1 || res[0].Error != "refused" || res[0].OK {
		t.Fatalf("результат = %+v", res)
	}
}
