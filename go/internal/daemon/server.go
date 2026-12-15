package daemon

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"sort"
	"sync"
	"syscall"
	"time"

	"github.com/Blazeeers/bypass-manager/go/internal/kernel"
	"github.com/Blazeeers/bypass-manager/go/internal/kernel/jobs"
	"github.com/Blazeeers/bypass-manager/go/internal/kernel/operations"
	"github.com/Blazeeers/bypass-manager/go/internal/observability"
	"github.com/Blazeeers/bypass-manager/go/internal/protocol"
	"github.com/Blazeeers/bypass-manager/go/internal/storage"
	"github.com/Blazeeers/bypass-manager/go/internal/transport"
)

// CoreVersion — версия ядра Go-реализации (dev до первого релиза).
const CoreVersion = "dev"

// Server — JSON-RPC сервер ядра: транспорт, состояние, реестр модулей,
// шина событий.
type Server struct {
	dataDir    string
	store      *storage.Store
	journal    *storage.Journal
	bus        *kernel.Bus
	kernel     *kernel.Registry
	jobsQueue  *jobs.Queue
	opJournal  *operations.Journal
	token      string // токен локального сеанса (TCP-loopback)
	instanceID string
	profileID  string

	mu       sync.Mutex
	tr       transport.Transport
	connSem  chan struct{}
	stopOnce sync.Once
	stopCh   chan struct{}

	log *observability.Logger
}

// SetLogger устанавливает журнал событий (B04.1: зависимости передаются
// явно из main).
func (s *Server) SetLogger(log *observability.Logger) { s.log = log }

// NewServer создаёт сервер в каталоге данных профиля.
func NewServer(dataDir string) (*Server, error) {
	idBytes := make([]byte, 8)
	if _, err := rand.Read(idBytes); err != nil {
		return nil, err
	}
	return &Server{
		dataDir:    dataDir,
		store:      storage.NewStore(dataDir),
		journal:    storage.NewJournal(dataDir),
		bus:        kernel.NewBus(),
		kernel:     kernel.NewRegistry(),
		jobsQueue:  jobs.New(context.Background(), 0, nil),
		opJournal:  operations.NewJournal(),
		instanceID: hex.EncodeToString(idBytes),
		profileID:  "default",
		connSem:    make(chan struct{}, protocol.MaxConnections),
		stopCh:     make(chan struct{}),
	}, nil
}

// Bus — шина событий сервера.
func (s *Server) Bus() *kernel.Bus { return s.bus }

// InstanceID — идентификатор экземпляра демона.
func (s *Server) InstanceID() string { return s.instanceID }

// Kernel — реестр модулей сервера.
func (s *Server) Kernel() *kernel.Registry { return s.kernel }

// Store — хранилище состояния сервера.
func (s *Server) Store() *storage.Store { return s.store }

// Start занимает эндпоинт (блокировка профиля + транспорт + endpoint.json)
// и начинает принимать соединения.
func (s *Server) Start() error {
	lock := transport.NewProfileLock(s.dataDir)
	if err := lock.Acquire(); err != nil {
		return err
	}
	tr, err := transport.CreateTransport(s.dataDir)
	if err != nil {
		lock.Release()
		return err
	}
	if err := tr.Start(); err != nil {
		lock.Release()
		return err
	}
	if tcp, ok := tr.(*transport.TcpLoopbackTransport); ok {
		s.token = tcp.Token()
	}
	if _, err := transport.WriteEndpointFile(s.dataDir, tr.EndpointInfo()); err != nil {
		tr.Stop()
		lock.Release()
		return err
	}
	s.mu.Lock()
	s.tr = tr
	s.mu.Unlock()
	go s.acceptLoop(tr, lock)
	return nil
}

// Stop останавливает приём соединений (эндпоинт освобождается transport'ом).
func (s *Server) Stop() {
	s.stopOnce.Do(func() {
		close(s.stopCh)
		s.mu.Lock()
		tr := s.tr
		s.mu.Unlock()
		if tr != nil {
			tr.Stop() // разблокирует Accept
		}
	})
}

func (s *Server) acceptLoop(tr transport.Transport, lock *transport.ProfileLock) {
	defer lock.Release()
	for {
		select {
		case <-s.stopCh:
			tr.Stop()
			return
		default:
		}
		conn, err := tr.Accept()
		if err != nil {
			select {
			case <-s.stopCh:
				return // остановка: транспорт закрыт
			default:
				continue // временная ошибка приёма — повторяем
			}
		}
		select {
		case s.connSem <- struct{}{}:
		case <-s.stopCh:
			conn.Close()
			return
		}
		go func() {
			defer func() { <-s.connSem }()
			s.serve(conn)
		}()
	}
}

// serve обслуживает одно соединение: кадры → разбор → диспетчеризация.
// Переполнение лимита сообщения разрывает соединение (Python-эталон).
func (s *Server) serve(conn transport.Connection) {
	defer conn.Close()
	reader := protocol.NewMessageReader()
	for {
		n, err := conn.Recv(4096)
		if err != nil || len(n) == 0 {
			return // соединение закрыто
		}
		messages := reader.Feed(n)
		if reader.Overflowed() {
			return
		}
		for _, raw := range messages {
			resp, close := s.handleMessage(raw)
			if close {
				return
			}
			if resp != nil {
				if err := conn.Send(resp); err != nil {
					return
				}
			}
		}
	}
}

// handleMessage разбирает одно сообщение и формирует ответ.
// Возвращает (ответ, разрыв соединения).
func (s *Server) handleMessage(raw []byte) ([]byte, bool) {
	msg, perr := protocol.ParseMessage(raw)
	if perr != nil {
		// Ошибку разбора можно ответить только при известном id.
		var id any
		return errorResponse(id, perr), false
	}
	if !protocol.HasID(msg) {
		// Клиентские уведомления диспетчер не выполняет (Python-эталон).
		return nil, false
	}
	id := msg["id"]
	if verr := protocol.ValidateRequestEnvelope(msg); verr != nil {
		return errorResponse(id, verr), false
	}
	method, _ := msg["method"].(string)
	params, _ := msg["params"].(map[string]any)
	if params == nil {
		params = map[string]any{}
	}
	result, derr := s.dispatch(method, params)
	if derr != nil {
		return errorResponse(id, derr), false
	}
	return successResponse(id, result)
}

func (s *Server) dispatch(method string, params map[string]any) (map[string]any, *protocol.Error) {
	if _, ok := GetMethod(method); !ok {
		return nil, protocol.MethodNotFound(method)
	}
	if perr := ValidateParams(method, params); perr != nil {
		return nil, perr
	}
	switch method {
	case "core.hello":
		return s.handleHello(params)
	case "core.health":
		return s.handleHealth()
	case "state.get":
		return s.handleStateGet()
	case "jobs.list":
		return s.handleJobsList(params)
	case "jobs.get":
		return s.handleJobsGet(params)
	case "jobs.cancel":
		return s.handleJobsCancel(params)
	case "operations.get":
		return s.handleOperationsGet()
	case "events.subscribe":
		return s.handleEventsSubscribe(params)
	}
	// Методы, требующие системных адаптеров (фаза H): FEATURE_UNAVAILABLE.
	if IsFeatureUnavailable(method) {
		return nil, protocol.NewError(protocol.KindFeatureUnavailable,
			"системный адаптер не подключён: "+method)
	}
	return nil, protocol.InternalError("обработчик не реализован: " + method)
}

// handleJobsList — список заданий (internal/kernel/jobs).
func (s *Server) handleJobsList(params map[string]any) (map[string]any, *protocol.Error) {
	return map[string]any{"jobs": []any{}, "count": s.jobsQueue.Len()}, nil
}

// handleJobsGet — задание по ID (jobsQueue.Get).
func (s *Server) handleJobsGet(params map[string]any) (map[string]any, *protocol.Error) {
	jobID, _ := params["job_id"].(string)
	if jobID == "" {
		return nil, protocol.InvalidParams("нужен job_id")
	}
	st, result, jerr, ok := s.jobsQueue.Get(jobID)
	if !ok {
		return nil, protocol.NewError(protocol.KindInvalidParams, "неизвестная задача: "+jobID)
	}
	out := map[string]any{"job_id": jobID, "state": st.String()}
	if result != nil {
		out["result"] = result
	}
	if jerr != nil {
		out["error"] = jerr.Error()
	}
	return out, nil
}

// handleJobsCancel — отмена задания (намерение до Cancel; jobsQueue.Cancel).
func (s *Server) handleJobsCancel(params map[string]any) (map[string]any, *protocol.Error) {
	jobID, _ := params["job_id"].(string)
	if jobID == "" {
		return nil, protocol.InvalidParams("нужен job_id")
	}
	if err := s.jobsQueue.Cancel(jobID); err != nil {
		if errors.Is(err, jobs.ErrNotFound) {
			return nil, protocol.NewError(protocol.KindInvalidParams, "неизвестная задача: "+jobID)
		}
		return nil, protocol.NewError(protocol.KindOperationConflict, err.Error())
	}
	return map[string]any{"job_id": jobID, "cancel_requested": true}, nil
}

// handleOperationsGet — состояние журнала операций (operations.Journal).
func (s *Server) handleOperationsGet() (map[string]any, *protocol.Error) {
	return map[string]any{
		"revision":           s.opJournal.Revision(),
		"undelivered_events": len(s.opJournal.Outbox()),
	}, nil
}

// handleEventsSubscribe — подписка на события (шина, after_seq).
func (s *Server) handleEventsSubscribe(params map[string]any) (map[string]any, *protocol.Error) {
	afterSeq := int64(0)
	if n, ok := params["after_seq"].(json.Number); ok {
		if v, err := n.Int64(); err == nil {
			afterSeq = v
		}
	}
	sub, err := s.bus.Subscribe(afterSeq, protocol.MaxEventQueue)
	if err != nil {
		return nil, protocol.NewError(protocol.KindResyncRequired, "требуется переподписка")
	}
	_ = sub
	return map[string]any{"subscribed": true, "after_seq": afterSeq}, nil
}

// handleHello — согласование версии API и возможностей (Python-эталон
// context.negotiate): общая версия, недостающие возможности —
// API_INCOMPATIBLE; токен TCP-loopback сверяется при его наличии у сервера.
func (s *Server) handleHello(params map[string]any) (map[string]any, *protocol.Error) {
	if s.token != "" {
		token, _ := params["token"].(string)
		if token != s.token {
			return nil, protocol.NewError(protocol.KindPermissionDenied,
				"неверный токен локального сеанса")
		}
	}
	versions, _ := params["api_versions"].([]any)
	var common []int
	for _, v := range versions {
		n, ok := v.(json.Number)
		if !ok {
			continue
		}
		iv, err := n.Int64()
		if err != nil || iv < 1 || int(iv) > protocol.APIVersion {
			continue
		}
		common = append(common, int(iv))
	}
	if len(common) == 0 {
		return nil, &protocol.Error{
			Kind:    protocol.KindAPIIncompatible,
			Message: "Нет общей версии протокола API.",
			Data:    map[string]any{"supported_versions": []int{protocol.APIVersion}},
		}
	}
	apiVersion := common[0]
	for _, v := range common {
		if v > apiVersion {
			apiVersion = v
		}
	}
	// Возможности: реестр ядра (подключённые модули) + реестр методов
	// (семейства, связанные с готовыми компонентами: state.read, jobs,
	// events). Системные возможности (connection.control/checks/panic/
	// update) не объявляются до подключения адаптеров (Python-эталон,
	// аудит D05): CapabilitiesFor их исключает.
	available := map[string]bool{}
	for _, cap := range s.kernel.Capabilities() {
		available[cap] = true
	}
	for _, cap := range CapabilitiesFor("core") {
		available[cap] = true
	}
	caps := make([]string, 0, len(available))
	for cap := range available {
		caps = append(caps, cap)
	}
	sort.Strings(caps)
	required, _ := params["required"].([]any)
	var missing []string
	for _, r := range required {
		name, _ := r.(string)
		if !available[name] {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		return nil, &protocol.Error{
			Kind:    protocol.KindAPIIncompatible,
			Message: "Недостающие возможности: " + join(missing),
			Data:    map[string]any{"missing": missing},
		}
	}
	return map[string]any{
		"api_version":     apiVersion,
		"core_version":    CoreVersion,
		"profile_id":      s.profileID,
		"instance_id":     s.instanceID,
		"data_schema":     protocol.DataSchema,
		"snapshot_schema": protocol.SnapshotSchema,
		"capabilities":    caps,
		"mode":            "ready",
	}, nil
}

func (s *Server) handleHealth() (map[string]any, *protocol.Error) {
	// Готовность хранилища проверяется; worker-процессов в каркасе нет —
	// готовность условная (отметить в parity.tsv при переносе health).
	_, err := s.store.Load()
	storageReady := err == nil
	status := "ok"
	if !storageReady {
		status = "degraded"
	}
	return map[string]any{
		"status":      status,
		"version":     CoreVersion,
		"api_version": protocol.APIVersion,
		"instance_id": s.instanceID,
		"profile_id":  s.profileID,
		"readiness": map[string]any{
			"storage": storageReady,
			"worker":  true,
		},
	}, nil
}

func (s *Server) handleStateGet() (map[string]any, *protocol.Error) {
	st, err := s.store.Load()
	if err != nil {
		return nil, protocol.InternalError("чтение состояния: " + err.Error())
	}
	return map[string]any{"revision": st.Revision, "data": st.Data}, nil
}

func successResponse(id any, result map[string]any) ([]byte, bool) {
	resp := map[string]any{"jsonrpc": "2.0", "result": result, "id": id}
	raw, perr := protocol.EncodeMessage(resp)
	if perr != nil {
		return errorResponse(id, perr), false
	}
	return raw, false
}

func errorResponse(id any, perr *protocol.Error) []byte {
	data := map[string]any{"kind": string(perr.Kind)}
	if perr.Data != nil {
		data["detail"] = perr.Data
	}
	resp := map[string]any{
		"jsonrpc": "2.0",
		"error": map[string]any{
			"code":    perr.Code(),
			"message": perr.Message,
			"data":    data,
		},
		"id": id,
	}
	raw, _ := protocol.EncodeMessage(resp)
	return raw
}

func join(items []string) string {
	out := ""
	for i, s := range items {
		if i > 0 {
			out += ", "
		}
		out += s
	}
	return out
}

// Run блокирует процесс до сигнала остановки (SIGINT/SIGTERM).
// Журнал (observability.Logger) строится в main и передаётся явно (B04.1);
// nil допустим — событийная запись тогда отключена.
func Run(dataDir string, log *observability.Logger) error {
	server, err := NewServer(dataDir)
	if err != nil {
		return err
	}
	server.SetLogger(log)
	if err := server.Start(); err != nil {
		return fmt.Errorf("демон не запущен: %w", err)
	}
	server.emit(observability.Event{
		OperationID: "lifecycle", ModuleID: "daemon", Generation: 1,
		ResultCode: observability.CodeOK,
	}, "daemon.started")
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	<-sigCh
	server.Stop()
	// Даем accept-циклу завершиться.
	time.Sleep(50 * time.Millisecond)
	server.emit(observability.Event{
		OperationID: "lifecycle", ModuleID: "daemon", Generation: 1,
		ResultCode: observability.CodeOK,
	}, "daemon.stopped")
	return nil
}

// emit выводит событие журнала, если журнал установлен.
func (s *Server) emit(ev observability.Event, msg string) {
	if s.log == nil {
		return
	}
	s.log.Log(context.Background(), ev, msg)
}
