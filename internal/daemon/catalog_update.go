package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/kernel/jobs"
	"github.com/Blazeeers/bypass-manager/internal/kernel/operations"
	"github.com/Blazeeers/bypass-manager/internal/protocol"
	"github.com/Blazeeers/bypass-manager/internal/storage"
)

// DS2-01: обновление каталога узлов через SDK/CLI (catalog.update).
// Источник — контролируемый локальный JSON-файл {rev, nodes:[{id,name}]}.
// Весь кандидат проверяется в фоновом задании очереди jobs до атомарной
// замены каталога в Store.Update (одна ревизия, ожидаемая expected_config_rev).
// Любая ошибка/отмена/тайм-аут сохраняют прежний каталог. Лимиты: размер
// источника, число узлов, время чтения, число попыток чтения.

const (
	catalogSourceLimit = 1 << 20
	catalogNodesLimit  = 500
	catalogReadRetries = 2
	catalogJobTimeout  = 10 * time.Second
)

type catalogSource struct {
	Rev   int `json:"rev"`
	Nodes []struct {
		ID   string `json:"id"`
		Name string `json:"name"`
		// Endpoint — приватный параметр подключения узла (host:port);
		// в публичной сводке connection.nodes не раскрывается (QR06/QR07).
		Endpoint string `json:"endpoint"`
	} `json:"nodes"`
}

var (
	errCatalogStale   = errors.New("устаревший план каталога")
	errCatalogTimeout = errors.New("тайм-аут чтения источника каталога")
	errCatalogUpdate  = errors.New("подготовлено обновление")
)

func readCatalogSource(ctx context.Context, path string) ([]byte, error) {
	var lastErr error
	for attempt := 0; attempt < catalogReadRetries; attempt++ {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		default:
		}
		if info, err := os.Stat(path); err == nil && !info.Mode().IsRegular() {
			return nil, errors.New("источник каталога должен быть обычным файлом")
		}
		f, err := os.Open(path)
		if err == nil {
			info, statErr := f.Stat()
			if statErr != nil || !info.Mode().IsRegular() {
				f.Close()
				return nil, errors.New("источник каталога недоступен или не является обычным файлом")
			}
			raw, rerr := io.ReadAll(io.LimitReader(f, catalogSourceLimit+1))
			f.Close()
			if rerr != nil {
				lastErr = rerr
			} else if len(raw) > catalogSourceLimit {
				return nil, fmt.Errorf("источник каталога больше лимита %d байт", catalogSourceLimit)
			} else {
				return raw, nil
			}
		} else {
			lastErr = err
		}
		if attempt+1 < catalogReadRetries {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(50 * time.Millisecond):
			}
		}
	}
	return nil, fmt.Errorf("источник каталога недоступен: %v", lastErr)
}

// Файловая система может не прервать Open/Read по контексту. Ограничиваем
// число таких чтений даже после завершения заданий. Читатель не пишет в Store.
var catalogReaders = make(chan struct{}, 4)

func readCatalogWithin(ctx context.Context, read func(context.Context, string) ([]byte, error), source string) ([]byte, error) {
	select {
	case catalogReaders <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	type reply struct {
		raw []byte
		err error
	}
	done := make(chan reply, 1)
	go func() {
		defer func() { <-catalogReaders }()
		raw, err := read(ctx, source)
		done <- reply{raw, err}
	}()
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case r := <-done:
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		return r.raw, r.err
	}
}

// parseCatalogCandidate — строгий разбор и проверка всего кандидата: только
// известные поля, неотрицательный rev, 1..500 узлов, непустые уникальные id,
// строковые значения. Текст ошибки не содержит значений из источника.
func parseCatalogCandidate(raw []byte) (catalogSource, error) {
	var cand catalogSource
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&cand); err != nil {
		return cand, fmt.Errorf("некорректный JSON источника каталога: %v", sanitizeCatalogErr(err))
	}
	if err := dec.Decode(new(json.RawMessage)); err != io.EOF {
		return cand, fmt.Errorf("источник каталога содержит лишние данные")
	}
	if cand.Rev < 0 {
		return cand, fmt.Errorf("rev каталога должен быть неотрицательным")
	}
	if len(cand.Nodes) == 0 {
		return cand, fmt.Errorf("пустой каталог: нужен хотя бы один узел")
	}
	if len(cand.Nodes) > catalogNodesLimit {
		return cand, fmt.Errorf("слишком много узлов: лимит %d", catalogNodesLimit)
	}
	seen := map[string]bool{}
	for i, n := range cand.Nodes {
		if strings.TrimSpace(n.ID) == "" {
			return cand, fmt.Errorf("узел %d: пустой id", i)
		}
		if seen[n.ID] {
			return cand, fmt.Errorf("дубликат id узла в позиции %d", i)
		}
		seen[n.ID] = true
		if len(n.ID) > 256 || len(n.Name) > 512 {
			return cand, fmt.Errorf("узел %d: слишком длинные поля", i)
		}
		if len(n.Endpoint) > 512 {
			return cand, fmt.Errorf("узел %d: слишком длинный endpoint", i)
		}
	}
	return cand, nil
}

// sanitizeCatalogErr убирает потенциально чувствительные значения источника
// из текста ошибки декодера (оставляет только класс ошибки).
func sanitizeCatalogErr(err error) string {
	msg := err.Error()
	switch {
	case strings.Contains(msg, "unknown field"):
		return "неизвестное поле"
	case strings.Contains(msg, "cannot unmarshal"):
		if i := strings.Index(msg, "cannot unmarshal"); i >= 0 {
			rest := msg[i:]
			if j := strings.Index(rest, " into "); j > 0 {
				return rest[:j]
			}
			return "неверный тип поля"
		}
	case strings.Contains(msg, "unexpected EOF"):
		return "неожиданный конец файла"
	}
	return "некорректный формат"
}

// handleCatalogUpdate — постановка задания обновления каталога. Намерение
// фиксируется в журнале до принятия задания; повтор с тем же operation_id
// и отпечатком идемпотентен; иной отпечаток — OPERATION_CONFLICT.
func (s *Server) handleCatalogUpdate(params map[string]any) (map[string]any, *protocol.Error) {
	id, _ := params["operation_id"].(string)
	source, _ := params["source"].(string)
	expected, ok := intParam(params, "expected_config_rev")
	if id == "" || strings.TrimSpace(source) == "" || !ok {
		return nil, protocol.InvalidParams("нужны operation_id, expected_config_rev и source")
	}
	s.operationMu.Lock()
	defer s.operationMu.Unlock()
	digest := operations.Fingerprint(params)
	if result, perr := s.checkPriorOperation(id, "catalog.update", digest); perr != nil {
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
	readFn := s.catalogRead
	if readFn == nil {
		readFn = readCatalogSource
	}
	timeout := s.catalogTimeout
	if timeout <= 0 {
		timeout = catalogJobTimeout
	}
	entry := map[string]any{"operation_id": id, "method": "catalog.update", "digest": digest, "status": "pending"}
	jobID, serr := s.jobsQueue.SubmitPrepared("catalog", func() error { return s.journal.Append(entry) }, func(ctx context.Context, j *jobs.Job) error {
		jctx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		raw, err := readCatalogWithin(jctx, readFn, source)
		if err != nil {
			if errors.Is(err, context.DeadlineExceeded) {
				return errCatalogTimeout
			}
			if errors.Is(err, context.Canceled) {
				return err
			}
			return err
		}
		if len(raw) == 0 {
			return fmt.Errorf("источник каталога пуст")
		}
		if len(raw) > catalogSourceLimit {
			return fmt.Errorf("источник каталога больше лимита %d байт", catalogSourceLimit)
		}
		cand, err := parseCatalogCandidate(raw)
		if err != nil {
			return err
		}
		nodesAny := make([]any, 0, len(cand.Nodes))
		ids := map[string]bool{}
		for _, n := range cand.Nodes {
			node := map[string]any{"id": n.ID, "name": n.Name}
			if n.Endpoint != "" {
				node["endpoint"] = n.Endpoint
			}
			nodesAny = append(nodesAny, node)
			ids[n.ID] = true
		}
		var saved *storage.State
		var cleared bool
		var updateErr error
		j.ReportProgress(50, 100)
		// Сериализуем замену с синхронными операциями, включая settings.patch.
		s.operationMu.Lock()
		defer s.operationMu.Unlock()
		saved, updateErr = s.store.Update(func(st2 *storage.State) (bool, error) {
			if activeUpdateTransaction(st2) != nil {
				return false, errCatalogUpdate
			}
			if int64(st2.Revision) != expected {
				return false, errCatalogStale
			}
			if err := j.BeginCommit(jctx); err != nil {
				return false, err
			}
			restorePendingSelection(st2.Data, nodesAny)
			if len(nodesAny) > 0 {
				ensureConnectionDefaults(st2.Data)
			}
			st2.Data["catalog"] = map[string]any{"rev": cand.Rev, "nodes": nodesAny}
			if active, _ := st2.Data["active_node"].(string); active != "" && !ids[active] {
				delete(st2.Data, "active_node")
				cleared = true
			}
			if pending, _ := st2.Data["pending_node"].(string); pending != "" && !ids[pending] {
				delete(st2.Data, "pending_node")
			}
			if applied, _ := st2.Data["applied_node"].(string); applied != "" && !ids[applied] {
				delete(st2.Data, "applied_node")
			}
			return true, nil
		})
		if updateErr != nil {
			switch {
			case errors.Is(updateErr, context.DeadlineExceeded):
				return errCatalogTimeout
			case errors.Is(updateErr, errCatalogStale):
				return fmt.Errorf("устаревший план: ревизия настройки изменилась до замены каталога (ожидалась %d)", expected)
			case errors.Is(updateErr, errCatalogUpdate):
				return fmt.Errorf("подготовлено обновление: каталог не заменён")
			}
			return updateErr
		}
		s.syncLiveCatalog(saved)
		j.ReportProgress(100, 100)
		j.SetResult(map[string]any{
			"catalog_rev": cand.Rev, "config_rev": saved.Revision, "nodes_count": len(nodesAny),
			"active_node_cleared": cleared,
		})
		return nil
	})
	if serr != nil {
		if errors.Is(serr, jobs.ErrBusy) {
			return nil, protocol.NewError(protocol.KindBusy, "очередь заданий переполнена")
		}
		return nil, protocol.InternalError("приём задания обновления каталога")
	}
	result := map[string]any{"operation_id": id, "job_id": jobID, "state": "queued"}
	entry["status"] = "completed"
	entry["result"] = result
	if err := s.journal.Append(entry); err != nil {
		return nil, protocol.NewError(protocol.KindOutcomeUnknown, "итог задания требует сверки")
	}
	return result, nil
}

func ensureConnectionDefaults(data map[string]any) {
	if data["mode"] == nil {
		data["mode"] = "blocked"
		if data["routing_mode"] == "all" {
			data["mode"] = "all"
		}
	}
	if data["active_profile"] != nil || data["pending_profile"] != nil {
		return
	}
	if raw, exists := data["profiles"]; exists {
		if list, ok := raw.([]any); !ok || len(list) > 0 {
			return
		}
	}
	data["profiles"] = []any{map[string]any{"id": "default", "name": "Основной"}}
	data["active_profile"] = "default"
}
