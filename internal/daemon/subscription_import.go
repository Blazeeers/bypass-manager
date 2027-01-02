package daemon

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/domain/links"
	"github.com/Blazeeers/bypass-manager/internal/kernel/subscriptions"
	"github.com/Blazeeers/bypass-manager/internal/nodeimport"
	"github.com/Blazeeers/bypass-manager/internal/storage"
)

// Импорт HTTPS-подписок (§3.3): connection.import.preview/commit
// принимают одиночный http(s)-URL подписки — ядро само скачивает тело
// (HTTPFetcher: тайм-аут, User-Agent, лимит размера, предел
// перенаправлений), декодирует (base64/текст через links.DecodeSubscription)
// и разбирает ссылки тем же nodeimport.Build, что и для вставки ссылок.
// Запись подписки живёт в <dataDir>/subscriptions.json (0600, атомарная
// замена): id, url, name, added_at, last_fetch_at, last_status, last_error,
// node_ids, missing_node_ids, interval_hours, enabled. Полный URL (с токеном) в
// журнал операций и логи не попадает — только digest и маскированные
// тексты ошибок. Автообновление: при старте демона и далее по такту
// (subscriptionTickEvery) записи с истёкшим интервалом (по умолчанию 6
// часов, меняется в записи) обновляются слиянием: существующие id
// обновляются, новые добавляются, пропавшие помечаются в missing_node_ids
// (не удаляются), активный узел не меняется; ошибка обновления пишется в
// last_status/last_error, набор узлов остаётся прежним. Ручное обновление
// — subscriptions.refresh (или повторный connection.import.commit тем же
// URL); выключенная запись (enabled=false) в такте пропускается.

const (
	// subscriptionDefaultInterval — интервал автообновления по умолчанию.
	subscriptionDefaultInterval = 6 * time.Hour
	// subscriptionTickEvery — период такта проверки «запись due».
	subscriptionTickEvery = 10 * time.Minute
	// subscriptionFetchTimeout — тайм-аут загрузки тела подписки.
	subscriptionFetchTimeout = subscriptions.DefaultTimeout
)

// subRecord — запись подписки (subscriptions.json). ID — стабильный
// идентификатор (sha256 от URL, первые 16 hex-символов); старые записи
// без ID получают его при загрузке. Enabled — участие в автообновлении;
// старые записи без поля считаются включёнными (nil → true).
type subRecord struct {
	ID             string   `json:"id,omitempty"`
	URL            string   `json:"url"`
	Name           string   `json:"name,omitempty"`
	AddedAt        int64    `json:"added_at"`
	LastFetchAt    int64    `json:"last_fetch_at"`
	LastStatus     string   `json:"last_status"`
	LastError      string   `json:"last_error,omitempty"`
	NodeIDs        []string `json:"node_ids"`
	MissingNodeIDs []string `json:"missing_node_ids,omitempty"`
	IntervalHours  float64  `json:"interval_hours,omitempty"`
	Enabled        *bool    `json:"enabled,omitempty"`
}

// subID — стабильный ID записи: sha256 от URL, первые 16 hex-символов
// (сам URL не раскрывается).
func subID(rawURL string) string {
	sum := sha256.Sum256([]byte(rawURL))
	return hex.EncodeToString(sum[:])[:16]
}

// subEnabled — запись участвует в автообновлении: старые записи без
// enabled-поля считаются включёнными.
func subEnabled(rec *subRecord) bool {
	return rec.Enabled == nil || *rec.Enabled
}

// errSubUpdateActive — активная транзакция обновления: слияние отложено,
// запись не помечается ошибкой (повтор на следующем такте).
var errSubUpdateActive = errors.New("подготовлено обновление")

// SetSubscriptionFetcher задаёт загрузчик подписок (шов тестов);
// до Start; nil — HTTPFetcher по умолчанию.
func (s *Server) SetSubscriptionFetcher(f subscriptions.Fetcher) { s.subFetcher = f }

func (s *Server) subscriptionsPath() string {
	return filepath.Join(s.dataDir, "subscriptions.json")
}

func (s *Server) fetchSubscriptionBody(ctx context.Context, rawURL string) ([]byte, error) {
	f := s.subFetcher
	if f == nil {
		f = &subscriptions.HTTPFetcher{}
	}
	return f.Fetch(ctx, rawURL)
}

// loadSubscriptions читает subscriptions.json; отсутствующий файл —
// пустой список; битый файл — ошибка (вызовы не перезаписывают файл).
func (s *Server) loadSubscriptions() ([]subRecord, error) {
	records, _, err := s.loadSubscriptionsChecked()
	return records, err
}

// loadSubscriptionsChecked — то же, что loadSubscriptions, плюс
// восстановление ID старых записей (без id): changed=true означает,
// что ID были вычислены и запись не сохранена (сохраняет вызывающий).
func (s *Server) loadSubscriptionsChecked() ([]subRecord, bool, error) {
	raw, err := os.ReadFile(s.subscriptionsPath())
	if err != nil {
		if os.IsNotExist(err) {
			return nil, false, nil
		}
		return nil, false, err
	}
	if len(raw) > importNodesLimit {
		return nil, false, fmt.Errorf("subscriptions.json больше лимита %d байт", importNodesLimit)
	}
	var records []subRecord
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&records); err != nil {
		return nil, false, fmt.Errorf("неверный subscriptions.json: %v", err)
	}
	changed := false
	for i := range records {
		if records[i].ID == "" {
			records[i].ID = subID(records[i].URL)
			changed = true
		}
	}
	return records, changed, nil
}

// saveSubscriptions атомарно заменяет subscriptions.json (временный файл
// 0600 + rename), как nodes.json в writeImportNodes.
func (s *Server) saveSubscriptions(records []subRecord) error {
	raw, err := json.Marshal(records)
	if err != nil {
		return err
	}
	dir := s.dataDir
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, "subscriptions.json.tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if _, werr := tmp.Write(raw); werr != nil {
		tmp.Close()
		os.Remove(tmpName)
		return werr
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, s.subscriptionsPath()); err != nil {
		os.Remove(tmpName)
		return err
	}
	return nil
}

// recordSubscription находит запись по URL (создаёт при отсутствии) и
// применяет mutate; при нечитаемом файле запись не выполняется (файл не
// перезаписывается вслепую).
func (s *Server) recordSubscription(rawURL string, mutate func(*subRecord)) {
	records, err := s.loadSubscriptions()
	if err != nil {
		return
	}
	rec := findSubRecord(records, rawURL)
	if rec == nil {
		records = append(records, subRecord{ID: subID(rawURL), URL: rawURL, Name: subHostName(rawURL), AddedAt: time.Now().Unix()})
		rec = &records[len(records)-1]
	}
	mutate(rec)
	_ = s.saveSubscriptions(records)
}

func findSubRecord(records []subRecord, rawURL string) *subRecord {
	for i := range records {
		if records[i].URL == rawURL {
			return &records[i]
		}
	}
	return nil
}

func markSubError(msg string) func(*subRecord) {
	return func(rec *subRecord) {
		rec.LastStatus = "error"
		rec.LastError = msg
	}
}

// recordSubscriptionSuccess фиксирует успешную загрузку: node_ids —
// текущие узлы подписки, missing_node_ids — пропавшие (помечены, не
// удалены), last_fetch_at/last_status/last_error.
func (s *Server) recordSubscriptionSuccess(rawURL string, r nodeimport.Result) {
	fresh := subscriptionFreshIDs(r)
	s.recordSubscription(rawURL, func(rec *subRecord) {
		rec.MissingNodeIDs = missingNodeIDs(rec.NodeIDs, fresh)
		rec.NodeIDs = fresh
		rec.LastFetchAt = time.Now().Unix()
		rec.LastStatus = "ok"
		rec.LastError = ""
	})
}

// subscriptionImportText — тело подписки в текст для nodeimport.Build:
// пустой ответ и ответ без ссылок — классы ошибки (рабочий набор
// сохраняется), сверх лимита — усечение до MaxLinks.
func subscriptionImportText(body []byte) (string, error) {
	if strings.TrimSpace(string(body)) == "" {
		return "", errors.New("подписка: пустой ответ")
	}
	found := links.DecodeSubscription(string(body))
	if len(found) == 0 {
		return "", errors.New("подписка: в ответе нет ссылок — рабочий набор сохранён")
	}
	if len(found) > links.MaxLinks {
		found = found[:links.MaxLinks]
	}
	return strings.Join(found, "\n"), nil
}

// subHostName — имя записи подписки: хост URL (без query/fragment —
// токен не раскрывается).
func subHostName(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil {
		return ""
	}
	return u.Hostname()
}

func subInterval(rec *subRecord) time.Duration {
	if rec.IntervalHours > 0 {
		return time.Duration(rec.IntervalHours * float64(time.Hour))
	}
	return subscriptionDefaultInterval
}

// subDue — запись пора обновлять: ни разу не загружена или интервал
// истёк от последнего успеха.
func subDue(rec *subRecord, now time.Time) bool {
	if rec.LastFetchAt == 0 {
		return true
	}
	return now.Sub(time.Unix(rec.LastFetchAt, 0)) >= subInterval(rec)
}

// subscriptionLoop — автообновление подписок: при старте демона и далее
// по такту; отмена контекстом при остановке (in-flight загрузка не
// держит Stop дольше тайм-аута).
func (s *Server) subscriptionLoop() {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	watch := make(chan struct{})
	defer close(watch)
	go func() {
		select {
		case <-s.stopCh:
			cancel()
		case <-watch:
		}
	}()
	s.refreshDueSubscriptions(ctx)
	t := time.NewTicker(subscriptionTickEvery)
	defer t.Stop()
	for {
		select {
		case <-s.stopCh:
			return
		case <-t.C:
			s.refreshDueSubscriptions(ctx)
		}
	}
}

// refreshDueSubscriptions — один такт: обновить записи с истёкшим
// интервалом. Ошибка отдельной записи не останавливает остальные;
// изменённые записи сохраняются одним вызовом.
func (s *Server) refreshDueSubscriptions(ctx context.Context) {
	if s.stopping() || ctx.Err() != nil {
		return
	}
	records, err := s.loadSubscriptions()
	if err != nil || len(records) == 0 {
		return
	}
	now := time.Now()
	touched := false
	for i := range records {
		if ctx.Err() != nil {
			break
		}
		rec := &records[i]
		if !subEnabled(rec) || !subDue(rec, now) {
			continue
		}
		switch err := s.refreshSubscription(ctx, rec); {
		case err == nil:
			touched = true
		case errors.Is(err, errSubUpdateActive):
			// Активная транзакция обновления: повтор на следующем такте.
		default:
			touched = true
		}
	}
	if touched {
		_ = s.saveSubscriptions(records)
	}
}

// refreshSubscription — обновление одной записи: fetch → ссылки →
// слияние в набор узлов. Успех: node_ids/missing_node_ids/last_fetch_at
// обновлены; ошибка: last_status=error/last_error, узлы не тронуты.
func (s *Server) refreshSubscription(ctx context.Context, rec *subRecord) error {
	fail := func(err error) error {
		rec.LastStatus = "error"
		rec.LastError = err.Error()
		return err
	}
	fctx, cancel := context.WithTimeout(ctx, subscriptionFetchTimeout)
	defer cancel()
	body, err := s.fetchSubscriptionBody(fctx, rec.URL)
	if err != nil {
		return fail(err)
	}
	text, err := subscriptionImportText(body)
	if err != nil {
		return fail(err)
	}
	st, err := s.store.Load()
	if err != nil {
		return fail(errors.New("чтение состояния"))
	}
	base := s.importBase(st)
	r, berr := nodeimport.Build(text, base)
	if berr != nil {
		return fail(berr)
	}
	if r.Conflict > 0 || r.Invalid > 0 {
		return fail(fmt.Errorf("конфликт %d, невалидных %d — набор узлов не изменён", r.Conflict, r.Invalid))
	}
	if r.Added > 0 {
		if merr := s.mergeSubscriptionNodes(base, r); merr != nil {
			if errors.Is(merr, errImportUpdate) {
				return errSubUpdateActive
			}
			return fail(merr)
		}
	}
	fresh := subscriptionFreshIDs(r)
	rec.MissingNodeIDs = missingNodeIDs(rec.NodeIDs, fresh)
	rec.NodeIDs = fresh
	rec.LastFetchAt = time.Now().Unix()
	rec.LastStatus = "ok"
	rec.LastError = ""
	return nil
}

// mergeSubscriptionNodes — слияние под operationMu: nodes.json заменяется
// (writeImportNodes с откатом), каталог дополняется новыми узлами одной
// ревизией Store.Update (активный узел и выбор не трогаются).
func (s *Server) mergeSubscriptionNodes(base nodeimport.Base, r nodeimport.Result) error {
	s.operationMu.Lock()
	defer s.operationMu.Unlock()
	restore, err := s.writeImportNodes(r.Nodes)
	if err != nil {
		return err
	}
	add := addedCatalogNodes(base, r)
	var saved *storage.State
	saved, err = s.store.Update(func(st2 *storage.State) (bool, error) {
		if activeUpdateTransaction(st2) != nil {
			return false, errImportUpdate
		}
		appendCatalogNodes(st2.Data, add)
		return true, nil
	})
	if err != nil {
		restore()
		return err
	}
	s.syncLiveCatalog(saved)
	return nil
}

// addedCatalogNodes — новые записи каталога r относительно base.
func addedCatalogNodes(base nodeimport.Base, r nodeimport.Result) []nodeimport.CatalogNode {
	seen := map[string]bool{}
	for _, c := range base.Catalog {
		seen[c.ID] = true
	}
	var out []nodeimport.CatalogNode
	for _, c := range r.Catalog {
		if seen[c.ID] {
			continue
		}
		seen[c.ID] = true
		out = append(out, c)
	}
	return out
}

// appendCatalogNodes — дополняет каталог в state.Data новыми записями
// (пропущены уже присутствующие id); возвращает новую ревизию.
func appendCatalogNodes(data map[string]any, add []nodeimport.CatalogNode) int {
	catalog, _ := data["catalog"].(map[string]any)
	rev := intFromValue(catalog["rev"])
	nodes, _ := catalog["nodes"].([]any)
	out := make([]any, 0, len(nodes)+len(add))
	seen := map[string]bool{}
	for _, item := range nodes {
		obj, ok := item.(map[string]any)
		if ok {
			if id, _ := obj["id"].(string); id != "" {
				seen[id] = true
			}
		}
		out = append(out, item)
	}
	for _, c := range add {
		if seen[c.ID] {
			continue
		}
		seen[c.ID] = true
		out = append(out, map[string]any{"id": c.ID, "name": c.Name, "endpoint": c.Endpoint})
	}
	data["catalog"] = map[string]any{"rev": rev + 1, "nodes": out}
	return rev + 1
}

// subscriptionFreshIDs — id узлов, которые подписка даёт сейчас
// (add + unchanged), отсортированно.
func subscriptionFreshIDs(r nodeimport.Result) []string {
	var ids []string
	for _, e := range r.Entries {
		if e.Action == nodeimport.ActionAdd || e.Action == nodeimport.ActionUnchanged {
			ids = append(ids, e.ID)
		}
	}
	sort.Strings(ids)
	return ids
}

// missingNodeIDs — id из owned, которых нет в fresh (пропавшие узлы
// помечаются; из набора узлов не удаляются).
func missingNodeIDs(owned, fresh []string) []string {
	set := map[string]bool{}
	for _, id := range fresh {
		set[id] = true
	}
	var out []string
	for _, id := range owned {
		if !set[id] {
			out = append(out, id)
		}
	}
	sort.Strings(out)
	return out
}
