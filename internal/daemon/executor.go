package daemon

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"

	"github.com/Blazeeers/bypass-manager/internal/protocol"
)

// QR07: жизненный цикл исполнительного процесса сеанса. Порт объявлен в
// допустимом слое (daemon); реализация подключается через cmd/bypass-manager
// (DI, depguard: daemon не импортирует реализацию). Диагностика (worker)
// остаётся отдельной: исполнитель — это процесс-сеанс, который слушает
// локальный порт и перенаправляет запросы к адресу узла.

// ExecutorCandidate — проверенный кандидат запуска исполнителя: поколение
// сеанса, адрес прослушивания, адрес узла и токен цепочки.
type ExecutorCandidate struct {
	Generation   int64
	ListenAddr   string
	UpstreamAddr string
	Token        string
}

// ExecutorStatus — наблюдаемый статус исполнителя: запуск, поколение,
// выбранный адрес и причина отказа/деградации.
type ExecutorStatus struct {
	Running    bool
	Generation int64
	ListenAddr string
	Reason     string
}

// SessionExecutor — жизненный цикл исполнительного процесса:
// Start запускает и подтверждает готовность, Stop ждёт выхода процесса
// и возврата ресурсов, Status читает текущее состояние.
type SessionExecutor interface {
	Start(ctx context.Context, cand ExecutorCandidate) (ExecutorStatus, error)
	Stop(ctx context.Context) (ExecutorStatus, error)
	Status() ExecutorStatus
}

// SetSessionExecutor задаёт исполнитель сеанса (вызывается cmd до Start).
// nil — исполнитель не подключён: сеанс подтверждается только worker'ом
// диагностики, health честно показывает executor.ready=false.
func (s *Server) SetSessionExecutor(e SessionExecutor) {
	s.executorMu.Lock()
	defer s.executorMu.Unlock()
	s.sessionExecutor = e
}

func (s *Server) currentExecutor() SessionExecutor {
	s.executorMu.Lock()
	defer s.executorMu.Unlock()
	return s.sessionExecutor
}

// newSessionToken — токен цепочки сеанса (случайный, не из запроса).
func newSessionToken() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// nodeEndpoint — приватный параметр подключения узла каталога (host:port).
// Публичная сводка connection.nodes адрес не раскрывает (QR06/QR07).
func nodeEndpoint(data map[string]any, nodeID string) (string, error) {
	catalog, _ := data["catalog"].(map[string]any)
	nodes, _ := catalog["nodes"].([]any)
	for _, item := range nodes {
		obj, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if id, _ := obj["id"].(string); id == nodeID {
			ep, _ := obj["endpoint"].(string)
			if ep == "" {
				return "", fmt.Errorf("узел %s не имеет адреса подключения", nodeID)
			}
			return ep, nil
		}
	}
	return "", fmt.Errorf("узел %s отсутствует в каталоге", nodeID)
}

// confirmSessionExecutor — подтверждение исполнителя перед публикацией
// running (QR07): кандидат строится из состояния (поколение, applied-узел),
// запуск и ожидание Ready ограничены бюджетом подтверждения. Возвращает
// ошибку отказа или nil при подтверждённом поколении.
func (s *Server) confirmSessionExecutor() *protocol.Error {
	ex := s.currentExecutor()
	if ex == nil {
		return nil
	}
	st, err := s.store.Load()
	if err != nil {
		return protocol.NewError(protocol.KindOutcomeUnknown, "итог старта требует сверки")
	}
	gen := connGeneration(st)
	applied, _ := st.Data["applied_node"].(string)
	upstream, uerr := nodeEndpoint(st.Data, applied)
	token, terr := newSessionToken()
	if uerr != nil || terr != nil {
		return protocol.NewError(protocol.KindBusy, "сеанс не подтверждён: "+uerr.Error())
	}
	ctx, cancel := context.WithTimeout(context.Background(), sessionConfirmTimeout)
	defer cancel()
	est, serr := ex.Start(ctx, ExecutorCandidate{
		Generation: int64(gen), ListenAddr: "127.0.0.1:0", UpstreamAddr: upstream, Token: token,
	})
	if serr != nil {
		return protocol.NewError(protocol.KindBusy, "сеанс не подтверждён: исполнитель: "+serr.Error())
	}
	if !est.Running || est.Generation != int64(gen) {
		return protocol.NewError(protocol.KindBusy, "сеанс не подтверждён: исполнитель не готов")
	}
	return nil
}

// stopSessionExecutor — остановка исполнительного процесса (stop/restart/
// panic): ждёт выхода процесса в пределах бюджета подтверждения. Без
// запущенного процесса остановка не вызывается (повтор идемпотентен).
func (s *Server) stopSessionExecutor() {
	ex := s.currentExecutor()
	if ex == nil || !ex.Status().Running {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), sessionConfirmTimeout)
	defer cancel()
	_, _ = ex.Stop(ctx)
}

// executorHealth — наблюдаемое состояние исполнителя для health (QR07:
// исполнитель отражается отдельно от API, worker'а и конфигурации).
func executorHealth(e SessionExecutor, sessionRunning bool) map[string]any {
	out := map[string]any{"ready": false}
	if e == nil {
		out["reason"] = "исполнитель не подключён для этой ОС"
		return out
	}
	st := e.Status()
	out["ready"] = st.Running && sessionRunning
	out["generation"] = int(st.Generation)
	if st.ListenAddr != "" {
		out["listen"] = st.ListenAddr
	}
	if st.Reason != "" {
		out["reason"] = st.Reason
	}
	return out
}
