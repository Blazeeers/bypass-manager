package daemon

import (
	"crypto/ed25519"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/domain/servicecatalog"
	"github.com/Blazeeers/bypass-manager/internal/protocol"
)

// testCatalogPublisher — тестовый издатель для daemon-тестов: ключ
// детерминирован от seed и пишется только во временный data-dir.
func testCatalogPublisher(t *testing.T, s *Server, keyID string) ed25519.PrivateKey {
	t.Helper()
	seed := make([]byte, ed25519.SeedSize)
	for i := range seed {
		seed[i] = byte(0x40 + i)
	}
	priv := ed25519.NewKeyFromSeed(seed)
	pub := priv.Public().(ed25519.PublicKey)
	writeCatalogKeys(t, s.dataDir, map[string]ed25519.PublicKey{keyID: pub})
	return priv
}

func writeCatalogKeys(t *testing.T, dataDir string, keys map[string]ed25519.PublicKey) {
	t.Helper()
	type entry struct {
		KeyID     string `json:"key_id"`
		PublicKey string `json:"public_key"`
	}
	doc := struct {
		Keys []entry `json:"keys"`
	}{}
	for id, pub := range keys {
		doc.Keys = append(doc.Keys, entry{KeyID: id, PublicKey: hex.EncodeToString(pub)})
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataDir, ServiceCatalogKeysFile), raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

func packageParam(t *testing.T, payload any, version int, publisher, revision, keyID string, priv ed25519.PrivateKey) map[string]any {
	t.Helper()
	raw, err := servicecatalog.BuildPackage(payload, version, publisher, revision, keyID, priv)
	if err != nil {
		t.Fatal(err)
	}
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil {
		t.Fatal(err)
	}
	return obj
}

func importPackage(t *testing.T, s *Server, op string, pkg map[string]any) (map[string]any, *protocol.Error) {
	t.Helper()
	params := map[string]any{"operation_id": op, "action": "import", "package": pkg}
	return s.dispatch("service_catalog.import", params)
}

func rollbackCatalog(t *testing.T, s *Server, op string) (map[string]any, *protocol.Error) {
	t.Helper()
	return s.dispatch("service_catalog.import", map[string]any{"operation_id": op, "action": "rollback"})
}

func catalogSetting(t *testing.T, s *Server) map[string]any {
	t.Helper()
	out, e := s.dispatch("settings.get", map[string]any{"keys": []any{"service_catalog"}})
	if e != nil {
		t.Fatal(e)
	}
	settingsOut, _ := out["settings"].(map[string]any)
	cat, _ := settingsOut["service_catalog"].(map[string]any)
	if cat == nil {
		t.Fatalf("settings.get не вернул service_catalog: %v", out)
	}
	return cat
}

func packageLayer(extraGroup string) map[string]any {
	groups := []any{}
	if extraGroup != "" {
		groups = append(groups, map[string]any{
			"id":            extraGroup,
			"name":          "Partner Stream",
			"class":         "stream",
			"matchers":      map[string]any{"domains": []any{"partner.example"}},
			"ordered_paths": []any{"vpn"},
		})
	}
	return map[string]any{"version": 1, "groups": groups}
}

func TestServiceCatalogVerifiedImportRollback(t *testing.T) {
	s, _, restarts := plannerServer(t)
	s.SetDPIController(&fakeDPI{observed: "running"})
	now := time.Now()
	plannerNow(s, now)
	s.routingTick()
	priv := testCatalogPublisher(t, s, "test-key-1")

	// 1. Пользовательский слой из settings.patch (база до импорта).
	if e := applyCatalogPatch(t, s, "op-cat-pre", map[string]any{
		"version": 1,
		"groups":  []any{map[string]any{"id": "demo_media", "ordered_paths": []any{"vpn"}}},
	}); e != nil {
		t.Fatal(e)
	}
	plannerNow(s, now.Add(10*time.Second))
	s.routingTick()
	if groups := stateGroups(t, s); groups["demo_media"] != "vpn" {
		t.Fatalf("до импорта demo_media = %v, хотим vpn", groups["demo_media"])
	}
	before, err := s.store.Load()
	if err != nil {
		t.Fatal(err)
	}
	if cat := catalogSetting(t, s); cat["source"] != "user" || cat["catalog_version"] != float64(0) {
		t.Fatalf("до импорта метаданные = %v", cat)
	}

	// 2. Импорт подписанного пакета версии 2 с новой группой.
	pkg := packageParam(t, packageLayer("partner_stream"), 2, "test-publisher", "2026.12.21-1", "test-key-1", priv)
	res, perr := importPackage(t, s, "op-cat-import-1", pkg)
	if perr != nil {
		t.Fatal(perr)
	}
	if res["operation_id"] != "op-cat-import-1" || res["action"] != "import" || res["catalog_version"] != 2 || res["source"] != "package" {
		t.Fatalf("импорт result = %v", res)
	}
	if res["config_rev"] == before.Revision || res["revision"] == "" {
		t.Fatalf("импорт не изменил ревизию/каталог: %v (было %d)", res, before.Revision)
	}
	afterImportRev := res["config_rev"]
	cat := catalogSetting(t, s)
	if cat["source"] != "package" || cat["catalog_version"] != float64(2) || cat["publisher"] != "test-publisher" || cat["key_id"] != "test-key-1" {
		t.Fatalf("settings.get после импорта = %v", cat)
	}
	if cat["revision"] != res["revision"] {
		t.Fatalf("revision settings.get %v != result %v", cat["revision"], res["revision"])
	}
	plannerNow(s, now.Add(20*time.Second))
	s.routingTick()
	if groups := stateGroups(t, s); groups["partner_stream"] != "vpn" {
		t.Fatalf("partner_stream после импорта = %v, хотим vpn; все: %v", groups["partner_stream"], groups)
	}
	sr, ok := routeFor(t, s, "partner_stream")
	if !ok || sr.Path != "proxy" || !containsDomain(sr.Domains, "partner.example") {
		t.Fatalf("ServiceRoute partner_stream = %+v, ok=%v", sr, ok)
	}
	st, _ := s.store.Load()
	in, err := s.buildRoutingInput(st, initialRouting(st))
	if err != nil {
		t.Fatal(err)
	}
	if got := configDomainOutbound(t, in, "partner.example"); got != "proxy" {
		t.Fatalf("BuildConfig partner.example → %q, хотим proxy", got)
	}

	// 3. Повтор того же operation_id идемпотентен: тот же результат, ревизия та же.
	replay, perr := importPackage(t, s, "op-cat-import-1", pkg)
	if perr != nil {
		t.Fatalf("повтор operation_id: %v", perr)
	}
	if toInt64(t, replay["config_rev"]) != toInt64(t, afterImportRev) || replay["revision"] != res["revision"] {
		t.Fatalf("повтор вернул другое: %v", replay)
	}
	stReplay, _ := s.store.Load()
	if int64(stReplay.Revision) != toInt64(t, afterImportRev) {
		t.Fatalf("ревизия изменилась на повторе: %d", stReplay.Revision)
	}
	opOut, e := s.dispatch("operations.get", map[string]any{"operation_id": "op-cat-import-1"})
	if e != nil || opOut["status"] != "completed" {
		t.Fatalf("operations.get = %v %v", opOut, e)
	}

	// 4. Невалидные пакеты отклоняются, состояние и ревизия не меняются.
	revBeforeBad := stReplay.Revision
	tampered := cloneJSONMap(t, pkg)
	payload := tampered["payload"].(map[string]any)
	groups := payload["groups"].([]any)
	groups[0].(map[string]any)["matchers"].(map[string]any)["domains"] = []any{"evil.example"}
	_, perr = importPackage(t, s, "op-cat-bad-digest", tampered)
	if perr == nil || perr.Kind != protocol.KindVerifyFailed || errorReason(perr) != string(servicecatalog.CodeDigestMismatch) {
		t.Fatalf("подделанный payload: %v", perr)
	}

	badCatalog := packageParam(t, map[string]any{"version": 1, "groups": []any{map[string]any{
		"id": "shell", "class": "stream", "matchers": map[string]any{"domains": []any{"x.example"}},
		"ordered_paths": []any{"shell"},
	}}}, 3, "test-publisher", "rev-bad-catalog", "test-key-1", priv)
	_, perr = importPackage(t, s, "op-cat-bad-catalog", badCatalog)
	if perr == nil || perr.Kind != protocol.KindVerifyFailed || errorReason(perr) != string(servicecatalog.CodeInvalidCatalog) {
		t.Fatalf("невалидный каталог: %v", perr)
	}

	// Matchers, не ложащиеся в правила (только protocols: ["any"]), отклоняются
	// компиляционной проверкой ДО сохранения.
	uncompilable := packageParam(t, map[string]any{"version": 1, "groups": []any{map[string]any{
		"id": "any_only", "class": "stream", "matchers": map[string]any{"protocols": []any{"any"}},
		"ordered_paths": []any{"vpn"},
	}}}, 3, "test-publisher", "rev-uncompilable", "test-key-1", priv)
	_, perr = importPackage(t, s, "op-cat-uncompilable", uncompilable)
	if perr == nil || perr.Kind != protocol.KindVerifyFailed || errorReason(perr) != "compile_failed" {
		t.Fatalf("некомпилируемые matchers: %v", perr)
	}

	// Версия 3 с чужим ключом.
	strangerPriv := ed25519.NewKeyFromSeed([]byte("stranger-seed-0123456789abcdefgh"))
	foreign := packageParam(t, packageLayer("foreign_group"), 3, "test-publisher", "rev-foreign", "foreign-key", strangerPriv)
	_, perr = importPackage(t, s, "op-cat-foreign", foreign)
	if perr == nil || perr.Kind != protocol.KindVerifyFailed || errorReason(perr) != string(servicecatalog.CodeUnknownKey) {
		t.Fatalf("чужой ключ: %v", perr)
	}

	// Версия ниже текущей.
	downgrade := packageParam(t, packageLayer("older_group"), 1, "test-publisher", "rev-old", "test-key-1", priv)
	_, perr = importPackage(t, s, "op-cat-downgrade", downgrade)
	if perr == nil || perr.Kind != protocol.KindVerifyFailed || errorReason(perr) != string(servicecatalog.CodeVersionConflict) {
		t.Fatalf("downgrade: %v", perr)
	}

	stBad, _ := s.store.Load()
	if stBad.Revision != revBeforeBad {
		t.Fatalf("ревизия изменилась после отклонённых пакетов: %d → %d", revBeforeBad, stBad.Revision)
	}
	if cat := catalogSetting(t, s); cat["source"] != "package" || cat["catalog_version"] != float64(2) || cat["revision"] != res["revision"] {
		t.Fatalf("каталог изменился после отклонённых пакетов: %v", cat)
	}

	// 5. Откат возвращает предыдущий пользовательский слой.
	rb, perr := rollbackCatalog(t, s, "op-cat-rollback-1")
	if perr != nil {
		t.Fatal(perr)
	}
	if rb["action"] != "rollback" || rb["source"] != "user" || rb["catalog_version"] != 0 {
		t.Fatalf("откат result = %v", rb)
	}
	afterRollbackRev := rb["config_rev"]
	catRB := catalogSetting(t, s)
	if catRB["source"] != "user" || catRB["catalog_version"] != float64(0) {
		t.Fatalf("settings.get после отката = %v", catRB)
	}
	if catRB["revision"] == res["revision"] {
		t.Fatalf("откат не сменил каталог: %v", catRB["revision"])
	}
	plannerNow(s, now.Add(30*time.Second))
	s.routingTick()
	groupsAfter := stateGroups(t, s)
	if _, ok := groupsAfter["partner_stream"]; ok {
		t.Fatalf("partner_stream осталась после отката: %v", groupsAfter)
	}
	if groupsAfter["demo_media"] != "vpn" {
		t.Fatalf("demo_media после отката = %v, хотим vpn", groupsAfter["demo_media"])
	}

	// Повторный откат без нового импорта — понятная ошибка.
	if _, perr := rollbackCatalog(t, s, "op-cat-rollback-again"); perr == nil || perr.Kind != protocol.KindInvalidParams {
		t.Fatalf("повторный откат: %v", perr)
	}
	// Повтор завершённого отката идемпотентен.
	rbReplay, perr := rollbackCatalog(t, s, "op-cat-rollback-1")
	if perr != nil || toInt64(t, rbReplay["config_rev"]) != toInt64(t, afterRollbackRev) {
		t.Fatalf("повтор отката: %v %v", rbReplay, perr)
	}

	// 6. После отката повторный импорт того же пакета снова работает.
	reimport, perr := importPackage(t, s, "op-cat-import-2", pkg)
	if perr != nil {
		t.Fatalf("повторный импорт после отката: %v", perr)
	}
	if reimport["catalog_version"] != 2 || reimport["source"] != "package" {
		t.Fatalf("повторный импорт = %v", reimport)
	}
	plannerNow(s, now.Add(40*time.Second))
	s.routingTick()
	if groups := stateGroups(t, s); groups["partner_stream"] != "vpn" {
		t.Fatalf("partner_stream после повторного импорта = %v", groups["partner_stream"])
	}
	if *restarts == 0 {
		t.Errorf("reconfigure не вызывался после смены каталога")
	}
}

func TestServiceCatalogImportWithoutKeysRejected(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	// Ключей нет, пакет подписан «как-нибудь» — до проверки подписи дело
	// не доходит: отказ по отсутствию доверенного ключа.
	priv := ed25519.NewKeyFromSeed(make([]byte, ed25519.SeedSize))
	pkg := packageParam(t, packageLayer("partner_stream"), 2, "test-publisher", "rev-1", "test-key-1", priv)
	_, perr := importPackage(t, s, "op-no-keys", pkg)
	if perr == nil || perr.Kind != protocol.KindVerifyFailed || errorReason(perr) != string(servicecatalog.CodeNoTrustedKey) {
		t.Fatalf("без файла ключей: %v", perr)
	}
	// Пустой список ключей в файле — тот же отказ.
	writeCatalogKeys(t, s.dataDir, map[string]ed25519.PublicKey{})
	_, perr = importPackage(t, s, "op-empty-keys", pkg)
	if perr == nil || perr.Kind != protocol.KindVerifyFailed || errorReason(perr) != string(servicecatalog.CodeNoTrustedKey) {
		t.Fatalf("пустой список ключей: %v", perr)
	}
	st, _ := s.store.Load()
	if st.Revision != 0 || len(st.Data) != 0 {
		t.Fatalf("состояние изменилось без ключей: rev=%d data=%v", st.Revision, st.Data)
	}
	out, e := s.dispatch("operations.get", map[string]any{"operation_id": "op-no-keys"})
	if e != nil || out["status"] != "unknown" {
		t.Fatalf("отклонённый импорт попал в журнал: %v %v", out, e)
	}
}

func cloneJSONMap(t *testing.T, in map[string]any) map[string]any {
	t.Helper()
	raw, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func toInt64(t *testing.T, v any) int64 {
	t.Helper()
	switch n := v.(type) {
	case int:
		return int64(n)
	case int64:
		return n
	case float64:
		return int64(n)
	case json.Number:
		i, err := n.Int64()
		if err != nil {
			t.Fatalf("json.Number %v: %v", n, err)
		}
		return i
	case string:
		i, err := strconv.ParseInt(n, 10, 64)
		if err != nil {
			t.Fatalf("строка %q не число", n)
		}
		return i
	}
	t.Fatalf("не число: %#v", v)
	return 0
}

// TestCatalogImportNoEmbeddedSourceOrKeys — в production-коде импорта
// каталога нет зашитых URL и ключей: источник пакета — локальный файл,
// доверенные ключи — data-dir/service_catalog_keys.json.
func TestCatalogImportNoEmbeddedSourceOrKeys(t *testing.T) {
	files := []string{
		filepath.Join("..", "domain", "servicecatalog", "package.go"),
		"service_catalog_import.go",
		filepath.Join("..", "..", "cmd", "bypass-ctl", "catalog_import.go"),
	}
	forbidden := []string{"http://", "https://", "ed25519.NewKeyFromSeed"}
	for _, kind := range []string{"PRIVATE", "PUBLIC", "RSA PRIVATE", "EC PRIVATE", "OPENSSH PRIVATE"} {
		forbidden = append(forbidden, "BEGIN "+kind+" KEY")
	}
	for _, name := range files {
		raw, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		text := string(raw)
		for _, bad := range forbidden {
			if strings.Contains(text, bad) {
				t.Errorf("%s содержит %q — недопустимо в production-коде импорта каталога", name, bad)
			}
		}
	}
}

func errorReason(e *protocol.Error) any {
	if e == nil {
		return nil
	}
	m, _ := e.Data.(map[string]any)
	if m == nil {
		return nil
	}
	return m["reason_code"]
}
