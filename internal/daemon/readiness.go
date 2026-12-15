package daemon

import (
	"fmt"
	"strings"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/storage"
)

// DS4-01: виды готовности разделены явно.
//   - API доступен, пока демон отвечает на запрос (readiness.api);
//   - диагностический worker готов, когда надзор running (readiness.worker,
//     readiness.diagnostics_worker) — без него доступны только чтение/ошибки;
//   - конфигурация профиля существует и полна (readiness.config): режим,
//     активный профиль из списка, непустой каталог и выбранный узел;
//   - сеанс работает (readiness.session), только если он подтверждён живым
//     worker'ом надзора; сохранённый running без worker'а — degraded.
//
// Состояния сеанса: stopped, starting, running, stopping, degraded, recovery.
// Переходы — таблица sessionTransitions; поколение растёт только при входе в
// starting; наблюдение (observation) фиксирует источник факта.

const (
	SessionStopped  = "stopped"
	SessionStarting = "starting"
	SessionRunning  = "running"
	SessionStopping = "stopping"
	SessionDegraded = "degraded"
	SessionRecovery = "recovery"
)

const (
	ObsPending           = "pending"
	ObsSupervisorWorker  = "supervisor_worker"
	ObsWorkerUnavailable = "worker_unavailable"
	ObsClientStop        = "client_stop"
	ObsPanic             = "panic"
	ObsStartupReconcile  = "startup_reconcile"
	ObsStateOnly         = "state"
)

// sessionConfirmTimeout — бюджет ожидания подтверждения готовности worker
// после записи намерения starting.
const sessionConfirmTimeout = 5 * time.Second

var sessionTransitions = map[[2]string]bool{
	{SessionStopped, SessionStarting}:  true,
	{SessionStarting, SessionRunning}:  true,
	{SessionStarting, SessionDegraded}: true,
	{SessionStarting, SessionStopping}: true,
	{SessionRunning, SessionStarting}:  true, // перезапуск: running -> starting -> running
	{SessionRunning, SessionStopping}:  true,
	{SessionRunning, SessionDegraded}:  true,
	{SessionRunning, SessionStopped}:   true, // сверка старта: сеанс не пережил перезапуск
	{SessionDegraded, SessionStarting}: true,
	{SessionDegraded, SessionStopping}: true,
	{SessionDegraded, SessionStopped}:  true,
	{SessionStopping, SessionStopped}:  true,
	{SessionStopping, SessionDegraded}: true,
	{SessionStopping, SessionRecovery}: true, // сверка старта: незавершённая остановка
	{SessionStarting, SessionRecovery}: true, // сверка старта: незавершённый старт
	{SessionRecovery, SessionStarting}: true,
	{SessionRecovery, SessionStopping}: true,
	{SessionRecovery, SessionStopped}:  true,
}

func sessionTransitionAllowed(from, to string) bool {
	return sessionTransitions[[2]string{from, to}]
}

// normalizeSessionState — пустое состояние равно stopped; неизвестное
// значение хранилища не выдаётся за рабочее (degraded).
func normalizeSessionState(status string) string {
	switch status {
	case "":
		return SessionStopped
	case SessionStopped, SessionStarting, SessionRunning, SessionStopping, SessionDegraded, SessionRecovery:
		return status
	}
	return SessionDegraded
}

// connMap возвращает (создавая при необходимости) объект connection в state.Data.
func connMap(st *storage.State) map[string]any {
	conn, ok := st.Data["connection"].(map[string]any)
	if !ok || conn == nil {
		conn = map[string]any{}
		st.Data["connection"] = conn
	}
	return conn
}

func connGeneration(st *storage.State) int {
	conn, _ := st.Data["connection"].(map[string]any)
	if conn == nil {
		return 0
	}
	return intFromValue(conn["generation"])
}

// transitionSession применяет переход к состоянию; при недопустимом переходе
// состояние не меняется.
func transitionSession(st *storage.State, to, observation string) error {
	from := normalizeSessionState(connStatus(st))
	if !sessionTransitionAllowed(from, to) {
		return fmt.Errorf("недопустимый переход сеанса: %s → %s", from, to)
	}
	conn := connMap(st)
	gen := intFromValue(conn["generation"])
	if to == SessionStarting {
		gen++
	}
	conn["status"] = to
	conn["observation"] = observation
	conn["generation"] = gen
	return nil
}

// saveSessionTransition сохраняет переход как новую ревизию настроек.
func (s *Server) saveSessionTransition(to, observation string) (*storage.State, error) {
	var terr error
	saved, err := s.store.Save(func(st2 *storage.State) {
		terr = transitionSession(st2, to, observation)
	})
	if terr != nil {
		return nil, terr
	}
	if err != nil {
		return nil, err
	}
	return saved, nil
}

// effectiveSession — наблюдаемое состояние сеанса. Сохранённый running без
// живого worker'а надзора показывается как degraded с причиной.
func effectiveSession(st *storage.State, workerReady bool) map[string]any {
	status := ""
	obs := ""
	gen := 0
	if conn, ok := st.Data["connection"].(map[string]any); ok && conn != nil {
		status, _ = conn["status"].(string)
		obs, _ = conn["observation"].(string)
		gen = intFromValue(conn["generation"])
	}
	status = normalizeSessionState(status)
	if obs == "" {
		obs = ObsStateOnly
	}
	reason := ""
	if status == SessionRunning && !workerReady {
		status = SessionDegraded
		reason = "worker не запущен: подтверждённого сеанса нет"
	}
	out := map[string]any{"state": status, "generation": gen, "observation": obs}
	if reason != "" {
		out["reason"] = reason
	}
	return out
}

// missingSessionConfig — что мешает запуску сеанса: режим, активный профиль
// из списка профилей, непустой каталог и выбранный в нём узел.
func missingSessionConfig(st *storage.State) []string {
	var missing []string
	if mode, _ := st.Data["mode"].(string); strings.TrimSpace(mode) == "" {
		missing = append(missing, "mode")
	}
	profiles, _ := st.Data["profiles"].([]any)
	active, _ := st.Data["active_profile"].(string)
	profileFound := false
	if active != "" {
		for _, item := range profiles {
			obj, ok := item.(map[string]any)
			if !ok {
				continue
			}
			if id, _ := obj["id"].(string); id != "" && id == active {
				profileFound = true
				break
			}
		}
	}
	if !profileFound {
		missing = append(missing, "active_profile")
	}
	catalog, _ := st.Data["catalog"].(map[string]any)
	var nodes []any
	if catalog != nil {
		nodes, _ = catalog["nodes"].([]any)
	}
	if len(nodes) == 0 {
		missing = append(missing, "catalog")
	} else {
		activeNode, _ := st.Data["active_node"].(string)
		nodeFound := false
		if activeNode != "" {
			for _, item := range nodes {
				obj, ok := item.(map[string]any)
				if !ok {
					continue
				}
				if id, _ := obj["id"].(string); id != "" && id == activeNode {
					nodeFound = true
					break
				}
			}
		}
		if !nodeFound {
			missing = append(missing, "active_node")
		}
	}
	return missing
}
