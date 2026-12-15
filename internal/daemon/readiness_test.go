package daemon

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/Blazeeers/bypass-manager/internal/protocol"
	"github.com/Blazeeers/bypass-manager/internal/storage"
)

// seedValidProfile создаёт минимальный валидный профиль через публичные
// операции (settings.patch -> profiles.apply -> connection.select) и
// возвращает актуальную ревизию настроек (DS4-01: положительный старт
// сеанса возможен только с настроенным профилем).
func seedValidProfile(t *testing.T, s *Server) int {
	t.Helper()
	out, e := s.dispatch("settings.patch", map[string]any{
		"operation_id": "seed-settings",
		"patch": map[string]any{
			"mode":     "all",
			"profiles": []any{map[string]any{"id": "default", "name": "Default"}},
			"catalog":  map[string]any{"rev": json.Number("1"), "nodes": []any{map[string]any{"id": "node-a", "name": "Node A"}}},
		},
		"expected_config_rev": json.Number("0"),
	})
	if e != nil {
		t.Fatalf("seed settings.patch: %v", e)
	}
	rev := revOf(t, out)
	out, e = s.dispatch("profiles.apply", map[string]any{
		"operation_id":        "seed-profile",
		"profile_id":          "default",
		"expected_config_rev": json.Number(fmtRev(rev)),
	})
	if e != nil {
		t.Fatalf("seed profiles.apply: %v", e)
	}
	rev = revOf(t, out)
	out, e = s.dispatch("connection.select", map[string]any{
		"operation_id":        "seed-node",
		"node_id":             "node-a",
		"expected_config_rev": json.Number(fmtRev(rev)),
		"catalog_rev":         json.Number("1"),
	})
	if e != nil {
		t.Fatalf("seed connection.select: %v", e)
	}
	return revOf(t, out)
}

func missingOf(t *testing.T, e *protocol.Error) []string {
	t.Helper()
	if e == nil || e.Data == nil {
		return nil
	}
	obj, ok := e.Data.(map[string]any)
	if !ok {
		return nil
	}
	switch v := obj["missing"].(type) {
	case []string:
		return v
	case []any:
		out := make([]string, 0, len(v))
		for _, item := range v {
			if s, ok := item.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

func containsItem(items []string, want string) bool {
	for _, item := range items {
		if item == want {
			return true
		}
	}
	return false
}

// TestEmptyProfileHasNoFalseSession — DS4-01: на пустом профиле worker Ready,
// но connection.start не создаёт ложный сеанс: отказ BUSY со списком
// недостающей конфигурации, состояние и ревизия не меняются, готовность
// диагностики остаётся доступной (health ok, checks.run принимается).
func TestEmptyProfileHasNoFalseSession(t *testing.T) {
	s, _ := startDaemonWithFakeWorker(t)
	s.SetChecksRun(func(ctx context.Context, id string, task map[string]any) (map[string]any, error) {
		return map[string]any{"probe": "ok"}, nil
	})
	_, e := s.dispatch("connection.start", map[string]any{
		"operation_id":        "start-empty",
		"expected_config_rev": json.Number("0"),
	})
	if e == nil || e.Kind != protocol.KindBusy {
		t.Fatalf("connection.start на пустом профиле = %v, хотим BUSY", e)
	}
	missing := missingOf(t, e)
	for _, want := range []string{"mode", "active_profile", "catalog"} {
		if !containsItem(missing, want) {
			t.Errorf("missing = %v, хотим %s", missing, want)
		}
	}
	snap, perr := s.dispatch("state.get", nil)
	if perr != nil {
		t.Fatal(perr)
	}
	if intFromValue(snap["revision"]) != 0 {
		t.Errorf("ревизия изменилась на отвергнутом старте: %v", snap["revision"])
	}
	data, _ := snap["data"].(map[string]any)
	if conn, ok := data["connection"].(map[string]any); ok && conn["status"] == "running" {
		t.Fatalf("ложный running в state.get: %v", conn)
	}
	// Готовность диагностики без пользовательских функций.
	h, perr := s.dispatch("core.health", nil)
	if perr != nil {
		t.Fatal(perr)
	}
	if h["status"] != "ok" {
		t.Errorf("health.status = %v, хотим ok (диагностика доступна)", h["status"])
	}
	rd, _ := h["readiness"].(map[string]any)
	wantRD := map[string]any{
		"api": true, "storage": true, "worker": true, "diagnostics_worker": true,
		"config": false, "session": false,
	}
	for key, want := range wantRD {
		if rd[key] != want {
			t.Errorf("readiness.%s = %v, хотим %v (readiness=%v)", key, rd[key], want, rd)
		}
	}
	sess, _ := h["session"].(map[string]any)
	if sess["state"] != "stopped" {
		t.Errorf("session.state = %v, хотим stopped", sess["state"])
	}
	if intFromValue(sess["generation"]) != 0 {
		t.Errorf("session.generation = %v, хотим 0", sess["generation"])
	}
	// Диагностика (checks.run) работает на пустом профиле.
	out, perr := s.dispatch("checks.run", map[string]any{
		"operation_id": "diag-empty",
		"targets":      []any{"http://127.0.0.1:1/"},
	})
	if perr != nil {
		t.Fatalf("checks.run на пустом профиле: %v", perr)
	}
	if out["job_id"] == nil || out["state"] != "queued" {
		t.Errorf("checks.run = %v", out)
	}
}

// TestConnectionStartRequiresCompleteConfig — DS4-01: отказ до создания
// сеанса на каждом неполном наборе конфигурации; ревизия не меняется.
func TestConnectionStartRequiresCompleteConfig(t *testing.T) {
	cases := []struct {
		name    string
		seed    func(t *testing.T, s *Server) int
		missing string
	}{
		{
			name: "только mode",
			seed: func(t *testing.T, s *Server) int {
				out, e := s.dispatch("settings.patch", map[string]any{
					"operation_id": "cfg-mode", "patch": map[string]any{"mode": "all"}, "expected_config_rev": json.Number("0"),
				})
				if e != nil {
					t.Fatal(e)
				}
				return revOf(t, out)
			},
			missing: "active_profile",
		},
		{
			name: "нет каталога",
			seed: func(t *testing.T, s *Server) int {
				out, e := s.dispatch("settings.patch", map[string]any{
					"operation_id": "cfg-profiles",
					"patch": map[string]any{
						"mode":     "all",
						"profiles": []any{map[string]any{"id": "default", "name": "Default"}},
					},
					"expected_config_rev": json.Number("0"),
				})
				if e != nil {
					t.Fatal(e)
				}
				_ = revOf(t, out)
				// DS2-02: profiles.apply теперь требует каталог, поэтому
				// состояние «профиль выбран, каталога нет» создаём напрямую
				// в хранилище (устаревшее/частичное состояние).
				st, err := s.store.Save(func(st2 *storage.State) {
					st2.Data["active_profile"] = "default"
				})
				if err != nil {
					t.Fatal(err)
				}
				return st.Revision
			},
			missing: "catalog",
		},
		{
			name: "нет active_node",
			seed: func(t *testing.T, s *Server) int {
				out, e := s.dispatch("settings.patch", map[string]any{
					"operation_id": "cfg-catalog",
					"patch": map[string]any{
						"mode":     "all",
						"profiles": []any{map[string]any{"id": "default", "name": "Default"}},
						"catalog":  map[string]any{"rev": json.Number("1"), "nodes": []any{map[string]any{"id": "node-a", "name": "Node A"}}},
					},
					"expected_config_rev": json.Number("0"),
				})
				if e != nil {
					t.Fatal(e)
				}
				rev := revOf(t, out)
				out, e = s.dispatch("profiles.apply", map[string]any{
					"operation_id": "cfg-apply-node", "profile_id": "default", "expected_config_rev": json.Number(fmtRev(rev)),
				})
				if e != nil {
					t.Fatal(e)
				}
				return revOf(t, out)
			},
			missing: "active_node",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, _ := startDaemonWithFakeWorker(t)
			rev := tc.seed(t, s)
			_, e := s.dispatch("connection.start", map[string]any{
				"operation_id":        "start-partial-" + tc.name,
				"expected_config_rev": json.Number(fmtRev(rev)),
			})
			if e == nil || e.Kind != protocol.KindBusy {
				t.Fatalf("connection.start = %v, хотим BUSY", e)
			}
			if missing := missingOf(t, e); !containsItem(missing, tc.missing) {
				t.Errorf("missing = %v, хотим %s", missing, tc.missing)
			}
			st, err := s.store.Load()
			if err != nil {
				t.Fatal(err)
			}
			if st.Revision != rev {
				t.Errorf("ревизия после отказа = %d, хотим %d", st.Revision, rev)
			}
			if status := connStatus(st); status == "running" || status == "starting" {
				t.Errorf("отвергнутый старт оставил состояние %q", status)
			}
		})
	}
}

// TestSessionTransitionTable — DS4-01: явная таблица переходов шести
// состояний; поколение растёт только при входе в starting.
func TestSessionTransitionTable(t *testing.T) {
	allowed := map[[2]string]bool{
		{"stopped", "starting"}:  true,
		{"starting", "running"}:  true,
		{"starting", "degraded"}: true,
		{"starting", "stopping"}: true,
		{"running", "starting"}:  true,
		{"running", "stopping"}:  true,
		{"running", "degraded"}:  true,
		{"running", "stopped"}:   true,
		{"starting", "recovery"}: true,
		{"stopping", "recovery"}: true,
		{"degraded", "starting"}: true,
		{"degraded", "stopping"}: true,
		{"degraded", "stopped"}:  true,
		{"stopping", "stopped"}:  true,
		{"stopping", "degraded"}: true,
		{"recovery", "starting"}: true,
		{"recovery", "stopping"}: true,
		{"recovery", "stopped"}:  true,
	}
	states := []string{"stopped", "starting", "running", "stopping", "degraded", "recovery"}
	for _, from := range states {
		for _, to := range states {
			st := &storage.State{Revision: 1, Data: map[string]any{}}
			if from != "stopped" {
				setConnStatus(st, from)
			}
			genBefore := connGeneration(st)
			err := transitionSession(st, to, "test")
			want := allowed[[2]string{from, to}]
			if want && err != nil {
				t.Errorf("%s -> %s отклонён: %v", from, to, err)
			}
			if !want && err == nil {
				t.Errorf("%s -> %s разрешён, а не должен", from, to)
			}
			if want {
				if connStatus(st) != to {
					t.Errorf("%s -> %s: статус %q", from, to, connStatus(st))
				}
				conn, _ := st.Data["connection"].(map[string]any)
				if conn["observation"] != "test" {
					t.Errorf("%s -> %s: observation = %v", from, to, conn["observation"])
				}
				wantGen := genBefore
				if to == "starting" {
					wantGen = genBefore + 1
				}
				if got := intFromValue(conn["generation"]); got != wantGen {
					t.Errorf("%s -> %s: generation = %d, хотим %d", from, to, got, wantGen)
				}
			}
		}
	}
}

// TestCrashResidueEntersRecovery — DS4-01: незавершённый переход
// (starting/stopping), переживший перезапуск демона, при сверке старта
// переводится в recovery и виден клиенту до разрешения новым стартом.
func TestCrashResidueEntersRecovery(t *testing.T) {
	dir := t.TempDir()
	s1 := newServerWithFakeWorker(t, dir)
	seedValidProfile(t, s1)
	if _, err := s1.store.Save(func(st *storage.State) {
		setConnStatus(st, "starting")
	}); err != nil {
		t.Fatal(err)
	}
	s1.Stop()

	s2 := newServerWithFakeWorker(t, dir)
	snap, e := s2.dispatch("state.get", nil)
	if e != nil {
		t.Fatal(e)
	}
	data, _ := snap["data"].(map[string]any)
	conn, _ := data["connection"].(map[string]any)
	if conn["status"] != "recovery" {
		t.Fatalf("после перезапуска connection.status = %v, хотим recovery", conn["status"])
	}
	if conn["observation"] != "startup_reconcile" {
		t.Errorf("observation = %v, хотим startup_reconcile", conn["observation"])
	}
	rev := intFromValue(snap["revision"])
	out, perr := s2.dispatch("connection.start", map[string]any{
		"operation_id":        "start-after-crash",
		"expected_config_rev": json.Number(fmtRev(rev)),
	})
	if perr != nil {
		t.Fatalf("старт из recovery: %v", perr)
	}
	if out["status"] != "running" {
		t.Fatalf("старт из recovery = %v", out)
	}
	if intFromValue(out["generation"]) != 1 {
		t.Errorf("generation = %v, хотим 1", out["generation"])
	}
}

// TestHealthShowsDegradedSessionWhenWorkerDown — DS4-01: сохранённый
// running без живого worker не выдаётся за работающий сеанс: health честно
// показывает degraded и readiness.session=false.
func TestHealthShowsDegradedSessionWhenWorkerDown(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.store.Save(func(st *storage.State) { setConnStatus(st, "running") }); err != nil {
		t.Fatal(err)
	}
	h, perr := s.handleHealth()
	if perr != nil {
		t.Fatal(perr)
	}
	rd, _ := h["readiness"].(map[string]any)
	if rd["api"] != true || rd["worker"] != false || rd["session"] != false {
		t.Errorf("readiness = %v", rd)
	}
	sess, _ := h["session"].(map[string]any)
	if sess["state"] != "degraded" {
		t.Errorf("session.state = %v, хотим degraded", sess["state"])
	}
	if reason, _ := sess["reason"].(string); !strings.Contains(reason, "worker") {
		t.Errorf("reason = %v", sess["reason"])
	}
}
