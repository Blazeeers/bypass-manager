package daemon

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/protocol"
)

// Тесты API управления подписками (§3.3, экран 06): subscriptions.list/
// refresh/patch/remove. URL в ответах не раскрывается (только host),
// выключенная запись пропускается циклом и даёт next_fetch_at=0,
// ручное обновление — то же, что и в цикле.

func subExpectedID(t *testing.T, rawURL string) string {
	t.Helper()
	sum := sha256.Sum256([]byte(rawURL))
	return hex.EncodeToString(sum[:])[:16]
}

func subFalse() *bool {
	v := false
	return &v
}

func subListItems(t *testing.T, out map[string]any) []map[string]any {
	t.Helper()
	items, ok := out["subscriptions"].([]any)
	if !ok {
		t.Fatalf("subscriptions = %v", out["subscriptions"])
	}
	res := make([]map[string]any, 0, len(items))
	for _, item := range items {
		obj, ok := item.(map[string]any)
		if !ok {
			t.Fatalf("запись = %v", item)
		}
		res = append(res, obj)
	}
	return res
}

func subNoURLInResult(t *testing.T, out map[string]any, rawURL string) {
	t.Helper()
	raw, err := json.Marshal(out)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), rawURL) {
		t.Fatalf("ответ содержит URL: %s", raw)
	}
}

// TestSubscriptionsListEmpty — пустой список: [].
func TestSubscriptionsListEmpty(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	out, e := s.dispatch("subscriptions.list", map[string]any{})
	if e != nil {
		t.Fatal(e)
	}
	items := subListItems(t, out)
	if len(items) != 0 {
		t.Fatalf("subscriptions = %v", items)
	}
}

// TestSubscriptionsListOldRecord — старая запись (без id/enabled): id
// вычислен и сохранён, enabled=true, next_fetch_at = added_at + интервал,
// URL в ответе отсутствует (только host).
func TestSubscriptionsListOldRecord(t *testing.T) {
	dir := t.TempDir()
	s, err := NewServer(dir)
	if err != nil {
		t.Fatal(err)
	}
	srv, _ := subServer(t, subBody(vlessImport(uuidImportA, "A")))
	added := time.Now().Unix() - 3600
	writeSubRecords(t, dir, []subRecord{{URL: srv.URL, Name: "127.0.0.1", AddedAt: added, LastStatus: "ok", LastFetchAt: added}})
	out, e := s.dispatch("subscriptions.list", map[string]any{})
	if e != nil {
		t.Fatal(e)
	}
	items := subListItems(t, out)
	if len(items) != 1 {
		t.Fatalf("записей = %d", len(items))
	}
	item := items[0]
	if item["id"] != subExpectedID(t, srv.URL) {
		t.Fatalf("id = %v", item["id"])
	}
	if item["enabled"] != true || item["host"] != "127.0.0.1" {
		t.Fatalf("запись = %v", item)
	}
	if int64FromAny(t, item["next_fetch_at"]) != added+6*3600 {
		t.Fatalf("next_fetch_at = %v", item["next_fetch_at"])
	}
	if intFromValue(item["interval_hours"]) != 6 {
		t.Fatalf("interval_hours = %v", item["interval_hours"])
	}
	subNoURLInResult(t, out, srv.URL)
	// ID сохранены в файле.
	records := readSubRecords(t, dir)
	if records[0].ID == "" {
		t.Fatalf("id не сохранены: %+v", records[0])
	}
}

func int64FromAny(t *testing.T, v any) int64 {
	t.Helper()
	switch n := v.(type) {
	case int64:
		return n
	case int:
		return int64(n)
	case float64:
		return int64(n)
	case json.Number:
		i, err := n.Int64()
		if err != nil {
			t.Fatal(err)
		}
		return i
	}
	t.Fatalf("число = %v (%T)", v, v)
	return 0
}

// TestSubscriptionsRefreshManual — ручное обновление без id: запись
// обновлена как в цикле (новый узел, пропавший помечен), ok=true.
func TestSubscriptionsRefreshManual(t *testing.T) {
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
	res, e := s.dispatch("subscriptions.refresh", map[string]any{})
	if e != nil {
		t.Fatal(e)
	}
	if res["ok"] != true {
		t.Fatalf("ok = %v", res["ok"])
	}
	items := subListItems(t, res)
	if len(items) != 1 || intFromValue(items[0]["node_count"]) != 1 || intFromValue(items[0]["missing_count"]) != 1 {
		t.Fatalf("запись = %v", items)
	}
	idA := importTestNodeID(t, "vless", "example.com", 443)
	idB := importTestNodeID(t, "vless", "example.org", 443)
	records := readSubRecords(t, dir)
	if len(records[0].NodeIDs) != 1 || records[0].NodeIDs[0] != idB {
		t.Fatalf("node_ids = %v", records[0].NodeIDs)
	}
	if len(records[0].MissingNodeIDs) != 1 || records[0].MissingNodeIDs[0] != idA {
		t.Fatalf("missing_node_ids = %v", records[0].MissingNodeIDs)
	}
	if records[0].LastStatus != "ok" || records[0].LastFetchAt == 0 {
		t.Fatalf("запись = %+v", records[0])
	}
	subNoURLInResult(t, res, srv.URL)
}

// TestSubscriptionsRefreshByID — обновление по id (в т.ч. выключенной
// записи); неизвестный id — ошибка в стиле остальных методов.
func TestSubscriptionsRefreshByID(t *testing.T) {
	dir := t.TempDir()
	s, err := NewServer(dir)
	if err != nil {
		t.Fatal(err)
	}
	srv, set := subServer(t, subBody(vlessImport(uuidImportA, "A")))
	now := time.Now().Unix()
	writeSubRecords(t, dir, []subRecord{
		{ID: "sub-a", URL: srv.URL, Name: "A", AddedAt: now, Enabled: subFalse()},
	})
	// Выключенную запись с id обновить можно.
	set(subBody(vlessImportHost(uuidImportB, "example.org", "B")), http.StatusOK)
	res, e := s.dispatch("subscriptions.refresh", map[string]any{"id": "sub-a"})
	if e != nil {
		t.Fatal(e)
	}
	if res["ok"] != true {
		t.Fatalf("ok = %v", res["ok"])
	}
	records := readSubRecords(t, dir)
	if records[0].LastStatus != "ok" || records[0].LastFetchAt == 0 {
		t.Fatalf("запись = %+v", records[0])
	}
	if _, e := s.dispatch("subscriptions.refresh", map[string]any{"id": "нет-такой"}); e == nil || e.Kind != protocol.KindInvalidParams {
		t.Fatalf("неизвестный id = %v", e)
	}
}

// TestSubscriptionsRefreshErrorKeepsSet — ошибка обновления: ok=false,
// last_status=error/last_error, рабочий набор узлов сохранён.
func TestSubscriptionsRefreshErrorKeepsSet(t *testing.T) {
	dir := t.TempDir()
	s, err := NewServer(dir)
	if err != nil {
		t.Fatal(err)
	}
	srv, set := subServer(t, subBody(vlessImport(uuidImportA, "A")))
	now := time.Now().Unix()
	idA := importTestNodeID(t, "vless", "example.com", 443)
	writeSubRecords(t, dir, []subRecord{
		{ID: "sub-a", URL: srv.URL, Name: "A", AddedAt: now, LastStatus: "ok", LastFetchAt: now, NodeIDs: []string{idA}},
	})
	set("", http.StatusInternalServerError)
	res, e := s.dispatch("subscriptions.refresh", map[string]any{})
	if e != nil {
		t.Fatal(e)
	}
	if res["ok"] != false {
		t.Fatalf("ok = %v", res["ok"])
	}
	records := readSubRecords(t, dir)
	if records[0].LastStatus != "error" || !strings.Contains(records[0].LastError, "500") {
		t.Fatalf("запись = %+v", records[0])
	}
	if len(records[0].NodeIDs) != 1 || records[0].NodeIDs[0] != idA {
		t.Fatalf("набор узлов изменён: %v", records[0].NodeIDs)
	}
	subNoURLInResult(t, res, srv.URL)
}

// TestSubscriptionsPatch — name обрезается и ограничивается 120 символами,
// interval_hours 1..168, enabled=false: next_fetch_at=0 и цикл пропускает.
func TestSubscriptionsPatch(t *testing.T) {
	dir := t.TempDir()
	s, err := NewServer(dir)
	if err != nil {
		t.Fatal(err)
	}
	srv, _ := subServer(t, subBody(vlessImport(uuidImportA, "A")))
	now := time.Now().Unix()
	writeSubRecords(t, dir, []subRecord{
		{ID: "sub-a", URL: srv.URL, Name: "A", AddedAt: now, LastStatus: "ok", LastFetchAt: now},
	})
	res, e := s.dispatch("subscriptions.patch", map[string]any{"id": "sub-a", "name": "  Мой сайт  ", "interval_hours": json.Number("12")})
	if e != nil {
		t.Fatal(e)
	}
	items := subListItems(t, res)
	if items[0]["name"] != "Мой сайт" || intFromValue(items[0]["interval_hours"]) != 12 {
		t.Fatalf("запись = %v", items[0])
	}
	if int64FromAny(t, items[0]["next_fetch_at"]) != now+12*3600 {
		t.Fatalf("next_fetch_at = %v", items[0]["next_fetch_at"])
	}
	// Границы интервала.
	if _, e := s.dispatch("subscriptions.patch", map[string]any{"id": "sub-a", "interval_hours": json.Number("0")}); e == nil || e.Kind != protocol.KindInvalidParams {
		t.Fatalf("interval=0: %v", e)
	}
	if _, e := s.dispatch("subscriptions.patch", map[string]any{"id": "sub-a", "interval_hours": json.Number("169")}); e == nil || e.Kind != protocol.KindInvalidParams {
		t.Fatalf("interval=169: %v", e)
	}
	// Пустое имя допустимо — показывается host.
	if _, e := s.dispatch("subscriptions.patch", map[string]any{"id": "sub-a", "name": "   "}); e != nil {
		t.Fatal(e)
	}
	items = subListItems(t, mustDispatch(t, s, "subscriptions.list"))
	if items[0]["name"] != "127.0.0.1" {
		t.Fatalf("name = %v", items[0]["name"])
	}
	// Длина имени.
	long := strings.Repeat("я", 121)
	if _, e := s.dispatch("subscriptions.patch", map[string]any{"id": "sub-a", "name": long}); e == nil || e.Kind != protocol.KindInvalidParams {
		t.Fatalf("длинное имя: %v", e)
	}
	// Выключение: next_fetch_at=0, цикл пропускает запись.
	if _, e := s.dispatch("subscriptions.patch", map[string]any{"id": "sub-a", "enabled": false}); e != nil {
		t.Fatal(e)
	}
	items = subListItems(t, mustDispatch(t, s, "subscriptions.list"))
	if items[0]["enabled"] != false || int64FromAny(t, items[0]["next_fetch_at"]) != 0 {
		t.Fatalf("запись = %v", items[0])
	}
	// Цикл: включённая запись (старый формат без enabled) обновляется,
	// выключенная (enabled=false) — пропускается.
	srv2, _ := subServer(t, subBody(vlessImportHost(uuidImportB, "example.org", "B")))
	writeSubRecords(t, dir, []subRecord{
		{ID: "old", URL: srv.URL, Name: "A", AddedAt: now},
		{ID: "off", URL: srv2.URL, Name: "B", AddedAt: now, Enabled: subFalse()},
	})
	s.refreshDueSubscriptions(context.Background())
	records := readSubRecords(t, dir)
	if records[0].LastStatus != "ok" || records[0].LastFetchAt == 0 {
		t.Fatalf("включённая запись не обновлена: %+v", records[0])
	}
	if records[1].LastFetchAt != 0 {
		t.Fatalf("выключенная запись обновлена: %+v", records[1])
	}
	// Неизвестный id.
	if _, e := s.dispatch("subscriptions.patch", map[string]any{"id": "нет-такой"}); e == nil || e.Kind != protocol.KindInvalidParams {
		t.Fatalf("неизвестный id: %v", e)
	}
}

func mustDispatch(t *testing.T, s *Server, method string) map[string]any {
	t.Helper()
	out, e := s.dispatch(method, map[string]any{})
	if e != nil {
		t.Fatal(e)
	}
	return out
}

// TestSubscriptionsRemove — удаление записи: узлы nodes.json и каталог
// остаются (ручные), список без записи.
func TestSubscriptionsRemove(t *testing.T) {
	dir := t.TempDir()
	s, err := NewServer(dir)
	if err != nil {
		t.Fatal(err)
	}
	srv, _ := subServer(t, subBody(vlessImport(uuidImportA, "A")))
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
	records := readSubRecords(t, dir)
	id := records[0].ID
	res, e := s.dispatch("subscriptions.remove", map[string]any{"id": id})
	if e != nil {
		t.Fatal(e)
	}
	if res["ok"] != true {
		t.Fatalf("ok = %v", res["ok"])
	}
	if len(subListItems(t, res)) != 0 {
		t.Fatalf("список = %v", res["subscriptions"])
	}
	if len(readSubRecords(t, dir)) != 0 {
		t.Fatal("запись не удалена из файла")
	}
	// Узлы и каталог на месте.
	if len(readImportNodes(t, dir)) != 1 {
		t.Fatal("узлы удалены вместе с записью")
	}
	cn, e := s.dispatch("connection.nodes", nil)
	if e != nil {
		t.Fatal(e)
	}
	if intFromValue(cn["catalog_rev"]) != 1 {
		t.Fatalf("каталог изменён: %v", cn)
	}
	if _, e := s.dispatch("subscriptions.remove", map[string]any{"id": id}); e == nil || e.Kind != protocol.KindInvalidParams {
		t.Fatalf("повторное удаление: %v", e)
	}
}