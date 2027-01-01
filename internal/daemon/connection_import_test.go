package daemon

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Blazeeers/bypass-manager/internal/component"
	"github.com/Blazeeers/bypass-manager/internal/domain/links"
	"github.com/Blazeeers/bypass-manager/internal/nodeimport"
	"github.com/Blazeeers/bypass-manager/internal/protocol"
)

const (
	uuidImportA = "11111111-1111-1111-1111-111111111111"
	uuidImportB = "22222222-2222-2222-2222-222222222222"
	uuidImportC = "33333333-3333-3333-3333-333333333333"
	uuidImportD = "44444444-4444-4444-4444-444444444444"
)

func vlessImport(uuid, fragment string) string {
	return "vless://" + uuid + "@example.com:443?security=tls&sni=example.com&type=ws&path=%2F#" + fragment
}

// importTestOutbound — outbound из ссылки тем же сериализованным видом,
// что использует nodeimport.Build (json.Marshal из Parsed.Outbound).
func importTestOutbound(t *testing.T, link string) json.RawMessage {
	t.Helper()
	p, err := links.ParseLink(link)
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(p.Outbound)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// importTestFingerprint — отпечаток outbound (канонический JSON, 16 символов):
// копия nodeimport.fingerprint для конструирования коллизий id в тестах.
func importTestFingerprint(t *testing.T, link string) string {
	t.Helper()
	var v any
	if err := json.Unmarshal(importTestOutbound(t, link), &v); err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])[:16]
}

// importTestNodeID — копия nodeimport.nodeID для конструирования коллизий.
func importTestNodeID(t *testing.T, protocolName, host string, port int) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("%s/%s/%d", protocolName, strings.ToLower(host), port)))
	return "node-" + hex.EncodeToString(sum[:10])
}

func writeImportNodes(t *testing.T, dir string, nodes map[string]component.Node) {
	t.Helper()
	full := filepath.Join(dir, "core-components")
	if err := os.MkdirAll(full, 0700); err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(nodes)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(full, "nodes.json"), b, 0600); err != nil {
		t.Fatal(err)
	}
}

func readImportNodes(t *testing.T, dir string) map[string]component.Node {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, "core-components", "nodes.json"))
	if err != nil {
		t.Fatal(err)
	}
	var nodes map[string]component.Node
	if err := json.Unmarshal(raw, &nodes); err != nil {
		t.Fatal(err)
	}
	return nodes
}

// importConflictBase — набор с коллизией: id и id+"-"+fp[:6] заняты узлами с
// другими отпечатками, поэтому импорт link даёт conflict (nodeimport
// разрешает коллизии отпечатком: тот же адрес с другими учётными данными —
// отдельный узел, конфликт — только при занятом идентификаторе-продолжении).
func importConflictBase(t *testing.T, link string) map[string]component.Node {
	t.Helper()
	id := importTestNodeID(t, "vless", "example.com", 443)
	fp := importTestFingerprint(t, link)
	return map[string]component.Node{
		id:                {Engine: "xray", Outbound: importTestOutbound(t, vlessImport(uuidImportA, "A"))},
		id + "-" + fp[:6]: {Engine: "xray", Outbound: importTestOutbound(t, vlessImport(uuidImportB, "B"))},
	}
}

func seedImportCatalog(t *testing.T, s *Server) int {
	t.Helper()
	if _, e := s.dispatch("settings.patch", map[string]any{
		"operation_id":        "ci-seed",
		"patch":               map[string]any{"catalog": map[string]any{"rev": json.Number("1"), "nodes": []any{map[string]any{"id": "n1", "name": "N1"}}}},
		"expected_config_rev": json.Number("0"),
	}); e != nil {
		t.Fatal(e)
	}
	if _, e := s.dispatch("connection.select", map[string]any{
		"operation_id": "ci-select", "node_id": "n1",
		"expected_config_rev": json.Number("1"), "catalog_rev": json.Number("1"),
	}); e != nil {
		t.Fatal(e)
	}
	return 2
}

// TestConnectionImportPreviewEmptySet — предпросмотр на пустом наборе:
// одна валидная ссылка — added 1, action add, id как у nodeimport; ничего
// не записано (nodes.json отсутствует, состояние не менялось).
func TestConnectionImportPreviewEmptySet(t *testing.T) {
	dir := t.TempDir()
	s, err := NewServer(dir)
	if err != nil {
		t.Fatal(err)
	}
	link := vlessImport(uuidImportA, "A")
	out, e := s.dispatch("connection.import.preview", map[string]any{"input": link})
	if e != nil {
		t.Fatal(e)
	}
	if intFromValue(out["added"]) != 1 || intFromValue(out["unchanged"]) != 0 || intFromValue(out["conflict"]) != 0 || intFromValue(out["invalid"]) != 0 {
		t.Fatalf("счётчики: %v", out)
	}
	entries, _ := out["entries"].([]any)
	if len(entries) != 1 {
		t.Fatalf("entries = %v", out["entries"])
	}
	entry, _ := entries[0].(map[string]any)
	if entry["action"] != nodeimport.ActionAdd || entry["message"] != "" {
		t.Fatalf("entry = %v", entry)
	}
	ref, err := nodeimport.Build(link, nodeimport.Base{Nodes: map[string]component.Node{}})
	if err != nil {
		t.Fatal(err)
	}
	if entry["id"] != ref.Entries[0].ID {
		t.Fatalf("id %v != %v", entry["id"], ref.Entries[0].ID)
	}
	if out["digest"] != importDigest(link) {
		t.Fatalf("digest = %v", out["digest"])
	}
	if intFromValue(out["config_rev"]) != 0 || intFromValue(out["catalog_rev"]) != 0 {
		t.Fatalf("ревизии: %v", out)
	}
	if _, err := os.Stat(filepath.Join(dir, "core-components", "nodes.json")); !os.IsNotExist(err) {
		t.Fatalf("nodes.json записан предпросмотром: %v", err)
	}
	st, err := s.store.Load()
	if err != nil {
		t.Fatal(err)
	}
	if st.Revision != 0 {
		t.Fatalf("состояние изменено: rev %d", st.Revision)
	}
}

// TestConnectionImportPreviewConflictAndUnchanged — конфликт занятых
// идентификаторов даёт conflict с безопасным сообщением; точный повтор —
// unchanged.
func TestConnectionImportPreviewConflictAndUnchanged(t *testing.T) {
	dir := t.TempDir()
	s, err := NewServer(dir)
	if err != nil {
		t.Fatal(err)
	}
	link := vlessImport(uuidImportC, "C")
	writeImportNodes(t, dir, importConflictBase(t, link))
	out, e := s.dispatch("connection.import.preview", map[string]any{"input": link})
	if e != nil {
		t.Fatal(e)
	}
	if intFromValue(out["conflict"]) != 1 || intFromValue(out["added"]) != 0 {
		t.Fatalf("счётчики: %v", out)
	}
	entries, _ := out["entries"].([]any)
	if len(entries) != 1 {
		t.Fatalf("entries = %v", out["entries"])
	}
	entry, _ := entries[0].(map[string]any)
	if entry["action"] != nodeimport.ActionConflict {
		t.Fatalf("action = %v", entry["action"])
	}
	msg, _ := entry["message"].(string)
	if msg == "" || strings.Contains(msg, uuidImportC) {
		t.Fatalf("message = %q", msg)
	}
	// Точный повтор существующего узла — unchanged.
	out, e = s.dispatch("connection.import.preview", map[string]any{"input": vlessImport(uuidImportA, "A")})
	if e != nil {
		t.Fatal(e)
	}
	if intFromValue(out["unchanged"]) != 1 || intFromValue(out["added"]) != 0 {
		t.Fatalf("повтор: %v", out)
	}
}

// TestConnectionImportPreviewInvalid — невалидная строка: invalid 1,
// предупреждения не содержат исходную ссылку.
func TestConnectionImportPreviewInvalid(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	link := vlessImport(uuidImportD, "D")
	out, e := s.dispatch("connection.import.preview", map[string]any{"input": "мусорная строка\n" + link})
	if e != nil {
		t.Fatal(e)
	}
	if intFromValue(out["invalid"]) != 1 || intFromValue(out["added"]) != 1 {
		t.Fatalf("счётчики: %v", out)
	}
	warnings, _ := out["warnings"].([]string)
	joined := strings.Join(warnings, "\n")
	if strings.Contains(joined, uuidImportD) || strings.Contains(joined, link) {
		t.Fatalf("предупреждение содержит ссылку: %q", joined)
	}
}

// TestConnectionImportCommitSuccess — подтверждение: nodes.json записан
// (читается component.Load), каталог в store rev+1, active_node сохранён,
// повтор с тем же operation_id не добавляет заново.
func TestConnectionImportCommitSuccess(t *testing.T) {
	dir := t.TempDir()
	s, err := NewServer(dir)
	if err != nil {
		t.Fatal(err)
	}
	seed, err := nodeimport.Build(vlessImport(uuidImportA, "A"), nodeimport.Base{Probe: "https://example.com/check"})
	if err != nil {
		t.Fatal(err)
	}
	writeImportNodes(t, dir, seed.Nodes)
	expected := seedImportCatalog(t, s)
	link := vlessImport(uuidImportB, "B")
	out, e := s.dispatch("connection.import.commit", map[string]any{
		"operation_id": "imp-1", "expected_config_rev": json.Number(fmtInt(expected)),
		"input": link, "digest": importDigest(link),
	})
	if e != nil {
		t.Fatal(e)
	}
	if out["state"] != "queued" || out["job_id"] == nil {
		t.Fatalf("ответ = %v", out)
	}
	job := waitJob(t, s, out["job_id"].(string))
	if job["state"] != "succeeded" {
		t.Fatalf("job = %v", job)
	}
	res, _ := job["result"].(map[string]any)
	if intFromValue(res["added"]) != 1 || intFromValue(res["unchanged"]) != 0 {
		t.Fatalf("result = %v", res)
	}
	if intFromValue(res["config_rev"]) != expected+1 || intFromValue(res["catalog_rev"]) != 2 {
		t.Fatalf("ревизии: %v", res)
	}
	nodesRes, _ := res["nodes"].([]any)
	if len(nodesRes) != 2 {
		t.Fatalf("каталог ответа: %v", res["nodes"])
	}
	entriesRes, _ := res["entries"].([]any)
	if len(entriesRes) != 1 {
		t.Fatalf("entries: %v", res["entries"])
	}
	entryRes, _ := entriesRes[0].(map[string]any)
	if entryRes["action"] != nodeimport.ActionAdd {
		t.Fatalf("entry = %v", entryRes)
	}
	// nodes.json на диске: оба узла читаются component.Load.
	full := filepath.Join(dir, "core-components")
	onDisk := readImportNodes(t, dir)
	if len(onDisk) != 2 {
		t.Fatalf("узлов на диске: %d", len(onDisk))
	}
	for id := range onDisk {
		if _, err := component.Load(full, id); err != nil {
			t.Fatalf("component.Load(%s): %v", id, err)
		}
	}
	// active_node не потерян, каталог в store обновлён.
	active, _, _ := nodeState(t, s)
	if active != "n1" {
		t.Fatalf("active_node = %v", active)
	}
	cn, e := s.dispatch("connection.nodes", nil)
	if e != nil {
		t.Fatal(e)
	}
	if intFromValue(cn["catalog_rev"]) != 2 || len(cn["nodes"].([]any)) != 2 {
		t.Fatalf("connection.nodes = %v", cn)
	}
	// Повтор с тем же operation_id — прежний ответ, набор не растёт.
	again, e := s.dispatch("connection.import.commit", map[string]any{
		"operation_id": "imp-1", "expected_config_rev": json.Number(fmtInt(expected)),
		"input": link, "digest": importDigest(link),
	})
	if e != nil {
		t.Fatal(e)
	}
	if again["job_id"] != out["job_id"] {
		t.Fatalf("повтор: %v vs %v", again, out)
	}
	if len(readImportNodes(t, dir)) != 2 {
		t.Fatal("повтор добавил узлы заново")
	}
}

// TestConnectionImportCommitValidation — неверный digest — INVALID_PARAMS
// («вход изменился после предпросмотра»), устаревшая ревизия —
// STALE_REVISION; ни то ни другое не ставит задание.
func TestConnectionImportCommitValidation(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	link := vlessImport(uuidImportA, "A")
	if _, e := s.dispatch("connection.import.commit", map[string]any{
		"operation_id": "imp-bad", "expected_config_rev": json.Number("0"),
		"input": link, "digest": "0000",
	}); e == nil || e.Kind != protocol.KindInvalidParams {
		t.Fatalf("неверный digest: %v", e)
	}
	if _, e := s.dispatch("connection.import.commit", map[string]any{
		"operation_id": "imp-stale", "expected_config_rev": json.Number("9"),
		"input": link, "digest": importDigest(link),
	}); e == nil || e.Kind != protocol.KindStaleRevision {
		t.Fatalf("устаревшая ревизия: %v", e)
	}
	if len(s.jobsQueue.List("", 10)) != 0 {
		t.Fatal("задание поставлено при отказе валидации")
	}
}

// TestConnectionImportCommitConflictKeepsState — конфликт: задание падает с
// понятной ошибкой, nodes.json и состояние не изменены.
func TestConnectionImportCommitConflictKeepsState(t *testing.T) {
	dir := t.TempDir()
	s, err := NewServer(dir)
	if err != nil {
		t.Fatal(err)
	}
	link := vlessImport(uuidImportC, "C")
	before := importConflictBase(t, link)
	writeImportNodes(t, dir, before)
	out, e := s.dispatch("connection.import.commit", map[string]any{
		"operation_id": "imp-conf", "expected_config_rev": json.Number("0"),
		"input": link, "digest": importDigest(link),
	})
	if e != nil {
		t.Fatal(e)
	}
	job := waitJob(t, s, out["job_id"].(string))
	if job["state"] != "failed" {
		t.Fatalf("job = %v", job)
	}
	errStr, _ := job["error"].(string)
	if !strings.Contains(errStr, "конфликт 1") || !strings.Contains(errStr, "каталог не изменён") {
		t.Fatalf("error = %q", errStr)
	}
	after := readImportNodes(t, dir)
	if len(after) != len(before) {
		t.Fatalf("nodes.json изменён: %d vs %d", len(after), len(before))
	}
	for id, node := range before {
		if string(after[id].Outbound) != string(node.Outbound) {
			t.Fatalf("узел %q изменён", id)
		}
	}
	st, err := s.store.Load()
	if err != nil {
		t.Fatal(err)
	}
	if st.Revision != 0 {
		t.Fatalf("состояние изменено: rev %d", st.Revision)
	}
}
