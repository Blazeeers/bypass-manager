package daemon

// Сценарии S01–S10 этапа 3: каждый сценарий исполняется дважды с
// независимыми временными профилями (свежий демон и каталог на запуск);
// сравниваются ответ, эффекты (счётчик запусков), поколение, ревизия и
// журнал. Один и тот же реальный эффект не исполняется дважды (S09).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/kernel/session"
	"github.com/Blazeeers/bypass-manager/internal/protocol"
	"github.com/Blazeeers/bypass-manager/internal/storage"
	"github.com/Blazeeers/bypass-manager/internal/supervisor"
)

// scenarioResult — снимок результата сценария: ответ, эффекты, состояние и
// журнал (метки времени исключены — сравнимы между запусками).
type scenarioResult struct {
	Response   string
	OutStatus  string
	Spawns     int64
	State      string
	Generation int
	Revision   int
	Journal    []string
}

func captureScenario(t *testing.T, s *Server, dir string, spawns *atomic.Int64, out map[string]any, e *protocol.Error) scenarioResult {
	t.Helper()
	r := scenarioResult{Response: "ok", OutStatus: "", Spawns: spawns.Load()}
	if e != nil {
		r.Response = "err:" + string(e.Kind)
		if d, ok := e.Data.(map[string]any); ok {
			if code, _ := d["reason_code"].(string); code != "" {
				r.Response += ":" + code
			}
			if st, _ := d["status"].(string); st != "" {
				r.Response += ":status=" + st
			}
		}
	} else {
		r.OutStatus, _ = out["status"].(string)
	}
	snap, se := s.dispatch("state.get", nil)
	if se != nil {
		t.Fatal(se)
	}
	r.Revision = intFromValue(snap["revision"])
	data, _ := snap["data"].(map[string]any)
	conn, _ := data["connection"].(map[string]any)
	rawStatus, _ := conn["status"].(string)
	r.State = normalizeSessionState(rawStatus)
	r.Generation = intFromValue(conn["generation"])
	j := storage.NewJournal(dir)
	recs, je := j.ReadLast(100)
	if je != nil {
		t.Fatal(je)
	}
	for _, rec := range recs {
		id, _ := rec["operation_id"].(string)
		method, _ := rec["method"].(string)
		status, _ := rec["status"].(string)
		code := ""
		if res, _ := rec["result"].(map[string]any); res != nil {
			code, _ = res["reason_code"].(string)
		}
		r.Journal = append(r.Journal, id+"|"+method+"|"+status+"|"+code)
	}
	return r
}

func runScenarioTwice(t *testing.T, name string, fn func(t *testing.T) scenarioResult) {
	t.Helper()
	first := fn(t)
	second := fn(t)
	if !reflect.DeepEqual(first, second) {
		t.Errorf("%s: два запуска разошлись:\nпервый: %+v\nвторой: %+v", name, first, second)
	}
}

func readySpawn(int) (supervisor.Handle, error) {
	h := &readyHandle{ready: make(chan struct{}), done: make(chan error, 1)}
	close(h.ready)
	return h, nil
}

func hangSpawn(int) (supervisor.Handle, error) {
	return &auditHangHandle{ready: make(chan struct{}), done: make(chan error, 1)}, nil
}

func crashSpawn(int) (supervisor.Handle, error) {
	h := &auditCrashHandle{done: make(chan error, 1)}
	h.done <- errors.New("авария до Ready")
	return h, nil
}

func errorSpawn(int) (supervisor.Handle, error) {
	return nil, errors.New("spawn: отказ")
}

// S01 — успех после подтверждения worker'а и исполнителя текущего поколения.
func scenarioS01(t *testing.T) scenarioResult {
	s, spawns, dir := startAuditDaemon(t, auditCfg(), readySpawn)
	rev := seedValidProfile(t, s)
	out, e := s.dispatch("connection.start", auditParams("s01-start", rev))
	return captureScenario(t, s, dir, spawns, out, e)
}

// S02 — неполная конфигурация отклоняется до запуска.
func scenarioS02(t *testing.T) scenarioResult {
	s, spawns, dir := startAuditDaemon(t, auditCfg(), readySpawn)
	out, e := s.dispatch("connection.start", auditParams("s02-start", 0))
	return captureScenario(t, s, dir, spawns, out, e)
}

// S03 — ошибка spawn отличается от тайм-аута Ready.
func scenarioS03(t *testing.T) scenarioResult {
	sA, spawnsA, dirA := startAuditDaemon(t, auditCfg(), errorSpawn)
	revA := seedValidProfile(t, sA)
	_, eA := sA.dispatch("connection.start", auditParams("s03-spawn", revA))
	sB, _, _ := startAuditDaemon(t, auditCfg(), hangSpawn)
	revB := seedValidProfile(t, sB)
	_, eB := sB.dispatch("connection.start", auditParams("s03-timeout", revB))
	codeA, codeB := "", ""
	if eA != nil {
		codeA, _ = failureData(eA)["reason_code"].(string)
	}
	if eB != nil {
		codeB, _ = failureData(eB)["reason_code"].(string)
	}
	if codeA == codeB {
		t.Errorf("S03: spawn и тайм-аут неразличимы: %q", codeA)
	}
	// Снимок первого подсценария (детерминированная часть сравнения).
	return captureScenario(t, sA, dirA, spawnsA, nil, eA)
}

// S04 — истечение Ready даёт WORKER_READY_TIMEOUT.
func scenarioS04(t *testing.T) scenarioResult {
	s, spawns, dir := startAuditDaemon(t, auditCfg(), hangSpawn)
	rev := seedValidProfile(t, s)
	out, e := s.dispatch("connection.start", auditParams("s04-start", rev))
	return captureScenario(t, s, dir, spawns, out, e)
}

// S05 — выход процесса до Ready имеет отдельную причину.
func scenarioS05(t *testing.T) scenarioResult {
	s, spawns, dir := startAuditDaemon(t, auditCfg(), crashSpawn)
	rev := seedValidProfile(t, s)
	out, e := s.dispatch("connection.start", auditParams("s05-start", rev))
	return captureScenario(t, s, dir, spawns, out, e)
}

// S06 — позднее Ready старого поколения игнорируется: решение — чистая модель;
// демонический эквивалент: ожидание Ready поколения выше наблюдённого не
// подтверждается (minGen отсекает запоздалый Ready).
func scenarioS06(t *testing.T) scenarioResult {
	d := session.DecideStart(session.Snapshot{State: session.Starting, Generation: 2},
		session.StartCommand{Kind: session.ObsWorkerReady, ObsGen: 1}, time.Now())
	if d.State != "" || len(d.Intents) != 0 {
		t.Errorf("S06 модель: позднее Ready не проигнорировано: %+v", d)
	}
	s, spawns, dir := startAuditDaemon(t, auditCfg(), readySpawn)
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	ready, code := s.waitWorker(ctx, 2, 200*time.Millisecond)
	if ready {
		t.Error("S06 демон: запоздалый Ready подтверждён поколением ниже minGen")
	}
	_ = code
	return captureScenario(t, s, dir, spawns, nil, nil)
}

// S07 — ошибка записи намерения Start исключает запуск.
func scenarioS07(t *testing.T) scenarioResult {
	s, spawns, dir := startAuditDaemon(t, auditCfg(), readySpawn)
	rev := seedValidProfile(t, s)
	s.journalAppendFn = func(entry map[string]any) error {
		if id, _ := entry["operation_id"].(string); id == "s07-start" && entry["status"] == "pending" {
			return errors.New("журнал: диск полон")
		}
		return s.journal.Append(entry)
	}
	out, e := s.dispatch("connection.start", auditParams("s07-start", rev))
	return captureScenario(t, s, dir, spawns, out, e)
}

// S08 — потеря итоговой записи после эффекта даёт OUTCOME_UNKNOWN; повтор
// с одновременным отказом worker'а — тоже неопределённый итог.
func scenarioS08(t *testing.T) scenarioResult {
	sA, spawnsA, dirA := startAuditDaemon(t, auditCfg(), readySpawn)
	revA := seedValidProfile(t, sA)
	sA.journalAppendFn = func(entry map[string]any) error {
		if id, _ := entry["operation_id"].(string); id == "s08-start" && entry["status"] == "completed" {
			return errors.New("журнал: отказ записи итога")
		}
		return sA.journal.Append(entry)
	}
	_, eA := sA.dispatch("connection.start", auditParams("s08-start", revA))
	sB, spawnsB, dirB := startAuditDaemon(t, auditCfg(), hangSpawn)
	revB := seedValidProfile(t, sB)
	sB.journalAppendFn = func(entry map[string]any) error {
		if id, _ := entry["operation_id"].(string); id == "s08-fail" && entry["status"] == "failed" {
			return errors.New("журнал: отказ записи итога")
		}
		return sB.journal.Append(entry)
	}
	_, eB := sB.dispatch("connection.start", auditParams("s08-fail", revB))
	if eA == nil {
		t.Fatal("S08A: ожидался отказ")
	}
	if eA.Kind != protocol.KindOutcomeUnknown || eB == nil || eB.Kind != protocol.KindOutcomeUnknown {
		t.Errorf("S08: итоги %v/%v, хотим OUTCOME_UNKNOWN оба", eA.Kind, eB)
	}
	_ = spawnsA
	_ = spawnsB
	_ = dirB
	return captureScenario(t, sA, dirA, spawnsA, nil, eA)
}

// S09 — повтор ID не дублирует эффект; другие параметры с тем же ID дают
// конфликт.
func scenarioS09(t *testing.T) scenarioResult {
	s, spawns, dir := startAuditDaemon(t, auditCfg(), readySpawn)
	rev := seedValidProfile(t, s)
	out, e := s.dispatch("connection.start", auditParams("s09-id", rev))
	if e != nil {
		t.Fatalf("S09 первый старт: %v", e)
	}
	revAfter := intFromValue(out["config_rev"])
	// Повтор того же ID и параметров: идемпотентный повтор без второго эффекта.
	before := spawns.Load()
	out2, e2 := s.dispatch("connection.start", auditParams("s09-id", rev))
	if e2 != nil {
		t.Fatalf("S09 повтор: %v", e2)
	}
	if spawns.Load() != before {
		t.Errorf("S09: повтор изменил эффекты: %d -> %d", before, spawns.Load())
	}
	// Тот же ID с другими параметрами: конфликт.
	_, e3 := s.dispatch("connection.start", map[string]any{
		"operation_id":        "s09-id",
		"expected_config_rev": json.Number(fmtRev(revAfter)),
	})
	if e3 == nil || e3.Kind != protocol.KindOperationConflict {
		t.Errorf("S09 конфликт = %v, хотим OPERATION_CONFLICT", e3)
	}
	return captureScenario(t, s, dir, spawns, out2, e2)
}

// S10 — перезапуск во время starting с прежним каталогом не создаёт второй
// сеанс: restart отклоняется BUSY (starting). Остаток starting после аварии
// моделируется напрямую: активная операция сериализована operationMu, поэтому
// конкурентный restart недостижим — проверяется защита от остатка состояния.
func scenarioS10(t *testing.T) scenarioResult {
	s, spawns, dir := startAuditDaemon(t, auditCfg(), readySpawn)
	seedValidProfile(t, s)
	// Остаток starting (авария во время старта): состояние без активной операции.
	st, err := s.store.Update(func(cur *storage.State) (bool, error) {
		conn := connMap(cur)
		conn["status"] = SessionStarting
		conn["generation"] = 1
		conn["observation"] = ObsPending
		return true, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	before := spawns.Load()
	_, e := s.dispatch("connection.restart", auditParams("s10-restart", st.Revision))
	if e == nil || e.Kind != protocol.KindBusy {
		t.Errorf("S10 restart при starting = %v, хотим BUSY", e)
	}
	if spawns.Load() != before {
		t.Errorf("S10: второй сеанс создан: %d -> %d", before, spawns.Load())
	}
	return captureScenario(t, s, dir, spawns, nil, e)
}

// TestSessionStartScenarios — S01–S10 дважды с независимыми временными
// профилями; сравнение ответа, эффектов, поколения, ревизии и журнала.
func TestSessionStartScenarios(t *testing.T) {
	scenarios := map[string]func(t *testing.T) scenarioResult{
		"S01": scenarioS01,
		"S02": scenarioS02,
		"S03": scenarioS03,
		"S04": scenarioS04,
		"S05": scenarioS05,
		"S06": scenarioS06,
		"S07": scenarioS07,
		"S08": scenarioS08,
		"S09": scenarioS09,
		"S10": scenarioS10,
	}
	for _, name := range []string{"S01", "S02", "S03", "S04", "S05", "S06", "S07", "S08", "S09", "S10"} {
		t.Run(name, func(t *testing.T) {
			runScenarioTwice(t, name, scenarios[name])
		})
	}
}

// TestSessionStartScenarioChecks — содержательные проверки S01–S10 (один
// прогон): ответ, эффекты и журнал соответствуют сценарию.
func TestSessionStartScenarioChecks(t *testing.T) {
	checks := map[string]func(t *testing.T) error{
		"S01": func(t *testing.T) error {
			r := scenarioS01(t)
			if r.Response != "ok" || r.OutStatus != "running" || r.State != "running" || r.Generation != 1 {
				return fmt.Errorf("S01: %+v", r)
			}
			return nil
		},
		"S02": func(t *testing.T) error {
			r := scenarioS02(t)
			if !strings.Contains(r.Response, "BUSY") || r.Spawns != 1 || r.Revision != 0 || r.State != "stopped" {
				return fmt.Errorf("S02: %+v", r)
			}
			return nil
		},
		"S04": func(t *testing.T) error {
			r := scenarioS04(t)
			if !strings.Contains(r.Response, ReasonWorkerReadyTimeout) || r.State != "degraded" {
				return fmt.Errorf("S04: %+v", r)
			}
			return nil
		},
		"S05": func(t *testing.T) error {
			r := scenarioS05(t)
			if !strings.Contains(r.Response, ReasonWorkerExitBeforeReady) || r.State != "degraded" {
				return fmt.Errorf("S05: %+v", r)
			}
			return nil
		},
		"S07": func(t *testing.T) error {
			r := scenarioS07(t)
			if !strings.Contains(r.Response, "INTERNAL_ERROR") || r.Spawns != 1 || r.State != "stopped" {
				return fmt.Errorf("S07: %+v", r)
			}
			return nil
		},
		"S09": func(t *testing.T) error {
			r := scenarioS09(t)
			if r.OutStatus != "running" || r.Spawns != 2 {
				return fmt.Errorf("S09: %+v", r)
			}
			return nil
		},
		"S10": func(t *testing.T) error {
			r := scenarioS10(t)
			if !strings.Contains(r.Response, "BUSY") || r.State != "starting" {
				return fmt.Errorf("S10: %+v", r)
			}
			return nil
		},
	}
	for _, name := range []string{"S01", "S02", "S04", "S05", "S07", "S09", "S10"} {
		t.Run(name, func(t *testing.T) {
			if err := checks[name](t); err != nil {
				t.Error(err)
			}
		})
	}
}
