package daemon

import (
	"context"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/component"
	"github.com/Blazeeers/bypass-manager/internal/kernel/operations"
	"github.com/Blazeeers/bypass-manager/internal/protocol"
	"github.com/Blazeeers/bypass-manager/internal/storage"
)

// Проверка узлов (§3.4): два раздельных вида — tcp (доступность порта) и
// request (реальный запрос через временный одноузловой движок). Результаты
// хранятся в st.Data["node_checks"] с временем проверки и отдаются в
// connection.nodes (checks) и connection.node_test (results). Имена узлов
// публичны (id), адреса — никогда; ошибки — только классы.

// NodeCheckResult — результат одной проверки узла.
type NodeCheckResult struct {
	NodeID    string `json:"node_id"`
	Kind      string `json:"kind"` // "tcp" | "request"
	OK        bool   `json:"ok"`
	LatencyMS int64  `json:"latency_ms"`
	CheckedAt string `json:"checked_at"` // RFC3339 UTC
	Error     string `json:"error,omitempty"`
}

// NodeProber — выполнение одной проверки узла (реализация — cmd/платформа).
type NodeProber interface {
	CheckNode(ctx context.Context, node component.Node, kind string) NodeCheckResult
}

const (
	nodeCheckKindsMax = 2
	nodeCheckNodesMax = 200
	nodeCheckRunDeadl = 10 * time.Minute
)

// nodeCheckTask — состояние одного прогона connection.node_test.
type nodeCheckTask struct {
	opID       string
	digest     string
	state      string // running | done | cancelled
	startedAt  string
	finishedAt string
	total      int
	mu         sync.Mutex
	doneCount  int
	results    []NodeCheckResult
	cancel     context.CancelFunc
	cancelled  atomic.Bool
	done       chan struct{}
}

type nodeCheckManager struct {
	mu    sync.Mutex
	tasks map[string]*nodeCheckTask
	order []string
}

func (s *Server) nodeCheckManager() *nodeCheckManager {
	s.nodeCheckMu.Lock()
	defer s.nodeCheckMu.Unlock()
	if s.nodeChecks == nil {
		s.nodeChecks = &nodeCheckManager{tasks: map[string]*nodeCheckTask{}}
	}
	return s.nodeChecks
}

func (m *nodeCheckManager) evictLocked() {
	const keep = 32
	for len(m.order) > keep {
		removed := false
		for i, id := range m.order {
			t := m.tasks[id]
			if t == nil || t.state == "running" {
				delete(m.tasks, id)
				m.order = append(m.order[:i], m.order[i+1:]...)
				removed = true
				break
			}
		}
		if !removed {
			return
		}
	}
}

func nodeCheckView(t *nodeCheckTask) map[string]any {
	t.mu.Lock()
	defer t.mu.Unlock()
	results := make([]NodeCheckResult, len(t.results))
	copy(results, t.results)
	return map[string]any{
		"operation_id": t.opID,
		"state":        t.state,
		"started_at":   t.startedAt,
		"finished_at":  t.finishedAt,
		"total":        t.total,
		"done":         t.doneCount,
		"results":      results,
	}
}

// handleConnectionNodeTest — RPC connection.node_test: фоновый прогон
// проверок узлов (tcp/request/both). action=start запускает прогон и
// сразу возвращает снимок; status читает снимок; cancel отменяет ctx.
// Повтор start с тем же operation_id идемпотентен, с другими параметрами —
// OPERATION_CONFLICT. Без подключённого NodeProber — FEATURE_UNAVAILABLE.
func (s *Server) handleConnectionNodeTest(params map[string]any) (map[string]any, *protocol.Error) {
	opID, _ := params["operation_id"].(string)
	if opID == "" || opID != strings.TrimSpace(opID) || len(opID) > 128 {
		return nil, protocol.InvalidParams("operation_id: непустая строка без пробелов по краям")
	}
	action, _ := params["action"].(string)
	if action == "" {
		action = "start"
	}
	kind, _ := params["kind"].(string)
	if kind == "" {
		kind = "both"
	}
	switch action {
	case "start", "status", "cancel":
	default:
		return nil, protocol.InvalidParams("action: start|status|cancel")
	}
	if kind != "tcp" && kind != "request" && kind != "both" {
		return nil, protocol.InvalidParams("kind: tcp|request|both")
	}
	prober := s.nodeProberSnapshot()
	if prober == nil {
		return nil, protocol.NewError(protocol.KindFeatureUnavailable, "проверка узлов недоступна: нет проера")
	}
	m := s.nodeCheckManager()
	nodeID, _ := params["node_id"].(string)
	switch action {
	case "status":
		m.mu.Lock()
		t, ok := m.tasks[opID]
		m.mu.Unlock()
		if !ok {
			return nil, protocol.InvalidParams("неизвестный прогон проверок узлов: " + opID)
		}
		return nodeCheckView(t), nil
	case "cancel":
		m.mu.Lock()
		t, ok := m.tasks[opID]
		m.mu.Unlock()
		if !ok {
			return nil, protocol.InvalidParams("неизвестный прогон проверок узлов: " + opID)
		}
		if t.state == "running" {
			t.cancelled.Store(true)
			cancel := t.cancel
			done := t.done
			cancel()
			select {
			case <-done:
			case <-time.After(2 * time.Second):
				// Прогон не завершился за отведённое время; снимок
				// покажет фактическое состояние (отмена запрошена).
			}
		}
		return nodeCheckView(t), nil
	}

	digest := operations.Fingerprint(params)
	m.mu.Lock()
	if t, ok := m.tasks[opID]; ok {
		if t.digest != digest {
			m.mu.Unlock()
			return nil, protocol.NewError(protocol.KindOperationConflict, "operation_id уже занят")
		}
		view := nodeCheckView(t)
		m.mu.Unlock()
		return view, nil
	}
	m.mu.Unlock()

	st, err := s.store.Load()
	if err != nil {
		return nil, protocol.InternalError("чтение каталога")
	}
	catalog, _ := st.Data["catalog"].(map[string]any)
	nodes := []any{}
	if catalog != nil {
		if list, ok := catalog["nodes"].([]any); ok {
			nodes = list
		}
	}
	if nodeID != "" && !catalogHasNode(nodes, nodeID) {
		return nil, protocol.InvalidParams("неизвестный узел: " + nodeID)
	}
	ids := []string{}
	for _, item := range nodes {
		obj, ok := item.(map[string]any)
		if !ok {
			continue
		}
		id, _ := obj["id"].(string)
		if id == "" {
			continue
		}
		if nodeID != "" && id != nodeID {
			continue
		}
		ids = append(ids, id)
	}
	if len(ids) == 0 {
		return nil, protocol.InvalidParams("нет узлов каталога для проверки")
	}
	if len(ids) > nodeCheckNodesMax {
		return nil, protocol.InvalidParams("лимит проверки: не более 200 узлов")
	}
	kinds := []string{"tcp", "request"}
	if kind != "both" {
		kinds = []string{kind}
	}
	total := len(ids) * len(kinds)

	ctx, cancel := context.WithTimeout(context.Background(), nodeCheckRunDeadl)
	task := &nodeCheckTask{
		opID:      opID,
		digest:    digest,
		state:     "running",
		startedAt: time.Now().UTC().Format(time.RFC3339),
		total:     total,
		cancel:    cancel,
		done:      make(chan struct{}),
	}
	m.mu.Lock()
	if t, ok := m.tasks[opID]; ok {
		// Гонка двух одновременных start с одним operation_id.
		if t.digest != digest {
			m.mu.Unlock()
			return nil, protocol.NewError(protocol.KindOperationConflict, "operation_id уже занят")
		}
		m.mu.Unlock()
		cancel()
		return nodeCheckView(t), nil
	}
	m.tasks[opID] = task
	m.order = append(m.order, opID)
	m.evictLocked()
	m.mu.Unlock()
	go s.runNodeChecks(task, ctx, cancel, prober, ids, kinds)
	return nodeCheckView(task), nil
}

// runNodeChecks обходит пары (узел, kind) с параллелизмом 2; каждый
// результат сразу сохраняется в st.Data["node_checks"]. Узел, не
// загрузившийся с диска, получает результат с классом "no_endpoint".
func (s *Server) runNodeChecks(t *nodeCheckTask, ctx context.Context, cancel context.CancelFunc, prober NodeProber, ids, kinds []string) {
	defer close(t.done)
	defer cancel()
	sem := make(chan struct{}, nodeCheckKindsMax)
	var wg sync.WaitGroup
pairs:
	for _, id := range ids {
		node, lerr := component.Load(s.privateComponentsDir(), id)
		for _, kind := range kinds {
			if ctx.Err() != nil {
				break pairs
			}
			wg.Add(1)
			sem <- struct{}{}
			go func(id, kind string, node component.Node, lerr error) {
				defer wg.Done()
				defer func() { <-sem }()
				var res NodeCheckResult
				if lerr != nil {
					res = NodeCheckResult{Kind: kind, Error: "no_endpoint"}
				} else {
					res = prober.CheckNode(ctx, node, kind)
				}
				if res.Kind == "" {
					res.Kind = kind
				}
				res.NodeID = id
				if res.CheckedAt == "" {
					res.CheckedAt = time.Now().UTC().Format(time.RFC3339)
				}
				t.mu.Lock()
				t.results = append(t.results, res)
				t.doneCount++
				t.mu.Unlock()
				s.saveNodeCheck(id, res)
			}(id, kind, node, lerr)
		}
	}
	wg.Wait()
	t.mu.Lock()
	if t.cancelled.Load() {
		t.state = "cancelled"
	} else {
		t.state = "done"
	}
	t.finishedAt = time.Now().UTC().Format(time.RFC3339)
	t.mu.Unlock()
}

// saveNodeCheck сохраняет результат в st.Data["node_checks"][nodeID][kind]
// (атомарно, тем же путём, что и другие места сохраняют Data). Сбой записи
// не отменяет прогон: снимок задачи в RAM верен.
func (s *Server) saveNodeCheck(nodeID string, res NodeCheckResult) {
	_, _ = s.store.Save(func(st *storage.State) {
		checks, _ := st.Data["node_checks"].(map[string]any)
		if checks == nil {
			checks = map[string]any{}
		}
		per, _ := checks[nodeID].(map[string]any)
		if per == nil {
			per = map[string]any{}
		}
		per[res.Kind] = res
		checks[nodeID] = per
		st.Data["node_checks"] = checks
	})
}

// SetNodeProber задаёт проер проверок узлов (вызывается cmd до Start;
// nil — connection.node_test отвечает FEATURE_UNAVAILABLE).
func (s *Server) SetNodeProber(p NodeProber) {
	s.nodeCheckMu.Lock()
	s.nodeProber = p
	s.nodeCheckMu.Unlock()
}

// nodeProberSnapshot — снимок проера под блокировкой.
func (s *Server) nodeProberSnapshot() NodeProber {
	s.nodeCheckMu.Lock()
	defer s.nodeCheckMu.Unlock()
	return s.nodeProber
}
