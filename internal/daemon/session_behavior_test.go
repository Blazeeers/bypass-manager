package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/protocol"
	"github.com/Blazeeers/bypass-manager/internal/storage"
)

type sessionBehaviorDoc struct {
	SchemaVersion int                    `json:"schema_version"`
	States        []string               `json:"states"`
	Actions       []string               `json:"actions"`
	Transitions   []sessionBehaviorRow   `json:"transitions"`
	Events        []sessionBehaviorEvent `json:"events"`
	GraphEdges    []sessionBehaviorEdge  `json:"graph_edges"`
}

type sessionBehaviorRow struct {
	State      string   `json:"state"`
	Action     string   `json:"action"`
	Conditions []string `json:"conditions"`
	Outcomes   []string `json:"outcomes"`
	Effects    []string `json:"effects"`
	Tests      []string `json:"tests"`
	Notes      string   `json:"notes,omitempty"`
}

type sessionBehaviorEvent struct {
	Name       string   `json:"name"`
	From       string   `json:"from"`
	To         string   `json:"to"`
	Conditions []string `json:"conditions"`
	Effects    []string `json:"effects"`
	Tests      []string `json:"tests"`
	Notes      string   `json:"notes,omitempty"`
}

type sessionBehaviorEdge struct {
	From  string `json:"from"`
	To    string `json:"to"`
	Label string `json:"label"`
}

func renderSessionGraph(edges []sessionBehaviorEdge) string {
	sorted := append([]sessionBehaviorEdge(nil), edges...)
	sort.Slice(sorted, func(i, j int) bool {
		if sorted[i].From != sorted[j].From {
			return sorted[i].From < sorted[j].From
		}
		if sorted[i].To != sorted[j].To {
			return sorted[i].To < sorted[j].To
		}
		return sorted[i].Label < sorted[j].Label
	})
	var b strings.Builder
	b.WriteString("stateDiagram-v2\n")
	for _, e := range sorted {
		fmt.Fprintf(&b, "    %s --> %s : %s\n", e.From, e.To, e.Label)
	}
	return b.String()
}

func collectRepoTests(t *testing.T, roots ...string) map[string]bool {
	t.Helper()
	re := regexp.MustCompile(`(?m)^func (Test[A-Za-z0-9_]+)\(`)
	found := map[string]bool{}
	for _, root := range roots {
		if err := filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
			if err != nil {
				return err
			}
			if info.IsDir() || !strings.HasSuffix(path, "_test.go") {
				return nil
			}
			raw, rerr := os.ReadFile(path)
			if rerr != nil {
				return rerr
			}
			for _, m := range re.FindAllStringSubmatch(string(raw), -1) {
				found[m[1]] = true
			}
			return nil
		}); err != nil {
			t.Fatalf("обход %s: %v", root, err)
		}
	}
	return found
}

func checkBehaviorTests(t *testing.T, where string, names []string, existing map[string]bool) {
	t.Helper()
	if len(names) == 0 {
		t.Errorf("%s: пустой список tests", where)
		return
	}
	for _, name := range names {
		if !strings.HasPrefix(name, "Test") {
			t.Errorf("%s: %q не имя Go-теста", where, name)
		}
		if !existing[name] {
			t.Errorf("%s: тест %q не найден в *_test.go (internal/tests/cmd)", where, name)
		}
	}
}

// TestSessionBehavior — contracts/behavior/session.json покрывает все 24 пары
// state×action, ссылается на реальные Go-тесты, а session.mmd совпадает с
// детерминированной генерацией из graph_edges (сортировка from,to,label).
func TestSessionBehavior(t *testing.T) {
	raw, err := os.ReadFile("../../contracts/behavior/session.json")
	if err != nil {
		t.Fatalf("чтение session.json: %v", err)
	}
	var doc sessionBehaviorDoc
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("разбор session.json: %v", err)
	}
	if doc.SchemaVersion != 1 {
		t.Errorf("schema_version = %d, хотим 1", doc.SchemaVersion)
	}
	wantStates := map[string]bool{
		"stopped": true, "starting": true, "running": true,
		"stopping": true, "degraded": true, "recovery": true,
	}
	wantActions := map[string]bool{
		"connection.start": true, "connection.stop": true,
		"connection.restart": true, "panic.disable_all": true,
	}
	if len(doc.States) != len(wantStates) {
		t.Errorf("states = %v, хотим ровно %d состояния", doc.States, len(wantStates))
	}
	seenStates := map[string]bool{}
	for _, st := range doc.States {
		if !wantStates[st] {
			t.Errorf("неизвестное состояние %q", st)
		}
		if seenStates[st] {
			t.Errorf("дубль состояния %q", st)
		}
		seenStates[st] = true
	}
	if len(doc.Actions) != len(wantActions) {
		t.Errorf("actions = %v, хотим ровно %d действия", doc.Actions, len(wantActions))
	}
	seenActions := map[string]bool{}
	for _, action := range doc.Actions {
		if !wantActions[action] {
			t.Errorf("неизвестное действие %q", action)
		}
		if seenActions[action] {
			t.Errorf("дубль действия %q", action)
		}
		seenActions[action] = true
	}

	existingTests := collectRepoTests(t, "../../internal", "../../tests", "../../cmd")
	if len(existingTests) == 0 {
		t.Fatal("не найдено ни одного Test-функции")
	}

	pairs := map[string]bool{}
	covered := map[[2]string]bool{}
	for i, row := range doc.Transitions {
		key := [2]string{row.State, row.Action}
		where := fmt.Sprintf("transitions[%d] %s/%s", i, row.State, row.Action)
		if !wantStates[row.State] {
			t.Errorf("%s: неизвестное состояние %q", where, row.State)
		}
		if !wantActions[row.Action] {
			t.Errorf("%s: неизвестное действие %q", where, row.Action)
		}
		if covered[key] {
			t.Errorf("%s: дубль пары state×action", where)
		}
		covered[key] = true
		pairs[strings.Join(key[:], "|")] = true
		if len(row.Conditions) == 0 {
			t.Errorf("%s: пустые conditions", where)
		}
		if len(row.Outcomes) == 0 {
			t.Errorf("%s: пустые outcomes", where)
		}
		if len(row.Effects) == 0 {
			t.Errorf("%s: пустые effects", where)
		}
		for _, list := range [][]string{row.Conditions, row.Outcomes, row.Effects} {
			for _, item := range list {
				if strings.TrimSpace(item) == "" {
					t.Errorf("%s: пустой элемент списка", where)
				}
			}
		}
		checkBehaviorTests(t, where, row.Tests, existingTests)
	}
	if len(doc.Transitions) != 24 {
		t.Errorf("transitions = %d, хотим 24", len(doc.Transitions))
	}
	for st := range wantStates {
		for action := range wantActions {
			if !covered[[2]string{st, action}] {
				t.Errorf("нет пары state×action: %s × %s", st, action)
			}
		}
	}

	wantEvents := map[string]bool{"worker_ready": true, "worker_lost": true, "daemon_restart": true}
	seenEvents := map[string]bool{}
	if len(doc.Events) != len(wantEvents) {
		t.Errorf("events = %d, хотим %d", len(doc.Events), len(wantEvents))
	}
	for i, ev := range doc.Events {
		where := fmt.Sprintf("events[%d] %s", i, ev.Name)
		if !wantEvents[ev.Name] {
			t.Errorf("%s: неизвестное событие", where)
		}
		if seenEvents[ev.Name] {
			t.Errorf("%s: дубль события", where)
		}
		seenEvents[ev.Name] = true
		if strings.TrimSpace(ev.From) == "" || strings.TrimSpace(ev.To) == "" {
			t.Errorf("%s: пустые from/to", where)
		}
		if len(ev.Conditions) == 0 || len(ev.Effects) == 0 {
			t.Errorf("%s: пустые conditions/effects", where)
		}
		checkBehaviorTests(t, where, ev.Tests, existingTests)
	}
	for name := range wantEvents {
		if !seenEvents[name] {
			t.Errorf("нет события %q", name)
		}
	}

	if len(doc.GraphEdges) == 0 {
		t.Fatal("graph_edges пуст")
	}
	seenEdges := map[string]bool{}
	inGraph := map[string]bool{}
	for i, edge := range doc.GraphEdges {
		where := fmt.Sprintf("graph_edges[%d] %s->%s", i, edge.From, edge.To)
		if !wantStates[edge.From] || !wantStates[edge.To] {
			t.Errorf("%s: состояние вне states", where)
		}
		if strings.TrimSpace(edge.Label) == "" {
			t.Errorf("%s: пустая метка", where)
		}
		k := edge.From + "\x00" + edge.To + "\x00" + edge.Label
		if seenEdges[k] {
			t.Errorf("%s: дубль ребра", where)
		}
		seenEdges[k] = true
		inGraph[edge.From] = true
		inGraph[edge.To] = true
	}
	for st := range wantStates {
		if !inGraph[st] {
			t.Errorf("состояние %q не участвует ни в одном ребре Mermaid", st)
		}
	}

	mmdRaw, err := os.ReadFile("../../contracts/behavior/session.mmd")
	if err != nil {
		t.Fatalf("чтение session.mmd: %v", err)
	}
	wantGraph := renderSessionGraph(doc.GraphEdges)
	if actual := string(mmdRaw); actual != wantGraph {
		t.Fatalf("contracts/behavior/session.mmd устарел; перегенерируйте из graph_edges\n--- ожидалось ---\n%s--- фактически ---\n%s", wantGraph, actual)
	}
}

// TestSessionBehaviorStateTransitions — минимальное поведенческое покрытие
// пар state×action, у которых не было прямого теста: запрет starting/stopping
// -> starting, stop из degraded/recovery, restart из degraded/recovery и panic
// из переходных/деградированных состояний.
func TestSessionBehaviorStateTransitions(t *testing.T) {
	t.Run("start_from_starting_and_stopping", func(t *testing.T) {
		for _, state := range []string{SessionStarting, SessionStopping} {
			t.Run(state, func(t *testing.T) {
				s, _ := startDaemonWithFakeWorker(t)
				seedValidProfile(t, s)
				st, err := s.store.Save(func(st *storage.State) { setConnStatus(st, state) })
				if err != nil {
					t.Fatal(err)
				}
				params := map[string]any{
					"operation_id":        "behavior-start-" + state,
					"expected_config_rev": json.Number(fmtRev(st.Revision)),
				}
				out, e := s.dispatch("connection.start", params)
				if out != nil || e == nil || e.Kind != protocol.KindInternalError {
					t.Fatalf("start из %s: out=%v err=%v, хотим INTERNAL_ERROR", state, out, e)
				}
				loaded, err := s.store.Load()
				if err != nil {
					t.Fatal(err)
				}
				if connStatus(loaded) != state {
					t.Errorf("состояние изменилось: %q -> %q", state, connStatus(loaded))
				}
				if rec, _ := s.journal.FindOperation(params["operation_id"].(string)); rec == nil || rec["status"] != "pending" {
					t.Errorf("журнал после ошибки перехода = %v, хотим pending", rec)
				}
				if _, e2 := s.dispatch("connection.start", params); e2 == nil || e2.Kind != protocol.KindOutcomeUnknown {
					t.Errorf("повтор pending = %v, хотим OUTCOME_UNKNOWN", e2)
				}
			})
		}
	})

	t.Run("restart_from_starting_and_stopping", func(t *testing.T) {
		for _, state := range []string{SessionStarting, SessionStopping} {
			t.Run(state, func(t *testing.T) {
				s, _ := startDaemonWithFakeWorker(t)
				seedValidProfile(t, s)
				st, err := s.store.Save(func(st *storage.State) { setConnStatus(st, state) })
				if err != nil {
					t.Fatal(err)
				}
				params := map[string]any{
					"operation_id":        "behavior-restart-" + state,
					"expected_config_rev": json.Number(fmtRev(st.Revision)),
				}
				out, e := s.dispatch("connection.restart", params)
				if out != nil || e == nil || e.Kind != protocol.KindInternalError {
					t.Fatalf("restart из %s: out=%v err=%v, хотим INTERNAL_ERROR", state, out, e)
				}
				loaded, err := s.store.Load()
				if err != nil {
					t.Fatal(err)
				}
				if connStatus(loaded) != state {
					t.Errorf("состояние изменилось: %q -> %q", state, connStatus(loaded))
				}
				if rec, _ := s.journal.FindOperation(params["operation_id"].(string)); rec == nil || rec["status"] != "pending" {
					t.Errorf("журнал после ошибки перехода = %v, хотим pending", rec)
				}
			})
		}
	})

	t.Run("stop_from_degraded_and_recovery", func(t *testing.T) {
		for _, state := range []string{SessionDegraded, SessionRecovery} {
			t.Run(state, func(t *testing.T) {
				s, _ := startDaemonWithFakeWorker(t)
				st, err := s.store.Save(func(st *storage.State) { setConnStatus(st, state) })
				if err != nil {
					t.Fatal(err)
				}
				out, e := s.dispatch("connection.stop", map[string]any{
					"operation_id":        "behavior-stop-" + state,
					"expected_config_rev": json.Number(fmtRev(st.Revision)),
				})
				if e != nil || out["status"] != SessionStopped {
					t.Fatalf("stop из %s: out=%v err=%v, хотим stopped", state, out, e)
				}
			})
		}
	})

	t.Run("restart_from_degraded_and_recovery", func(t *testing.T) {
		for _, state := range []string{SessionDegraded, SessionRecovery} {
			t.Run(state, func(t *testing.T) {
				s, _ := startDaemonWithFakeWorker(t)
				seedValidProfile(t, s)
				s.restartWorkerFn = func(context.Context) error { return nil }
				s.waitWorkerFn = func(context.Context, int64, time.Duration) (bool, string) { return true, "" }
				st, err := s.store.Save(func(st *storage.State) { setConnStatus(st, state) })
				if err != nil {
					t.Fatal(err)
				}
				out, e := s.dispatch("connection.restart", map[string]any{
					"operation_id":        "behavior-restart-allowed-" + state,
					"expected_config_rev": json.Number(fmtRev(st.Revision)),
				})
				if e != nil || out["status"] != SessionRunning {
					t.Fatalf("restart из %s: out=%v err=%v, хотим running", state, out, e)
				}
			})
		}
	})

	t.Run("panic_from_transitional_states", func(t *testing.T) {
		for _, state := range []string{SessionStopping, SessionDegraded, SessionRecovery} {
			t.Run(state, func(t *testing.T) {
				s, _ := startDaemonWithFakeWorker(t)
				if _, err := s.store.Save(func(st *storage.State) {
					conn := connMap(st)
					conn["status"] = state
					conn["generation"] = 2
					conn["observation"] = ObsPending
				}); err != nil {
					t.Fatal(err)
				}
				opID := "behavior-panic-" + state
				out, e := s.dispatch("panic.disable_all", map[string]any{"operation_id": opID})
				if e != nil {
					t.Fatalf("panic из %s: %v", state, e)
				}
				if out["session"] != SessionStopped || out["panic_disabled"] != true {
					t.Fatalf("panic из %s: %v", state, out)
				}
				st, err := s.store.Load()
				if err != nil {
					t.Fatal(err)
				}
				if connStatus(st) != SessionStopped || st.Data["panic_disabled"] != true {
					t.Errorf("состояние после panic из %s: status=%q panic_disabled=%v", state, connStatus(st), st.Data["panic_disabled"])
				}
			})
		}
	})
}
