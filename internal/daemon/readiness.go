package daemon

import (
	"fmt"
	"strings"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/kernel/session"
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

// Состояния и наблюдения — чистое ядро (internal/kernel/session); алиасы
// сохранены для существующих мест использования (PR 07).
const (
	SessionStopped  = session.Stopped
	SessionStarting = session.Starting
	SessionRunning  = session.Running
	SessionStopping = session.Stopping
	SessionDegraded = session.Degraded
	SessionRecovery = session.Recovery
)

const (
	ObsPending           = session.ObsPending
	ObsSupervisorWorker  = session.ObsSupervisorWorker
	ObsWorkerUnavailable = session.ObsWorkerUnavailable
	ObsClientStop        = session.ObsClientStop
	ObsPanic             = session.ObsPanic
	ObsStartupReconcile  = session.ObsStartupReconcile
	ObsStateOnly         = session.ObsStateOnly
)

// sessionConfirmTimeout — бюджет ожидания подтверждения готовности worker
// после записи намерения starting.
const sessionConfirmTimeout = 5 * time.Second

// sessionTransitionAllowed — таблица переходов в чистом ядре
// (internal/kernel/session); демон делегирует проверку (PR 07).
func sessionTransitionAllowed(from, to string) bool {
	return session.Allowed(from, to)
}

// normalizeSessionState — нормализация в чистом ядре (internal/kernel/session).
func normalizeSessionState(status string) string {
	return session.NormalizeState(status)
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
	return s.store.Update(func(st *storage.State) (bool, error) {
		err := transitionSession(st, to, observation)
		return err == nil, err
	})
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
