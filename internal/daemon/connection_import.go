package daemon

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/Blazeeers/bypass-manager/internal/component"
	"github.com/Blazeeers/bypass-manager/internal/domain/links"
	"github.com/Blazeeers/bypass-manager/internal/kernel/jobs"
	"github.com/Blazeeers/bypass-manager/internal/kernel/operations"
	"github.com/Blazeeers/bypass-manager/internal/nodeimport"
	"github.com/Blazeeers/bypass-manager/internal/protocol"
	"github.com/Blazeeers/bypass-manager/internal/storage"
)

// Импорт ссылок VPN в приватный набор узлов (connection.import.preview /
// connection.import.commit). Набор живёт в каталоге компонентов
// (-components, по умолчанию <dataDir>/core-components): nodes.json —
// map id → component.Node (тот же формат, что читает component.Load);
// каталог для UI — store.Data["catalog"] {rev, nodes}. Preview только
// читает (nodes.json + состояние) и вызывает nodeimport.Build; commit
// выполняет сборку и запись в фоновом задании очереди jobs (категория
// catalog, тайм-аут как у catalog.update): nodes.json заменяется
// атомарно (временный файл + rename, старый набор восстанавливается при
// сбое), каталог — одной ревизией Store.Update под ожидаемой ревизией.
// Конфликт/валидация отклоняют задание до записи; тексты ошибок и журнал
// не содержат исходных ссылок (только digest и маскированные предупреждения).

const (
	importNodesLimit    = 1 << 20
	importConflictMsg   = "узел с таким адресом уже есть с другими учётными данными"
	importActionInvalid = "invalid"
)

var (
	errImportStale   = errors.New("устаревший план импорта")
	errImportUpdate  = errors.New("подготовлено обновление")
	errImportTimeout = errors.New("тайм-аут импорта ссылок")
)

// SetComponentsDir задаёт каталог компонентов (вызывается cmd до Start;
// пустой каталог не задаётся — действует <dataDir>/core-components).
func (s *Server) SetComponentsDir(dir string) { s.componentsDir = dir }

// privateComponentsDir — каталог приватного набора узлов: -components или
// <dataDir>/core-components.
func (s *Server) privateComponentsDir() string {
	if s.componentsDir != "" {
		return s.componentsDir
	}
	return filepath.Join(s.dataDir, "core-components")
}

// importDigest — отпечаток входа (hex sha256): связывает commit с
// предпросмотром без хранения самой вставки.
func importDigest(input string) string {
	sum := sha256.Sum256([]byte(input))
	return hex.EncodeToString(sum[:])
}

// importBase читает приватный набор узлов (nodes.json из каталога
// компонентов) и каталог из состояния. Отсутствующий или нечитаемый
// nodes.json — пустой набор; Probe нового узла берётся из первого узла
// текущего набора (иначе — пустая цель, как -probe по умолчанию в
// cmd/bypass-import).
func (s *Server) importBase(st *storage.State) nodeimport.Base {
	base := nodeimport.Base{Nodes: map[string]component.Node{}}
	if raw, err := os.ReadFile(filepath.Join(s.privateComponentsDir(), "nodes.json")); err == nil && len(raw) <= importNodesLimit {
		var nodes map[string]component.Node
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.DisallowUnknownFields()
		if dec.Decode(&nodes) == nil {
			base.Nodes = nodes
			ids := make([]string, 0, len(nodes))
			for id := range nodes {
				ids = append(ids, id)
			}
			sort.Strings(ids)
			if len(ids) > 0 {
				base.Probe = nodes[ids[0]].Probe
			}
		}
	}
	if catalog, ok := st.Data["catalog"].(map[string]any); ok {
		base.Rev = uint64(intFromValue(catalog["rev"]))
		if list, ok := catalog["nodes"].([]any); ok {
			for _, item := range list {
				obj, ok := item.(map[string]any)
				if !ok {
					continue
				}
				id, _ := obj["id"].(string)
				if id == "" {
					continue
				}
				name, _ := obj["name"].(string)
				endpoint, _ := obj["endpoint"].(string)
				base.Catalog = append(base.Catalog, nodeimport.CatalogNode{ID: id, Name: name, Endpoint: endpoint})
			}
		}
	}
	return base
}

func importCatalogObjects(catalog []nodeimport.CatalogNode) []any {
	out := make([]any, 0, len(catalog))
	for _, c := range catalog {
		out = append(out, map[string]any{"id": c.ID, "name": c.Name, "endpoint": c.Endpoint})
	}
	return out
}

func importEntriesObjects(entries []nodeimport.Entry) []any {
	out := make([]any, 0, len(entries))
	for _, e := range entries {
		out = append(out, map[string]any{"id": e.ID, "name": e.Name, "action": e.Action})
	}
	return out
}

// handleConnectionImportPreview — предпросмотр импорта (read): разбор
// входа против текущего набора без записи на диск и в состояние.
// Одиночный http(s)-URL подписки: ядро скачивает и декодирует тело само
// (без записи подписки и узлов); ошибки загрузки — ok=false + error
// (классифицированный текст без URL), процесс не падает.
func (s *Server) handleConnectionImportPreview(params map[string]any) (map[string]any, *protocol.Error) {
	input, ok := params["input"].(string)
	if !ok || strings.TrimSpace(input) == "" {
		return nil, protocol.InvalidParams("нужен input — текст со ссылками")
	}
	if len(input) > links.MaxInputBytes {
		return nil, protocol.InvalidParams("вход больше лимита импорта")
	}
	st, err := s.store.Load()
	if err != nil {
		return nil, protocol.InternalError("чтение состояния")
	}
	if parsed := links.ParseInput(input); parsed.Kind == "subscription" {
		return s.previewSubscription(input, parsed.Subscription, st), nil
	}
	res, berr := nodeimport.Build(input, s.importBase(st))
	if berr != nil {
		return nil, protocol.InvalidParams(berr.Error())
	}
	catalogRev := 0
	if catalog, ok := st.Data["catalog"].(map[string]any); ok {
		catalogRev = intFromValue(catalog["rev"])
	}
	return map[string]any{
		"ok": true, "entries": importPreviewEntries(res), "added": res.Added, "unchanged": res.Unchanged,
		"conflict": res.Conflict, "invalid": res.Invalid, "warnings": res.Warnings,
		"config_rev": st.Revision, "catalog_rev": catalogRev,
		"digest": importDigest(input),
	}, nil
}

// previewSubscription — предпросмотр подписки по URL: загрузка и разбор
// без записи (nodes.json, состояние и subscriptions.json не меняются).
// Формат ответа — как у предпросмотра ссылок плюс ok/error.
func (s *Server) previewSubscription(input, rawURL string, st *storage.State) map[string]any {
	catalogRev := 0
	if catalog, ok := st.Data["catalog"].(map[string]any); ok {
		catalogRev = intFromValue(catalog["rev"])
	}
	out := map[string]any{
		"ok": false, "entries": []any{}, "added": 0, "unchanged": 0,
		"conflict": 0, "invalid": 0, "warnings": []string{},
		"config_rev": st.Revision, "catalog_rev": catalogRev,
		"digest": importDigest(input),
	}
	fctx, cancel := context.WithTimeout(context.Background(), subscriptionFetchTimeout)
	defer cancel()
	body, err := s.fetchSubscriptionBody(fctx, rawURL)
	if err != nil {
		out["error"] = err.Error()
		return out
	}
	text, err := subscriptionImportText(body)
	if err != nil {
		out["error"] = err.Error()
		return out
	}
	res, berr := nodeimport.Build(text, s.importBase(st))
	if berr != nil {
		out["error"] = berr.Error()
		return out
	}
	out["ok"] = res.Added+res.Unchanged > 0
	if !out["ok"].(bool) {
		// Ни одного валидного сервера: предупреждения прикладываются.
		out["error"] = links.NoServersError
	}
	out["entries"] = importPreviewEntries(res)
	out["added"] = res.Added
	out["unchanged"] = res.Unchanged
	out["conflict"] = res.Conflict
	out["invalid"] = res.Invalid
	out["warnings"] = res.Warnings
	return out
}

// importPreviewEntries — записи предпросмотра: кандидаты (id, имя,
// протокол, endpoint) и предупреждения разбора; учётные данные ссылок не
// раскрываются (тексты предупреждений маскируются nodeimport).
func importPreviewEntries(res nodeimport.Result) []any {
	entries := make([]any, 0, len(res.Entries)+len(res.Warnings))
	for _, e := range res.Entries {
		message := ""
		if e.Action == nodeimport.ActionConflict {
			message = importConflictMsg
		}
		endpoint := ""
		if e.Action == nodeimport.ActionAdd || e.Action == nodeimport.ActionUnchanged {
			endpoint = "external:" + e.ID
		}
		entries = append(entries, map[string]any{"id": e.ID, "name": e.Name, "protocol": e.Protocol, "endpoint": endpoint, "action": e.Action, "message": message})
	}
	for _, w := range res.Warnings {
		entries = append(entries, map[string]any{"id": "", "name": "", "protocol": "", "endpoint": "", "action": importActionInvalid, "message": w})
	}
	return entries
}

// handleConnectionImportCommit — подтверждение импорта (long): повтор
// предпросмотра в фоновом задании и запись набора/каталога под ожидаемой
// ревизией. digest обязателен и должен совпадать с sha256 входа — иначе
// вход изменился после предпросмотра.
func (s *Server) handleConnectionImportCommit(params map[string]any) (map[string]any, *protocol.Error) {
	id, _ := params["operation_id"].(string)
	expected, ok := intParam(params, "expected_config_rev")
	input, _ := params["input"].(string)
	digest, _ := params["digest"].(string)
	if id == "" || !ok || digest == "" {
		return nil, protocol.InvalidParams("нужны operation_id, expected_config_rev, input и digest")
	}
	if digest != importDigest(input) {
		return nil, protocol.InvalidParams("вход изменился после предпросмотра")
	}
	s.operationMu.Lock()
	defer s.operationMu.Unlock()
	opDigest := operations.Fingerprint(params)
	if result, perr := s.checkPriorOperation(id, "connection.import.commit", opDigest); perr != nil {
		return nil, perr
	} else if result != nil {
		return result, nil
	}
	st, err := s.store.Load()
	if err != nil {
		return nil, protocol.InternalError("чтение состояния")
	}
	if activeUpdateTransaction(st) != nil {
		return nil, protocol.NewError(protocol.KindUpdateInProgress, "подготовлено обновление")
	}
	if int64(st.Revision) != expected {
		return nil, protocol.NewError(protocol.KindStaleRevision, staleRevisionMsg(expected, st.Revision))
	}
	entry := map[string]any{"operation_id": id, "method": "connection.import.commit", "digest": opDigest, "status": "pending"}
	jobID, serr := s.jobsQueue.SubmitPrepared("catalog", func() error { return s.journal.Append(entry) }, func(ctx context.Context, j *jobs.Job) error {
		return s.runConnectionImport(ctx, j, id, expected, input)
	})
	if serr != nil {
		if errors.Is(serr, jobs.ErrBusy) {
			return nil, protocol.NewError(protocol.KindBusy, "очередь заданий переполнена")
		}
		return nil, protocol.InternalError("приём задания импорта ссылок")
	}
	result := map[string]any{"operation_id": id, "job_id": jobID, "state": "queued"}
	entry["status"] = "completed"
	entry["result"] = result
	if err := s.journal.Append(entry); err != nil {
		return nil, protocol.NewError(protocol.KindOutcomeUnknown, "итог задания требует сверки")
	}
	return result, nil
}

// runConnectionImport — задание импорта: повторный разбор входа, затем
// запись nodes.json (с проверкой component.Load и откатом) и одной
// ревизией Store.Update. Конфликт/валидация отклоняются до записи;
// пустой прирост — успех без записи. Вход-подписка (URL): загрузка и
// декодирование тела, запись подписки в subscriptions.json после успеха
// (при ошибке записи фиксируется статус error), текст ошибок и журнал —
// без URL с токеном.
func (s *Server) runConnectionImport(ctx context.Context, j *jobs.Job, id string, expected int64, input string) error {
	jctx, cancel := context.WithTimeout(ctx, catalogJobTimeout)
	defer cancel()
	st, err := s.store.Load()
	if err != nil {
		return err
	}
	base := s.importBase(st)
	text := input
	subURL := ""
	if parsed := links.ParseInput(input); parsed.Kind == "subscription" {
		subURL = parsed.Subscription
		fctx, fc := context.WithTimeout(ctx, subscriptionFetchTimeout)
		body, ferr := s.fetchSubscriptionBody(fctx, subURL)
		fc()
		if ferr != nil {
			s.recordSubscription(subURL, markSubError(ferr.Error()))
			return ferr
		}
		text, ferr = subscriptionImportText(body)
		if ferr != nil {
			s.recordSubscription(subURL, markSubError(ferr.Error()))
			return ferr
		}
	}
	r, berr := nodeimport.Build(text, base)
	if berr != nil {
		if subURL != "" {
			s.recordSubscription(subURL, markSubError(berr.Error()))
		}
		return berr
	}
	if r.Conflict > 0 || r.Invalid > 0 {
		msg := fmt.Errorf("конфликт %d, невалидных %d — импорт не выполнен, каталог не изменён", r.Conflict, r.Invalid)
		if subURL != "" {
			s.recordSubscription(subURL, markSubError(msg.Error()))
		}
		return msg
	}
	catalogObjects := importCatalogObjects(r.Catalog)
	if r.Added == 0 {
		if subURL != "" {
			s.recordSubscriptionSuccess(subURL, r)
		}
		j.ReportProgress(100, 100)
		j.SetResult(map[string]any{
			"operation_id": id, "added": 0, "unchanged": r.Unchanged,
			"entries":    importEntriesObjects(r.Entries),
			"config_rev": st.Revision, "catalog_rev": int(base.Rev),
			"nodes": catalogObjects,
		})
		return nil
	}
	j.ReportProgress(50, 100)
	// Сериализуем замену с синхронными операциями, включая settings.patch.
	s.operationMu.Lock()
	defer s.operationMu.Unlock()
	restore, err := s.writeImportNodes(r.Nodes)
	if err != nil {
		return err
	}
	newRev := base.Rev + 1
	var saved *storage.State
	var updateErr error
	saved, updateErr = s.store.Update(func(st2 *storage.State) (bool, error) {
		if activeUpdateTransaction(st2) != nil {
			return false, errImportUpdate
		}
		if int64(st2.Revision) != expected {
			return false, errImportStale
		}
		if err := j.BeginCommit(jctx); err != nil {
			return false, err
		}
		st2.Data["catalog"] = map[string]any{"rev": int(newRev), "nodes": catalogObjects}
		return true, nil
	})
	if updateErr != nil {
		restore()
		switch {
		case errors.Is(updateErr, context.DeadlineExceeded):
			return errImportTimeout
		case errors.Is(updateErr, errImportStale):
			return fmt.Errorf("устаревший план: ревизия настройки изменилась до замены каталога (ожидалась %d)", expected)
		case errors.Is(updateErr, errImportUpdate):
			return fmt.Errorf("подготовлено обновление: каталог не заменён")
		}
		return updateErr
	}
	s.syncLiveCatalog(saved)
	if subURL != "" {
		s.recordSubscriptionSuccess(subURL, r)
	}
	j.ReportProgress(100, 100)
	j.SetResult(map[string]any{
		"operation_id": id, "added": r.Added, "unchanged": r.Unchanged,
		"entries":    importEntriesObjects(r.Entries),
		"config_rev": saved.Revision, "catalog_rev": int(newRev),
		"nodes": catalogObjects,
	})
	return nil
}

// writeImportNodes заменяет nodes.json приватного набора: каждый узел
// проверяется component.Load (временный каталог, как в cmd/bypass-import),
// затем временный файл в том же каталоге (0600) атомарно переименовывается
// в nodes.json. Возвращает функцию отката к прежнему содержимому.
func (s *Server) writeImportNodes(nodes map[string]component.Node) (func(), error) {
	dir := s.privateComponentsDir()
	path := filepath.Join(dir, "nodes.json")
	raw, err := json.Marshal(nodes)
	if err != nil {
		return nil, fmt.Errorf("сборка набора узлов: %v", err)
	}
	verify, err := os.MkdirTemp("", "import-verify-")
	if err != nil {
		return nil, fmt.Errorf("каталог проверки: %v", err)
	}
	defer os.RemoveAll(verify)
	if err := os.WriteFile(filepath.Join(verify, "nodes.json"), raw, 0600); err != nil {
		return nil, fmt.Errorf("запись проверки: %v", err)
	}
	ids := make([]string, 0, len(nodes))
	for id := range nodes {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		if _, err := component.Load(verify, id); err != nil {
			return nil, fmt.Errorf("узел %s не прошёл проверку: %v", id, err)
		}
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, fmt.Errorf("каталог компонентов недоступен: %v", err)
	}
	old, hadOld, err := readImportNodesFile(path)
	if err != nil {
		return nil, err
	}
	tmp, err := os.CreateTemp(dir, "nodes.json.tmp-*")
	if err != nil {
		return nil, fmt.Errorf("временный файл: %v", err)
	}
	tmpName := tmp.Name()
	if _, werr := tmp.Write(raw); werr != nil {
		tmp.Close()
		os.Remove(tmpName)
		return nil, fmt.Errorf("запись nodes.json: %v", werr)
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpName)
		return nil, fmt.Errorf("запись nodes.json: %v", err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		os.Remove(tmpName)
		return nil, fmt.Errorf("замена nodes.json: %v", err)
	}
	return func() {
		if hadOld {
			_ = os.WriteFile(path, old, 0600)
			return
		}
		_ = os.Remove(path)
	}, nil
}

func readImportNodesFile(path string) ([]byte, bool, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, false, nil
		}
		return nil, false, fmt.Errorf("чтение nodes.json: %v", err)
	}
	return raw, true, nil
}
