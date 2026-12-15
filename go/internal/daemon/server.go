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
	"github.com/Blazeeers/bypass-manager/go/internal/supervisor"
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

	mu         sync.Mutex
	tr         transport.Transport
	connSem    chan struct{}
	stopOnce   sync.Once
	stopCh     chan struct{}
	acceptDone chan struct{}

	// Надзор worker'а (D05): spawn инъектируется в тестах (SetWorkerSpawn),
	// по умолчанию — worker-роль этого же бинарника.
	supervisor  *supervisor.Supervisor
	supCancel   context.CancelFunc
	supDone     chan struct{}
	spawnWorker func(context.Context) (supervisor.Handle, error)

	log *observability.Logger
}

// SetLogger устанавливает журнал событий (B04.1: зависимости передаются
// явно из main).
func (s *Server) SetLogger(log *observability.Logger) { s.log = log }

// SetWorkerSpawn инъектирует запуск worker'а (тесты: фиктивный помощник).
// До Start; по умолчанию — worker-роль этого же бинарника.
func (s *Server) SetWorkerSpawn(spawn func(context.Context) (supervisor.Handle, error)) {
	s.spawnWorker = spawn
}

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
	s.mu.Lock()
	defer s.mu.Unlock()
	select {
	case <-s.stopCh:
		return fmt.Errorf("сервер уже остановлен")
	default:
	}
	if s.tr != nil {
		return transport.ErrProfileBusy
	}
	if err := os.MkdirAll(s.dataDir, 0700); err != nil {
		return err
	}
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
	s.tr = tr
	if err := s.startSupervisor(); err != nil {
		s.tr = nil
		tr.Stop()
		lock.Release()
		return err
	}
	s.acceptDone = make(chan struct{})
	go s.acceptLoop(tr, lock)
	return nil
}

// startSupervisor запускает надзор worker'а: по умолчанию — worker-роль
// этого же бинарника (доверенный путь, фиксированный аргумент).
func (s *Server) startSupervisor() error {
	spawn := s.spawnWorker
	if spawn == nil {
		exe, err := os.Executable()
		if err != nil {
			return fmt.Errorf("worker: бинарник: %w", err)
		}
		spawn = func(ctx context.Context) (supervisor.Handle, error) {
			return spawnWorkerProcess(ctx, exe)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	s.supCancel = cancel
	s.supervisor = supervisor.New(supervisor.Config{ModuleID: "worker"}, spawn)
	s.supDone = make(chan struct{})
	go func() {
		defer close(s.supDone)
		_ = s.supervisor.Run(ctx)
	}()
	return nil
}

// Stop останавливает приём соединений (эндпоинт освобождается transport'ом)
// и надзор worker'а.
func (s *Server) Stop() {
	s.stopOnce.Do(func() {
		s.mu.Lock()
		close(s.stopCh)
		tr := s.tr
		s.mu.Unlock()
		if tr != nil {
			tr.Stop() // разблокирует Accept
			if s.acceptDone != nil {
				<-s.acceptDone
			}
		}
		if s.supCancel != nil {
			s.supCancel()
			select {
			case <-s.supDone:
			case <-time.After(2 * time.Second):
				// Надзор завис — не держим остановку вечно.
			}
		}
	})
}

func (s *Server) acceptLoop(tr transport.Transport, lock *transport.ProfileLock) {
	defer close(s.acceptDone)
	defer lock.Release()
	for {
		select {
		case <-s.stopCh:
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

// serve обслуживает одно соединение от hello до закрытия (Python-эталон
// dispatcher.serve): первое сообщение — core.hello (рукопожатие), затем
// канал команд (запрос/ответ) или канал событий (догонка + стрим).
// Переполнение лимита сообщения разрывает соединение.
func (s *Server) serve(conn transport.Connection) {
	defer conn.Close()
	finished := make(chan struct{})
	defer close(finished)
	go func() {
		select {
		case <-finished:
		case <-s.stopCh:
			conn.Close()
		}
	}()
	reader := protocol.NewMessageReader()
	first, ok := s.nextMessage(conn, reader)
	if !ok {
		return
	}
	channel, ok := s.handshake(conn, first)
	if !ok {
		return
	}
	if channel == protocol.ChannelEvents {
		s.serveEvents(conn, reader)
		return
	}
	s.serveCommands(conn, reader)
}

// nextMessage читает одно сообщение; ok=false — соединение закрыто или
// переполнен лимит.
func (s *Server) nextMessage(conn transport.Connection, reader *protocol.MessageReader) ([]byte, bool) {
	return reader.Next(conn.Recv)
}

// handshake — первое сообщение соединения: core.hello. Возвращает канал
// из параметров; ok=false — ответ отправлен или соединение разорвано.
func (s *Server) handshake(conn transport.Connection, raw []byte) (string, bool) {
	msg, perr := protocol.ParseMessage(raw)
	if perr != nil {
		s.sendRaw(conn, errorResponse(nil, perr))
		return "", false
	}
	if !protocol.HasID(msg) {
		s.sendRaw(conn, errorResponse(nil, protocol.InvalidRequest("рукопожатие: нужен запрос с id")))
		return "", false
	}
	id := msg["id"]
	method, _ := msg["method"].(string)
	if method != "core.hello" {
		s.sendRaw(conn, errorResponse(id, protocol.MethodNotFound(method)))
		return "", false
	}
	if verr := protocol.ValidateRequestEnvelope(msg); verr != nil {
		s.sendRaw(conn, errorResponse(id, verr))
		return "", false
	}
	params, _ := msg["params"].(map[string]any)
	if params == nil {
		params = map[string]any{}
	}
	if perr := ValidateParams("core.hello", params); perr != nil {
		s.sendRaw(conn, errorResponse(id, perr))
		return "", false
	}
	result, derr := s.handleHello(params)
	if derr != nil {
		s.sendRaw(conn, errorResponse(id, derr))
		return "", false
	}
	resp, _ := successResponse(id, result)
	if !s.sendRaw(conn, resp) {
		return "", false
	}
	channel, _ := params["channel"].(string)
	return channel, true
}

func (s *Server) sendRaw(conn transport.Connection, raw []byte) bool {
	if raw == nil {
		return true
	}
	return conn.Send(raw) == nil
}

// serveCommands — канал команд: запросы до закрытия соединения.
func (s *Server) serveCommands(conn transport.Connection, reader *protocol.MessageReader) {
	for {
		raw, ok := s.nextMessage(conn, reader)
		if !ok {
			return
		}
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

// serveEvents — канал событий (Python-эталон _serve_events): первое
// сообщение — events.subscribe; ответ с accepted, затем догонка и стрим
// событий нотификациями {"method":"event"} до закрытия соединения.
// После подписки чтение служит для обнаружения отключения клиента.
func (s *Server) serveEvents(conn transport.Connection, reader *protocol.MessageReader) {
	raw, ok := s.nextMessage(conn, reader)
	if !ok {
		return
	}
	msg, perr := protocol.ParseMessage(raw)
	if perr != nil {
		s.sendRaw(conn, errorResponse(nil, perr))
		return
	}
	if !protocol.HasID(msg) {
		s.sendRaw(conn, errorResponse(nil, protocol.InvalidRequest("подписка требует id")))
		return
	}
	if perr := protocol.ValidateRequestEnvelope(msg); perr != nil {
		s.sendRaw(conn, errorResponse(msg["id"], perr))
		return
	}
	id := msg["id"]
	method, _ := msg["method"].(string)
	if method != "events.subscribe" {
		s.sendRaw(conn, errorResponse(id, protocol.MethodNotFound(method)))
		return
	}
	params, _ := msg["params"].(map[string]any)
	if params == nil {
		params = map[string]any{}
	}
	if perr := ValidateParams("events.subscribe", params); perr != nil {
		s.sendRaw(conn, errorResponse(id, perr))
		return
	}
	afterSeq := int64(0)
	if n, ok := params["after_seq"].(json.Number); ok {
		if v, err := n.Int64(); err == nil {
			afterSeq = v
		}
	}
	sub, err := s.bus.Subscribe(afterSeq, protocol.MaxEventQueue)
	if err != nil {
		s.sendRaw(conn, errorResponse(id, protocol.NewError(protocol.KindResyncRequired,
			"требуется переподписка")))
		return
	}
	defer s.bus.Unsubscribe(sub)
	resp, _ := successResponse(id, map[string]any{
		"instance_id": s.instanceID, "after_seq": afterSeq, "accepted": true,
	})
	if !s.sendRaw(conn, resp) {
		return
	}
	disconnected := make(chan struct{})
	go func() { defer close(disconnected); _, _ = conn.Recv(1) }()
	for {
		select {
		case <-disconnected:
			return
		case <-s.stopCh:
			return
		case <-sub.Overflow():
			return
		case ev, ok := <-sub.Events():
			if !ok {
				return
			}
			if !s.sendRaw(conn, s.encodeEvent(ev)) {
				return
			}
		}
	}
}

// eventParams — параметры события в нотификации (Python-эталон:
// instance_id/seq/topic + данные).
func (s *Server) eventParams(ev kernel.Event) map[string]any {
	return map[string]any{
		"instance_id": s.instanceID,
		"seq":         ev.Seq,
		"topic":       ev.Type,
		"data":        ev.Data,
	}
}

// encodeEvent — нотификация события; чрезмерная — требование снимка
// (Python-эталон C12).
func (s *Server) encodeEvent(ev kernel.Event) []byte {
	data, _ := protocol.EncodeMessage(map[string]any{
		"jsonrpc": "2.0", "method": "event", "params": s.eventParams(ev),
	})
	if len(data) > int(protocol.MaxMessageBytes) {
		data, _ = protocol.EncodeMessage(map[string]any{
			"jsonrpc": "2.0", "method": "event",
			"params": map[string]any{
				"instance_id": s.instanceID, "seq": ev.Seq,
				"topic":  "resync_required",
				"reason": "событие превышает лимит протокола — перечитайте снимок",
			},
		})
	}
	return data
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
	state, _ := params["state"].(string)
	var limit int64
	if n, ok := params["limit"].(json.Number); ok {
		limit, _ = n.Int64()
		if limit < 1 {
			return nil, protocol.InvalidParams("limit должен быть положительным")
		}
	}
	items := s.jobsQueue.List(state, limit)
	return map[string]any{"jobs": items, "count": len(items)}, nil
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

// handleEventsSubscribe — одноразовая догонка пропущенных событий на
// канале команд (Python-эталон _events_catchup): подписка, сбор пропущенного,
// отписка; стрим — только на канале событий.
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
	events := []any{}
	for {
		select {
		case ev := <-sub.Events():
			events = append(events, s.eventParams(ev))
		default:
			s.bus.Unsubscribe(sub)
			return map[string]any{
				"instance_id": s.instanceID,
				"after_seq":   afterSeq,
				"events":      events,
			}, nil
		}
	}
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
	// Готовность хранилища и worker'а — фактическая: worker под надзором
	// (D05), ready = состояние надзора running.
	_, err := s.store.Load()
	storageReady := err == nil
	workerReady := s.supervisor != nil && s.supervisor.State() == supervisor.StateRunning
	status := "ok"
	if !storageReady || !workerReady {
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
			"worker":  workerReady,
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
	signal.Stop(sigCh)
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
