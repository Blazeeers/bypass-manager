package daemon

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/kernel/subscriptions"
	"github.com/Blazeeers/bypass-manager/internal/nodeimport"
)

// Тесты импорта HTTPS-подписок (§3.3): предпросмотр по URL (httptest),
// commit с записью subscriptions.json, автообновление с слиянием
// (новый узел, пропавший помечен, активный не сменился), ошибка обновления
// не трогает набор узлов.

func vlessImportHost(uuid, host, fragment string) string {
	return "vless://" + uuid + "@" + host + ":443?security=tls&sni=" + host + "&type=ws&path=%2F#" + fragment
}

// subServer — сервер с переключаемым телом (смена ответа между шагами).
func subServer(t *testing.T, initial string) (*httptest.Server, func(string, int)) {
	t.Helper()
	var mu sync.Mutex
	cur := initial
	code := 200
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		body, st := cur, code
		mu.Unlock()
		if st != 200 {
			w.WriteHeader(st)
			return
		}
		w.Header().Set("Content-Type", "text/plain")
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	set := func(body string, st int) {
		mu.Lock()
		cur, code = body, st
		mu.Unlock()
	}
	return srv, set
}

func subBody(links ...string) string { return strings.Join(links, "\n") }

func writeSubRecords(t *testing.T, dir string, records []subRecord) {
	t.Helper()
	b, err := json.Marshal(records)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "subscriptions.json"), b, 0600); err != nil {
		t.Fatal(err)
	}
}

func readSubRecords(t *testing.T, dir string) []subRecord {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, "subscriptions.json"))
	if err != nil {
		t.Fatal(err)
	}
	var records []subRecord
	if err := json.Unmarshal(raw, &records); err != nil {
		t.Fatal(err)
	}
	return records
}

func hasSubRecord(t *testing.T, dir string) bool {
	t.Helper()
	_, err := os.Stat(filepath.Join(dir, "subscriptions.json"))
	return err == nil
}

// TestSubscriptionPreviewPlain — предпросмотр подписки (текст): ok,
// кандидаты с id/именем/протоколом/endpoint; ничего не записано.
func TestSubscriptionPreviewPlain(t *testing.T) {
	linkA := vlessImport(uuidImportA, "A")
	linkB := vlessImportHost(uuidImportB, "example.org", "B")
	srv, _ := subServer(t, subBody(linkA, linkB))
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	out, e := s.dispatch("connection.import.preview", map[string]any{"input": srv.URL})
	if e != nil {
		t.Fatal(e)
	}
	if out["ok"] != true {
		t.Fatalf("ok = %v (error %v)", out["ok"], out["error"])
	}
	if intFromValue(out["added"]) != 2 {
		t.Fatalf("added = %v", out["added"])
	}
	entries, _ := out["entries"].([]any)
	if len(entries) != 2 {
		t.Fatalf("entries = %v", out["entries"])
	}
	entry, _ := entries[0].(map[string]any)
	if entry["protocol"] != "vless" || entry["action"] != nodeimport.ActionAdd {
		t.Fatalf("entry = %v", entry)
	}
	id, _ := entry["id"].(string)
	if entry["endpoint"] != "external:"+id || entry["name"] != "A" {
		t.Fatalf("entry = %v", entry)
	}
	if out["digest"] != importDigest(srv.URL) {
		t.Fatalf("digest = %v", out["digest"])
	}
	// Предпросмотр не записывает: ни узлов, ни подписки, ни состояния.
	dir := s.dataDir
	if _, err := os.Stat(filepath.Join(dir, "core-components", "nodes.json")); !os.IsNotExist(err) {
		t.Fatalf("nodes.json записан предпросмотром: %v", err)
	}
	if hasSubRecord(t, dir) {
		t.Fatal("subscriptions.json записан предпросмотром")
	}
	st, err := s.store.Load()
	if err != nil {
		t.Fatal(err)
	}
	if st.Revision != 0 {
		t.Fatalf("состояние изменено: rev %d", st.Revision)
	}
}

// TestSubscriptionPreviewBase64 — тело подписки в base64 декодировано.
func TestSubscriptionPreviewBase64(t *testing.T) {
	linkA := vlessImport(uuidImportA, "A")
	linkB := vlessImportHost(uuidImportB, "example.org", "B")
	body := base64.StdEncoding.EncodeToString([]byte(subBody(linkA, linkB)))
	srv, _ := subServer(t, body)
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	out, e := s.dispatch("connection.import.preview", map[string]any{"input": srv.URL})
	if e != nil {
		t.Fatal(e)
	}
	if out["ok"] != true || intFromValue(out["added"]) != 2 {
		t.Fatalf("ok=%v added=%v error=%v", out["ok"], out["added"], out["error"])
	}
}

// TestSubscriptionPreviewHTMLError — HTML вместо подписки: ok=false,
// понятный класс, процесс не падает.
func TestSubscriptionPreviewHTMLError(t *testing.T) {
	srv, set := subServer(t, "")
	set("<html><body>Страница входа</body></html>", http.StatusOK)
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	out, e := s.dispatch("connection.import.preview", map[string]any{"input": srv.URL})
	if e != nil {
		t.Fatal(e)
	}
	if out["ok"] != false {
		t.Fatalf("ok = %v", out["ok"])
	}
	msg, _ := out["error"].(string)
	if !strings.Contains(msg, "HTML") {
		t.Fatalf("error = %q", msg)
	}
	if strings.Contains(msg, srv.URL) {
		t.Fatalf("error содержит URL: %q", msg)
	}
}

// TestSubscriptionPreview401 — 401: отдельный класс, ok=false.
func TestSubscriptionPreview401(t *testing.T) {
	srv, set := subServer(t, "")
	set("", http.StatusUnauthorized)
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	out, e := s.dispatch("connection.import.preview", map[string]any{"input": srv.URL})
	if e != nil {
		t.Fatal(e)
	}
	if out["ok"] != false {
		t.Fatalf("ok = %v", out["ok"])
	}
	msg, _ := out["error"].(string)
	if !strings.Contains(msg, "401") {
		t.Fatalf("error = %q", msg)
	}
}

// TestSubscriptionPreviewEmpty — пустой ответ и ответ без ссылок:
// понятные классы, ok=false.
func TestSubscriptionPreviewEmpty(t *testing.T) {
	cases := map[string]string{
		"пустое тело":     "",
		"тело без ссылок": "мусор без ссылок",
	}
	for name, body := range cases {
		srv, set := subServer(t, "")
		set(body, http.StatusOK)
		s, err := NewServer(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		out, e := s.dispatch("connection.import.preview", map[string]any{"input": srv.URL})
		if e != nil {
			t.Fatal(e)
		}
		if out["ok"] != false {
			t.Fatalf("%s: ok = %v", name, out["ok"])
		}
		msg, _ := out["error"].(string)
		if msg == "" {
			t.Fatalf("%s: пустой error", name)
		}
	}
}

// TestSubscriptionPreviewTimeout — тайм-аут загрузки: класс, ok=false.
func TestSubscriptionPreviewTimeout(t *testing.T) {
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(2 * time.Second)
	}))
	defer slow.Close()
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s.SetSubscriptionFetcher(&subscriptions.HTTPFetcher{Timeout: 100 * time.Millisecond})
	out, e := s.dispatch("connection.import.preview", map[string]any{"input": slow.URL})
	if e != nil {
		t.Fatal(e)
	}
	if out["ok"] != false {
		t.Fatalf("ok = %v", out["ok"])
	}
	msg, _ := out["error"].(string)
	if !strings.Contains(msg, "тайм-аут") {
		t.Fatalf("error = %q", msg)
	}
}

// TestSubscriptionCommitSavesRecord — commit подписки: запись в
// subscriptions.json (url, name, added_at, node_ids, last_status), узлы в
// nodes.json и каталоге; журнал и ответ — без URL.
func TestSubscriptionCommitSavesRecord(t *testing.T) {
	dir := t.TempDir()
	s, err := NewServer(dir)
	if err != nil {
		t.Fatal(err)
	}
	linkA := vlessImport(uuidImportA, "A")
	srv, _ := subServer(t, subBody(linkA))
	out, e := s.dispatch("connection.import.commit", map[string]any{
		"operation_id": "sub-1", "expected_config_rev": json.Number("0"),
		"input": srv.URL, "digest": importDigest(srv.URL),
	})
	if e != nil {
		t.Fatal(e)
	}
	job := waitJob(t, s, out["job_id"].(string))
	if job["state"] != "succeeded" {
		t.Fatalf("job = %v", job)
	}
	res, _ := job["result"].(map[string]any)
	if intFromValue(res["added"]) != 1 {
		t.Fatalf("result = %v", res)
	}
	records := readSubRecords(t, dir)
	if len(records) != 1 {
		t.Fatalf("записей = %d", len(records))
	}
	rec := records[0]
	if rec.URL != srv.URL || rec.LastStatus != "ok" || rec.LastError != "" {
		t.Fatalf("запись = %+v", rec)
	}
	if rec.Name != "127.0.0.1" || rec.AddedAt == 0 || rec.LastFetchAt == 0 {
		t.Fatalf("запись = %+v", rec)
	}
	idA := importTestNodeID(t, "vless", "example.com", 443)
	if len(rec.NodeIDs) != 1 || rec.NodeIDs[0] != idA {
		t.Fatalf("node_ids = %v", rec.NodeIDs)
	}
	if len(readImportNodes(t, dir)) != 1 {
		t.Fatal("узлы не записаны")
	}
	cn, e := s.dispatch("connection.nodes", nil)
	if e != nil {
		t.Fatal(e)
	}
	if intFromValue(cn["catalog_rev"]) != 1 {
		t.Fatalf("connection.nodes = %v", cn)
	}
	// Журнал операций: URL подписки не попадает.
	entries, err := s.journal.ReadLast(10)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if raw, _ := json.Marshal(entry); strings.Contains(string(raw), srv.URL) {
			t.Fatalf("журнал содержит URL: %v", entry)
		}
	}
}

// TestSubscriptionRefreshMerge — автообновление: новый узел добавлен,
// пропавший помечен (не удалён из набора), активный узел не сменился.
func TestSubscriptionRefreshMerge(t *testing.T) {
	dir := t.TempDir()
	s, err := NewServer(dir)
	if err != nil {
		t.Fatal(err)
	}
	linkA := vlessImport(uuidImportA, "A")
	linkB := vlessImportHost(uuidImportB, "example.org", "B")
	srv, set := subServer(t, subBody(linkA))
	out, e := s.dispatch("connection.import.commit", map[string]any{
		"operation_id": "sub-1", "expected_config_rev": json.Number("0"),
		"input": srv.URL, "digest": importDigest(srv.URL),
	})
	if e != nil {
		t.Fatal(e)
	}
	job := waitJob(t, s, out["job_id"].(string))
	if job["state"] != "succeeded" {
		t.Fatalf("job = %v", job)
	}
	idA := importTestNodeID(t, "vless", "example.com", 443)
	if _, e := s.dispatch("connection.select", map[string]any{
		"operation_id": "sub-sel", "node_id": idA,
		"expected_config_rev": json.Number("1"), "catalog_rev": json.Number("1"),
	}); e != nil {
		t.Fatal(e)
	}
	// Подписка изменилась: узел A исчез, появился B.
	set(subBody(linkB), http.StatusOK)
	records := readSubRecords(t, dir)
	if err := s.refreshSubscription(context.Background(), &records[0]); err != nil {
		t.Fatal(err)
	}
	if err := s.saveSubscriptions(records); err != nil {
		t.Fatal(err)
	}
	idB := importTestNodeID(t, "vless", "example.org", 443)
	records = readSubRecords(t, dir)
	if len(records[0].NodeIDs) != 1 || records[0].NodeIDs[0] != idB {
		t.Fatalf("node_ids = %v", records[0].NodeIDs)
	}
	if len(records[0].MissingNodeIDs) != 1 || records[0].MissingNodeIDs[0] != idA {
		t.Fatalf("missing_node_ids = %v", records[0].MissingNodeIDs)
	}
	if records[0].LastStatus != "ok" || records[0].LastError != "" {
		t.Fatalf("запись = %+v", records[0])
	}
	// Пропавший узел не удалён из набора; новый добавлен.
	onDisk := readImportNodes(t, dir)
	if len(onDisk) != 2 {
		t.Fatalf("узлов на диске: %d", len(onDisk))
	}
	if _, ok := onDisk[idA]; !ok {
		t.Fatal("пропавший узел удалён из набора")
	}
	// Каталог дополнен, активный узел не сменился.
	cn, e := s.dispatch("connection.nodes", nil)
	if e != nil {
		t.Fatal(e)
	}
	if intFromValue(cn["catalog_rev"]) != 2 || len(cn["nodes"].([]any)) != 2 {
		t.Fatalf("connection.nodes = %v", cn)
	}
	active, _, _ := nodeState(t, s)
	if active != idA {
		t.Fatalf("active_node = %v, хотим %v", active, idA)
	}
}

// TestSubscriptionRefreshErrorKeepsNodes — ошибка обновления (500):
// last_status/last_error записаны, набор узлов и каталог прежние.
func TestSubscriptionRefreshErrorKeepsNodes(t *testing.T) {
	dir := t.TempDir()
	s, err := NewServer(dir)
	if err != nil {
		t.Fatal(err)
	}
	linkA := vlessImport(uuidImportA, "A")
	srv, set := subServer(t, subBody(linkA))
	out, e := s.dispatch("connection.import.commit", map[string]any{
		"operation_id": "sub-1", "expected_config_rev": json.Number("0"),
		"input": srv.URL, "digest": importDigest(srv.URL),
	})
	if e != nil {
		t.Fatal(e)
	}
	if job := waitJob(t, s, out["job_id"].(string)); job["state"] != "succeeded" {
		t.Fatalf("job = %v", job)
	}
	set("", http.StatusInternalServerError)
	records := readSubRecords(t, dir)
	err = s.refreshSubscription(context.Background(), &records[0])
	if err == nil || !strings.Contains(err.Error(), "500") {
		t.Fatalf("ожидался класс статуса 500: %v", err)
	}
	if err := s.saveSubscriptions(records); err != nil {
		t.Fatal(err)
	}
	records = readSubRecords(t, dir)
	if records[0].LastStatus != "error" || !strings.Contains(records[0].LastError, "500") {
		t.Fatalf("запись = %+v", records[0])
	}
	if len(records[0].NodeIDs) != 1 {
		t.Fatalf("node_ids изменены: %v", records[0].NodeIDs)
	}
	if len(readImportNodes(t, dir)) != 1 {
		t.Fatal("набор узлов изменён ошибкой обновления")
	}
	st, err := s.store.Load()
	if err != nil {
		t.Fatal(err)
	}
	if catalog, _ := st.Data["catalog"].(map[string]any); intFromValue(catalog["rev"]) != 1 {
		t.Fatalf("каталог изменён: %v", st.Data["catalog"])
	}
}

// TestSubscriptionRefreshDue — такт автообновления: запись без успеха
// (last_fetch_at=0) обновляется, свежая — пропускается.
func TestSubscriptionRefreshDue(t *testing.T) {
	dir := t.TempDir()
	s, err := NewServer(dir)
	if err != nil {
		t.Fatal(err)
	}
	linkA := vlessImport(uuidImportA, "A")
	srvA, _ := subServer(t, subBody(linkA))
	linkB := vlessImportHost(uuidImportB, "example.org", "B")
	srvB, _ := subServer(t, subBody(linkB))
	now := time.Now().Unix()
	writeSubRecords(t, dir, []subRecord{
		{URL: srvA.URL, LastFetchAt: 0},
		{URL: srvB.URL, LastFetchAt: now, LastStatus: "ok"},
	})
	s.refreshDueSubscriptions(context.Background())
	records := readSubRecords(t, dir)
	if len(records) != 2 {
		t.Fatalf("записей = %d", len(records))
	}
	if records[0].LastStatus != "ok" || records[0].LastFetchAt == 0 {
		t.Fatalf("due-запись не обновлена: %+v", records[0])
	}
	if records[1].LastFetchAt != now {
		t.Fatalf("свежая запись обновлена: %+v", records[1])
	}
}

// TestSubscriptionManualRefreshViaCommit — ручное обновление существующим
// методом: повторный commit тем же URL обновляет запись и набор узлов.
func TestSubscriptionManualRefreshViaCommit(t *testing.T) {
	dir := t.TempDir()
	s, err := NewServer(dir)
	if err != nil {
		t.Fatal(err)
	}
	linkA := vlessImport(uuidImportA, "A")
	linkB := vlessImportHost(uuidImportB, "example.org", "B")
	srv, set := subServer(t, subBody(linkA))
	out, e := s.dispatch("connection.import.commit", map[string]any{
		"operation_id": "sub-1", "expected_config_rev": json.Number("0"),
		"input": srv.URL, "digest": importDigest(srv.URL),
	})
	if e != nil {
		t.Fatal(e)
	}
	if job := waitJob(t, s, out["job_id"].(string)); job["state"] != "succeeded" {
		t.Fatalf("job = %v", job)
	}
	set(subBody(linkB), http.StatusOK)
	out, e = s.dispatch("connection.import.commit", map[string]any{
		"operation_id": "sub-2", "expected_config_rev": json.Number("1"),
		"input": srv.URL, "digest": importDigest(srv.URL),
	})
	if e != nil {
		t.Fatal(e)
	}
	job := waitJob(t, s, out["job_id"].(string))
	if job["state"] != "succeeded" {
		t.Fatalf("job = %v", job)
	}
	idA := importTestNodeID(t, "vless", "example.com", 443)
	idB := importTestNodeID(t, "vless", "example.org", 443)
	records := readSubRecords(t, dir)
	if len(records) != 1 {
		t.Fatalf("записей = %d (дубль URL не слит)", len(records))
	}
	if len(records[0].NodeIDs) != 1 || records[0].NodeIDs[0] != idB {
		t.Fatalf("node_ids = %v", records[0].NodeIDs)
	}
	if len(records[0].MissingNodeIDs) != 1 || records[0].MissingNodeIDs[0] != idA {
		t.Fatalf("missing_node_ids = %v", records[0].MissingNodeIDs)
	}
	onDisk := readImportNodes(t, dir)
	if len(onDisk) != 2 {
		t.Fatalf("узлов на диске: %d", len(onDisk))
	}
	if _, ok := onDisk[idA]; !ok {
		t.Fatal("пропавший узел удалён")
	}
}
