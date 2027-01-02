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
	"path/filepath"
	"sort"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/helper"
	"github.com/Blazeeers/bypass-manager/internal/kernel"
	"github.com/Blazeeers/bypass-manager/internal/kernel/failover"
	"github.com/Blazeeers/bypass-manager/internal/kernel/jobs"
	kreach "github.com/Blazeeers/bypass-manager/internal/kernel/reachability"
	"github.com/Blazeeers/bypass-manager/internal/kernel/session"
	"github.com/Blazeeers/bypass-manager/internal/kernel/stats"
	"github.com/Blazeeers/bypass-manager/internal/kernel/subscriptions"
	"github.com/Blazeeers/bypass-manager/internal/modulestore"
	"github.com/Blazeeers/bypass-manager/internal/observability"
	"github.com/Blazeeers/bypass-manager/internal/protocol"
	"github.com/Blazeeers/bypass-manager/internal/rpc"
	"github.com/Blazeeers/bypass-manager/internal/service"
	"github.com/Blazeeers/bypass-manager/internal/service/tgwsproxy"
	"github.com/Blazeeers/bypass-manager/internal/service/zapret2"
	"github.com/Blazeeers/bypass-manager/internal/storage"
	"github.com/Blazeeers/bypass-manager/internal/supervisor"
	"github.com/Blazeeers/bypass-manager/internal/transport"
	"github.com/Blazeeers/bypass-manager/internal/update/install"
	"github.com/Blazeeers/bypass-manager/internal/update/policy"
)

// CoreVersion — версия ядра Go-реализации (dev до первого релиза).
const CoreVersion = "dev"

// journalRetention — срок хранения записей журнала операций (Q4-D05):
// согласован с гарантией повтора мутаций (ADR-019); намерения без итога
// и легаси-записи без метки времени не удаляются.
const journalRetention = 7 * 24 * time.Hour

// Server — JSON-RPC сервер ядра: транспорт, состояние, реестр модулей,
// шина событий.
type Server struct {
	guard           guardPort
	guardSeries     series
	statsSource     StatsSource
	statsSeries     *stats.Series
	statsMu         sync.Mutex
	statsSubs       int
	statsDone       chan struct{}
	failoverEnabled bool
	failover        failoverAdvisor
	dataDir         string
	// componentsDir — каталог компонентов (-components): приватный набор
	// узлов (nodes.json) для connection.import.*; пусто — <dataDir>/core-components.
	componentsDir string
	// subFetcher — загрузчик подписок (connection.import.* по URL и
	// автообновление subscriptions.json); nil — HTTPFetcher по умолчанию.
	// Инъекция в тестах (SetSubscriptionFetcher).
	subFetcher  subscriptions.Fetcher
	store       *storage.Store
	routingDB   *storage.Store
	journal     *storage.Journal
	secrets     *storage.FileSecretsStore
	bus         *kernel.Bus
	statsBus    *kernel.Bus
	kernel      *kernel.Registry
	jobsQueue   *jobs.Queue
	moduleStore *modulestore.Store
	moduleRT    *moduleRuntime
	// routingWake — пробуждение оркестратора маршрутизации после мутаций
	// настроек (буфер 1; такт — routingLoop, P0.4.3).
	routingWake chan struct{}
	// routingRun — блокировка такта оркестратора (такты не перекрываются).
	routingRun sync.Mutex
	// routingAdv — последнее решение планировщика маршрутизации (P0.6);
	// читается IPC-обработчиками (routing.state, health).
	routingAdv routingAdvisorState
	// reachCoord — координатор адаптивной маршрутизации (reachability);
	// создаётся в NewServer, запускается в Start, останавливается в Stop.
	// В режиме off планировщик простой.
	reachCoord   *kreach.Coordinator
	reachSession string
	liveReach    atomic.Pointer[AdaptiveSession]
	// mainOutboundDirect records that the active engine's proxy-tag outbound
	// is physically direct-only (Xray freedom / sing-box direct). Owner tokens
	// prevent a retiring predecessor from clearing a successor's capability.
	mainOutboundMu      sync.Mutex
	mainOutboundDirect  atomic.Bool
	mainOutboundServers map[string]bool
	mainOutboundNative  []NativePolicyRule
	mainOutboundOwner   uint64
	mainOutboundSeq     uint64
	executorMainOwner   uint64
	// reachCache — персистентный кеш reachability.v1.json (HMAC ключей);
	// nil если секрет недоступен (только RAM).
	reachCache *storage.ReachabilityCache
	// routingRestartFn — шов reconfigure планировщика (тесты); по умолчанию
	// handleConnectionRestart.
	routingRestartFn func(map[string]any) (map[string]any, *protocol.Error)
	// sysproxy — порт системного прокси (P0.4.3): подключается cmd; nil —
	// эффект не применяется. sysproxyBlock* — подавление повторов
	// Foreign/Denied до изменения наблюдаемого состояния.
	sysproxy          SystemProxyPort
	sysproxyMu        sync.Mutex
	sysproxyBlockObs  SystemProxyView
	sysproxyBlockText string
	operationMu       sync.Mutex
	// journalAppendFn — шов записи журнала операций (тесты двойного сбоя).
	journalAppendFn func(map[string]any) error
	token           string // токен локального сеанса (TCP-loopback)
	instanceID      string
	profileID       string

	// nodeMu/activeNodeSeen — последний подтверждённый узел движка между
	// поколениями сеанса (node.changed old→new при смене узла/рестарте).
	nodeMu         sync.Mutex
	activeNodeSeen string
	mu             sync.Mutex
	tr             transport.Transport
	connSem        chan struct{}
	stopOnce       sync.Once
	routingWG      sync.WaitGroup
	stopCh         chan struct{}
	acceptDone     chan struct{}

	// Надзор worker'а (D05): spawn инъектируется в тестах (SetWorkerSpawn),
	// по умолчанию — worker-роль этого же бинарника.
	supervisor  *supervisor.Supervisor
	supCancel   context.CancelFunc
	supDone     chan struct{}
	spawnWorker func(context.Context) (supervisor.Handle, error)
	// supervisorConfig — шов конфига надзора для тестов (нулевые поля —
	// значения по умолчанию); до создания надзора.
	supervisorConfig *supervisor.Config
	// Узкие швы для тестов причин отказа start/restart: по умолчанию —
	// реальные supervisor.RestartContext и waitWorkerReady.
	restartWorkerFn func(context.Context) error
	waitWorkerFn    func(context.Context, int64, time.Duration) (bool, string)
	// sessionMu/sessionCurrent — отмена текущей операции start/restart
	// (приоритет Stop, panic.disable_all, connection.stop).
	sessionMu      sync.Mutex
	sessionCurrent *sessionOp
	// runningBarrier — тестовый шов: барьер в точке принятия решения о
	// публикации running (TestRecheckStop). Вызывается с именем фазы.
	runningBarrier func(ctx context.Context, phase string)
	// workerGen — счётчик наблюдённых Ready от запущенных надзором worker'ов
	// (DS4-01: поколение готовности для подтверждения сеанса).
	workerGen atomic.Int64

	// Исполнитель проверок (Q4-R03): инъектируется в тестах (SetChecksRun),
	// по умолчанию — одноразовый worker-процесс (ADR-017).
	checksRun checksRunFunc

	// Серверный реестр rpc (Q4-G01): единый путь диспетчеризации для тестов
	// и прямых вызовов; соединения строят собственный реестр (бюджет на
	// соединение).
	rpcRegistry *rpc.Registry

	// Обновление (Q4-U03/U04): журнал установок, политика/расписание
	// (шов часов nowFunc — тестовые часы).
	updateJournal   *install.Journal
	policyMu        sync.Mutex
	updaterOnly     bool
	profileDir      string
	updateScheduler *policy.Scheduler
	nowFunc         func() time.Time
	// panicTimeout — бюджет подтверждения остановки надзора при аварийной остановке.
	panicTimeout time.Duration
	// catalogRead/catalogTimeout — источник и тайм-аут обновления каталога (DS2-01);
	// catalogRead инъектируется тестами для отмены/тайм-аута.
	catalogRead    func(ctx context.Context, path string) ([]byte, error)
	catalogTimeout time.Duration

	log *observability.Logger

	// platformProbe — DI-точка подключения реальных ОС-адаптеров (cmd).
	platformProbe PlatformProbe

	// elevatedOpExecutor — DI-точка elevated-операций через помощника (W2):
	// подключается cmd до Start; nil — elevated-операции не поддерживаются
	// (system.elevated → FEATURE_UNAVAILABLE).
	elevatedOpExecutor ElevatedOpExecutor
	releaseTUN         func() error

	// sessionExecutor — DI-точка исполнительного процесса сеанса (QR07):
	// подключается cmd до Start; nil — исполнитель не подключён.
	sessionExecutor SessionExecutor
	// executorReaper — порт возврата owned-ресурса после аварии (QR08).
	executorReaper ExecutorReaper
	executorMu     sync.Mutex

	// healthProber — порт проб (P0.5.3): подключается cmd; nil — пробы
	// не запускаются. dpi/tgws — контроллеры механизмов для сервисных
	// пунктов здоровья (адаптеры P1.2/P1.5; nil — «адаптер не подключён»).
	healthProber HealthProber
	dpi          DPIController
	tgws         TgwsController
	droute       DRouteController
	// trayDirFn — шов каталога настроек Tray (P1.6.2): cmd связывает на
	// Windows (%APPDATA%\bypass-tray); nil — импорт Tray недоступен.
	trayDirFn func() (string, error)
	// domainProbe — порт пробы доменов для аудита (P1.1.2); nil — по умолчанию.
	domainProbe DomainProber
	// networkDetector — порт определения сети (P1.2.2); nil — сеть неизвестна.
	networkDetector NetworkDetector
	// networkReviewMu/networkLastSample — сеть (P1 §5): сериализация
	// пересмотра (событие ОС и резервный опрос) и время последнего замера
	// для редкого опроса. События ОС приходят из detector.Watch в
	// networkEventLoop, отдельного канала уведомлений у сервера нет.
	networkReviewMu      sync.Mutex
	networkLastSample    atomic.Int64
	networkDebounceQuiet time.Duration
	networkDebounceMax   time.Duration
	// streamProbe — пробы YouTube/Discord для zapret.sweep (P1.2.3).
	streamProbe StreamProbe
	// qualityTestMu/qualityTests — RPC quality.test: ленивое состояние
	// (бюджет диагностических загрузок, одна активная задача, итоги);
	// qualityTestAdapter — тестовый адаптер (по умолчанию выключен),
	// qualityTestMetered — детектор лимитной сети (nil — без лимита).
	qualityTestMu      sync.Mutex
	qualityTests       *qualityTestManager
	qualityTestAdapter QualityTestAdapter
	qualityTestMetered func() bool
	// nodeCheckMu/nodeProber/nodeChecks — RPC connection.node_test (§3.4):
	// проер проверок узлов (cmd) и ленивое состояние прогонов.
	nodeCheckMu sync.Mutex
	nodeProber  NodeProber
	nodeChecks  *nodeCheckManager
	healthMu           sync.Mutex
	healthRunning      bool
	// auditPending — плановый аудит маршрутов уже запущен (P1.3 heal).
	auditPending bool
}

// SetLogger устанавливает журнал событий (B04.1: зависимости передаются
// явно из main).
func (s *Server) SetLogger(log *observability.Logger) { s.log = log }

// appendJournal пишет запись в журнал операций (шов для тестов).
func (s *Server) appendJournal(entry map[string]any) error {
	if s.journalAppendFn != nil {
		return s.journalAppendFn(entry)
	}
	return s.journal.Append(entry)
}

// sessionOp — отменяемый контекст текущей операции start/restart.
type sessionOp struct {
	cancel context.CancelFunc
	// finalizing — Start захватил право фиксации результата (атомарная
	// проверка отмены и захват под sessionMu, ADR-022). Отмена после
	// захвата не выполняется: Stop ждёт operationMu и фиксируется после
	// результата.
	finalizing bool
	// generation — поколение сеанса попытки starting (записывается после
	// saveSessionStart); привязывает разрешённый дрейф ревизии к попытке.
	generation int64
}

// beginSessionOp — начать отменяемую операцию сеанса; cleanup отменяет
// контекст и очищает регистрацию (только свою). Операции start/restart
// сериализованы operationMu, поэтому активна не более одной.
func (s *Server) beginSessionOp() (context.Context, func()) {
	ctx, cancel := context.WithCancel(context.Background())
	if s.stopping() {
		cancel()
	}
	op := &sessionOp{cancel: cancel}
	s.sessionMu.Lock()
	prev := s.sessionCurrent
	s.sessionCurrent = op
	s.sessionMu.Unlock()
	if prev != nil {
		prev.cancel()
	}
	cleanup := func() {
		cancel()
		s.sessionMu.Lock()
		if s.sessionCurrent == op {
			s.sessionCurrent = nil
		}
		s.sessionMu.Unlock()
	}
	return ctx, cleanup
}

// preemptSession — неблокирующе отменить активную операцию start/restart;
// возвращает, была ли отмена выполнена, и поколение сеанса отменённой
// попытки. Отмена выполняется под sessionMu: упорядочена с проверкой отмены
// и захватом права фиксации (sessionFinalizeOrdered) под той же блокировкой
// — ADR-022. Если Start уже захватил право фиксации (finalizing), отмена
// не выполняется: результат необратимо фиксируется, а Stop ждёт operationMu
// и завершается после согласованной границы.
func (s *Server) preemptSession() (bool, int64) {
	s.sessionMu.Lock()
	op := s.sessionCurrent
	cancelled := op != nil && !op.finalizing
	var gen int64
	if op != nil {
		gen = op.generation
		if cancelled {
			op.cancel()
		}
	}
	s.sessionMu.Unlock()
	return cancelled, gen
}

// sessionRecordGeneration записывает поколение сеанса попытки starting в
// активную операцию (под sessionMu): разрешённый дрейф ревизии Stop
// привязывается к поколению отменённой попытки.
func (s *Server) sessionRecordGeneration(gen int) {
	s.sessionMu.Lock()
	if s.sessionCurrent != nil {
		s.sessionCurrent.generation = int64(gen)
	}
	s.sessionMu.Unlock()
}

// PlatformResource — наблюдаемое состояние ресурса ОС (без импорта platform в daemon).
type PlatformResource struct {
	Resource string `json:"resource"`
	Enabled  bool   `json:"enabled"`
	Owner    string `json:"owner,omitempty"`
	Error    string `json:"error,omitempty"`
}

// PlatformProbe читает реальные ресурсы ОС через подключённый адаптер.
type PlatformProbe func() []PlatformResource

// SetPlatformProbe задаёт источник чтения ресурсов ОС (вызывается cmd до Start).
func (s *Server) SetPlatformProbe(fn PlatformProbe) { s.platformProbe = fn }

// ElevatedOpExecutor выполняет фиксированную elevated-операцию (tun_create/
// tun_remove/service_start/service_stop) через помощника (W2). Платформенная
// проводка (cmd): Windows — делегирование хэлперу через UAC; другие ОС —
// не подключается (nil → system.elevated возвращает FEATURE_UNAVAILABLE).
// Произвольные команды не выполняются — только фиксированные операции.
type ElevatedOpExecutor func(operation, name string) error

// ElevatedError — типизированная причина отказа elevated-операции (R07.4):
// фаза (launch | connect | operation) и причина. Проводка cmd маппит в неё
// платформенные фазовые ошибки; простая ошибка сохраняет совместимый
// PERMISSION_DENIED.
type ElevatedError struct {
	Phase  string
	Reason string
}

func (e *ElevatedError) Error() string { return "фаза " + e.Phase + ": " + e.Reason }

// SetElevatedOpExecutor задаёт источник elevated-операций (вызывается cmd до Start).
func (s *Server) SetElevatedOpExecutor(fn ElevatedOpExecutor) { s.elevatedOpExecutor = fn }

func platformHealth(probe PlatformProbe) map[string]any {
	out := map[string]any{"available": probe != nil, "resources": []any{}}
	if probe == nil {
		out["reason"] = "платформенный адаптер не подключён для этой ОС"
		return out
	}
	items := []any{}
	for _, r := range probe() {
		m := map[string]any{"resource": r.Resource, "enabled": r.Enabled}
		if r.Owner != "" {
			m["owner"] = r.Owner
		}
		if r.Error != "" {
			m["error"] = r.Error
		}
		items = append(items, m)
	}
	out["resources"] = items
	return out
}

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
	instanceID := hex.EncodeToString(idBytes)
	srv := &Server{
		dataDir:     dataDir,
		profileDir:  dataDir,
		store:       storage.NewStore(dataDir),
		routingDB:   storage.NewStore(filepath.Join(dataDir, "routing")),
		journal:     storage.NewJournal(dataDir),
		secrets:     storage.NewFileSecretsStore(filepath.Join(dataDir, "secrets")),
		bus:         kernel.NewBus(),
		statsBus:    kernel.NewBus(),
		kernel:      kernel.NewRegistry(),
		moduleStore: modulestore.New(filepath.Join(dataDir, "modules")),
		moduleRT:    newModuleRuntime(newModuleSettingsStore(dataDir)),
		routingWake: make(chan struct{}, 1),
		// Лимиты очереди (Q4-R05): GO-PLAN §C04 — первая версия обрабатывает
		// задания последовательно одним worker в пределах профиля с
		// ограниченной очередью. История терминальных заданий ограничена;
		// гарантия повтора отмены — журнал операций (персистентный), а не
		// история очереди. Префикс instance_id в job_id: нумерация после
		// перезапуска не переиспользует идентификаторы прошлого
		// экземпляра (Q4-D04).
		jobsQueue: jobs.NewLimited(context.Background(), 32, map[string]int{"checks": 8, "health": 1, "routes": 1, "zapret": 1}, 1, 128, instanceID),

		instanceID: instanceID,
		profileID:  "default",
		connSem:    make(chan struct{}, protocol.MaxConnections),
		stopCh:     make(chan struct{}),
	}
	// M13: политика восстановления (консервативные пороги; активный
	// исполнитель по умолчанию выключен).
	srv.failover.policy = failover.DefaultPolicy()
	// Сервисные адаптеры (P0): zapret2 и tg-ws-proxy — модули KindService.
	// Ядро не знает параметров поставщика: только контракт internal/service.
	srv.moduleRT.Register(zapret2.New(srv.moduleStore))
	srv.moduleRT.Register(tgwsproxy.New(srv.moduleStore, srv.secrets))
	// События жизненного цикла заданий (Q4-R06): запуск, прогресс,
	// завершение/отмена — с идентификаторами задания.
	srv.jobsQueue.SetObserver(func(id, class string, st jobs.State) {
		topic := "job.finished"
		if st == jobs.StateRunning {
			topic = "job.started"
		}
		srv.bus.Publish(topic, map[string]any{
			"job_id": id, "class": class, "state": st.String(),
		})
	})
	srv.jobsQueue.SetProgress(func(id string, done, total int) {
		srv.bus.Publish("job.progress", map[string]any{
			"job_id": id, "done": done, "total": total,
		})
	})
	srv.rpcRegistry = srv.buildRPCRegistry()
	srv.updateJournal = newUpdateJournal(dataDir)
	srv.updateScheduler = policy.NewScheduler(policy.Policy{})
	srv.nowFunc = time.Now
	srv.panicTimeout = 8 * time.Second
	// reachCoord — координатор адаптивной маршрутизации (создаётся всегда;
	// в режиме off простой, планировщик не запускается до Start). Кеш в RAM;
	// персистентный кеш — internal/storage/reachability_cache.go.
	srv.reachCoord = kreach.NewCoordinator(kreach.CoordinatorOptions{MaxEntries: 8192})
	srv.initReachabilityCache(dataDir)
	return srv, nil
}

// RegisterServiceAdapter — подключение сервисного адаптера к рантайму
// демона (канонический ID). Ядро регистрирует zapret2 и tg-ws-proxy; метод
// позволяет тестам и Composition-слою добавлять адаптеры без знания
// внутренностей рантайма.
func (s *Server) RegisterServiceAdapter(ad service.Adapter) {
	s.moduleRT.Register(ad)
}

// buildRPCRegistry — реестр rpc из контракта (Q4-G01): все 29 методов
// единственного пути. Реализованные методы получают валидатор схемы и
// обработчик; недоступные (фаза H) — обработчик FEATURE_UNAVAILABLE без
// валидатора (код контракта важнее проверки параметров); events.subscribe
// обслуживается каналом событий — на канале команд отказ InvalidRequest.
func (s *Server) buildRPCRegistry() *rpc.Registry {
	reg := rpc.NewRegistry(protocol.MaxPendingRequests)
	for name, spec := range REGISTRY {
		name, spec := name, spec
		if s.updaterOnly && spec.Service != "updater" {
			continue
		}
		if IsFeatureUnavailable(name) {
			reg.Register(spec.Service, name, unavailableHandler(name), nil)
			continue
		}
		if name == "events.subscribe" {
			reg.Register(spec.Service, name, func(ctx context.Context, params map[string]any) (map[string]any, error) {
				return nil, protocol.InvalidRequest("нужен канал events")
			}, nil)
			continue
		}
		handler := s.handlerFor(name)
		validate := func(params map[string]any) *protocol.Error { return ValidateParams(name, params) }
		reg.Register(spec.Service, name, func(ctx context.Context, params map[string]any) (map[string]any, error) {
			result, perr := handler(params)
			if perr != nil {
				return nil, perr
			}
			return result, nil
		}, validate)
	}
	return reg
}

func unavailableHandler(name string) rpc.Handler {
	return func(ctx context.Context, params map[string]any) (map[string]any, error) {
		return nil, protocol.NewError(protocol.KindFeatureUnavailable, "метод недоступен: "+name)
	}
}

// handlerFor — обработчик реализованного метода (старый switch заменён
// реестром; здесь — только связывание имён с обработчиками).
func (s *Server) handlerFor(name string) func(params map[string]any) (map[string]any, *protocol.Error) {
	switch name {
	case "core.hello":
		return s.handleHello
	case "guard.arm":
		return s.handleGuardArm
	case "core.health":
		return func(params map[string]any) (map[string]any, *protocol.Error) { return s.handleHealth() }
	case "state.get":
		return func(params map[string]any) (map[string]any, *protocol.Error) { return s.handleStateGet() }
	case "system.elevated":
		return s.handleSystemElevated
	case "jobs.list":
		return s.handleJobsList
	case "jobs.get":
		return s.handleJobsGet
	case "jobs.cancel":
		return s.handleJobsCancel
	case "operations.get":
		return s.handleOperationsGet
	case "checks.run":
		return s.handleChecksRun
	case "settings.get":
		return s.handleSettingsGet
	case "settings.patch":
		return s.handleSettingsPatch
	case "profiles.list":
		return s.handleProfilesList
	case "profiles.apply":
		return s.handleProfilesApply
	case "connection.nodes":
		return s.handleConnectionNodes
	case "connection.node_test":
		return s.handleConnectionNodeTest
	case "connection.select":
		return s.handleConnectionSelect
	case "connection.start":
		return s.handleConnectionStart
	case "connection.stop":
		return s.handleConnectionStop
	case "connection.restart":
		return s.handleConnectionRestart
	case "connection.import.preview":
		return s.handleConnectionImportPreview
	case "connection.import.commit":
		return s.handleConnectionImportCommit
	case "subscriptions.list":
		return s.handleSubscriptionsList
	case "subscriptions.refresh":
		return s.handleSubscriptionsRefresh
	case "subscriptions.patch":
		return s.handleSubscriptionsPatch
	case "subscriptions.remove":
		return s.handleSubscriptionsRemove
	case "routing.state":
		return s.handleRoutingState
	case "reachability.status":
		return s.handleReachabilityStatus
	case "reachability.explain":
		return s.handleReachabilityExplain
	case "reachability.reset":
		return s.handleReachabilityReset
	case "connections.list":
		return s.handleConnectionsList
	case "quality.nodes":
		return s.handleQualityNodes
	case "quality.history":
		return s.handleQualityHistory
	case "quality.test":
		return s.handleQualityTest
	case "routing.respond":
		return s.handleRoutingRespond
	case "service_catalog.import":
		return s.handleServiceCatalogImport
	case "routes.list":
		return s.handleRoutesList
	case "routes.audit":
		return s.handleRoutesAudit
	case "routes.rollback":
		return s.handleRoutesRollback
	case "routes.apply":
		return s.handleRoutesApply
	case "networks.list":
		return s.handleNetworksList
	case "zapret.sweep":
		return s.handleZapretSweep
	case "zapret.set_strategy":
		return s.handleZapretSetStrategy
	case "zapret.restart":
		return s.handleZapretRestart
	case "tgws.restart":
		return s.handleTgwsRestart
	case "droute.install":
		return s.handleDRouteInstall
	case "droute.uninstall":
		return s.handleDRouteUninstall
	case "migration.tray.plan":
		return s.handleMigrationTrayPlan
	case "migration.tray.apply":
		return s.handleMigrationTrayApply
	case "health.get":
		return s.handleHealthGet
	case "health.run":
		return s.handleHealthRun
	case "panic.disable_all":
		return s.handlePanicDisableAll
	case "panic.resume":
		return s.handlePanicResume
	case "transfer.analyze":
		return s.handleTransferAnalyze
	case "transfer.export":
		return s.handleTransferExport
	case "transfer.import":
		return s.handleTransferImport
	case "transfer.restore":
		return s.handleTransferRestore
	case "catalog.update":
		return s.handleCatalogUpdate
	case "modules.list":
		return s.handleModulesList
	case "modules.get":
		return s.handleModulesGet
	case "modules.plan":
		return s.handleModulesPlan
	case "modules.enable":
		return s.handleModulesEnable
	case "modules.disable":
		return s.handleModulesDisable
	case "modules.runtime.status":
		return s.handleModulesRuntimeStatus
	case "modules.runtime.start":
		return s.handleModulesRuntimeStart
	case "modules.runtime.stop":
		return s.handleModulesRuntimeStop
	case "modules.runtime.restart":
		return s.handleModulesRuntimeRestart
	case "modules.profiles.list":
		return s.handleModulesProfilesList
	case "modules.profiles.validate":
		return s.handleModulesProfilesValidate
	case "modules.profiles.select":
		return s.handleModulesProfilesSelect
	case "modules.settings.get":
		return s.handleModulesSettingsGet
	case "modules.settings.update":
		return s.handleModulesSettingsUpdate
	case "modules.credentials.get":
		return s.handleModulesCredentialsGet
	case "updater.hello":
		return s.handleUpdaterHello
	case "updater.status":
		return s.handleUpdaterStatus
	case "updater.check":
		return s.handleUpdaterCheck
	case "updater.policy.get":
		return s.handleUpdaterPolicyGet
	case "updater.policy.set":
		return s.handleUpdaterPolicySet
	case "updater.install":
		return s.handleUpdaterInstall
	case "updater.rollback":
		return s.handleUpdaterRollback
	case "updater.modules.apply":
		return s.handleUpdaterModulesApply
	case "updater.modules.rollback":
		return s.handleUpdaterModulesRollback
	case "core.prepare_update":
		return s.handlePrepareUpdate
	case "core.abort_update":
		return s.handleAbortUpdate
	case "core.commit_update":
		return s.handleCommitUpdate
	}
	return func(params map[string]any) (map[string]any, *protocol.Error) {
		return nil, protocol.InternalError("обработчик не реализован: " + name)
	}
}

// handleSystemElevated — триггер elevated-операции (W2): делегирует фиксированную
// операцию (operation из enum контракта) помощнику через DI-исполнитель (cmd).
// Исполнитель не подключён (платформа не поддерживает elevated) —
// FEATURE_UNAVAILABLE; отказ исполнителя (UAC/права/бэкенд) — PERMISSION_DENIED
// с сохранением сообщения. Ложного успеха нет.
func (s *Server) handleSystemElevated(params map[string]any) (map[string]any, *protocol.Error) {
	op, _ := params["operation"].(string)
	name, _ := params["name"].(string)
	if s.elevatedOpExecutor == nil {
		return nil, protocol.NewError(protocol.KindFeatureUnavailable, "elevated-операции не поддерживаются на этой платформе")
	}
	// Повторная (зеркальная контракту и хелперу) проверка: произвольная служба
	// ОС или чужое имя TUN не доходят до elevated-исполнителя.
	switch op {
	case helper.OpTUNCreate, helper.OpTUNRemove:
		if !helper.ValidTUNName(name) {
			return nil, protocol.NewError(protocol.KindInvalidParams, "недопустимое имя TUN-адаптера")
		}
	case helper.OpServiceStart, helper.OpServiceStop:
		if !helper.AllowedService(name) {
			return nil, protocol.NewError(protocol.KindInvalidParams, "служба не входит в белый список продукта")
		}
	default:
		return nil, protocol.NewError(protocol.KindInvalidParams, "неизвестная elevated-операция")
	}
	if err := s.elevatedOpExecutor(op, name); err != nil {
		// R07.4: фазы различимы — отказ запуска (в т.ч. UAC) совместимо
		// PERMISSION_DENIED; утрата подключения — INTERNAL_ERROR; неопределённый
		// исход операции — OUTCOME_UNKNOWN (сверка состояния до повтора).
		var ee *ElevatedError
		if errors.As(err, &ee) {
			switch ee.Phase {
			case "launch":
				return nil, protocol.NewError(protocol.KindPermissionDenied, err.Error())
			case "connect":
				return nil, protocol.NewError(protocol.KindInternalError, err.Error())
			case "operation":
				return nil, protocol.NewError(protocol.KindOutcomeUnknown, err.Error())
			}
		}
		return nil, protocol.NewError(protocol.KindPermissionDenied, err.Error())
	}
	return map[string]any{"ok": true, "operation": op}, nil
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
	panicDisabled := false
	if !s.updaterOnly {
		// F02: миграция чувствительных ключей состояния в хранилище
		// секретов (повторяемая; сбой миграции не блокирует запуск —
		// состояние остаётся прежним, открытые значения не теряются).
		if err := s.migrateSecretsToStore(); err != nil {
			s.emit(observability.Event{
				OperationID: "secrets-migrate", ModuleID: "storage", Generation: 1,
				ResultCode: observability.CodeInternal,
			}, "secrets.migration_failed")
		}
		if err := s.reconcileConnectionStatus(); err != nil {
			lock.Release()
			return fmt.Errorf("сверка состояния сеанса: %w", err)
		}
		st, err := s.store.Load()
		if err != nil {
			lock.Release()
			return fmt.Errorf("чтение состояния: %w", err)
		}
		panicDisabled, _ = st.Data["panic_disabled"].(bool)
		// QR08: возврат owned-ресурса исполнителя после аварии (чужой процесс
		// не затрагивается; без порта возврата ресурс не трогаем).
		if reclaimed, conflict := s.reconcileOwnedExecutor(); reclaimed > 0 || conflict {
			code := observability.CodeOK
			if conflict {
				code = observability.CodeConflict
			}
			s.emit(observability.Event{OperationID: "executor-reconcile", ModuleID: "daemon", Generation: 1, ResultCode: code}, "executor.owned_reconciled")
		}
		// P1.6: сверка рантайма модулей после перезапуска демона (журнал и
		// фактический владелец; неизвестные процессы не усыновляются;
		// автозапуск только при явной политике on).
		s.reconcileModules()
	}
	// Очистка журнала при старте (Q4-D05): сбой очистки не мешает запуску —
	// журнал остаётся прежним, запись об ошибке в наблюдаемости.
	if _, cerr := s.journal.Compact(journalRetention); cerr != nil {
		s.emit(observability.Event{
			OperationID: "journal-compact", ModuleID: "storage", Generation: 1,
			ResultCode: observability.CodeInternal,
		}, "journal.compact_failed")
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
	if s.updaterOnly {
		go s.runSchedule()
	} else {
		var serr error
		if panicDisabled {
			// panic_disabled сохранён: worker не спавним, но объект надзора
			// готовим halted, чтобы panic.resume мог его возобновить.
			serr = s.ensureSupervisor()
			if serr == nil {
				s.supervisor.Halt()
			}
		} else {
			serr = s.startSupervisor()
		}
		if serr != nil {
			s.tr = nil
			tr.Stop()
			lock.Release()
			return serr
		}
	}
	s.acceptDone = make(chan struct{})
	if !s.updaterOnly && s.failoverEnabled && s.failover.permit != nil {
		go s.recoveryLoop()
	}
	if !s.updaterOnly {
		s.routingWG.Go(s.routingLoop)
		// События ОС о смене сети (P1 §5): один пересмотр на серию
		// уведомлений; детектор без событий горутину не запускает.
		s.routingWG.Go(s.networkEventLoop)
		// Автообновление подписок (§3.3): при старте и далее по такту;
		// такт входит в routingWG — Stop ждёт завершения (загрузка
		// отменяется контекстом остановки).
		s.routingWG.Go(s.subscriptionLoop)
	}
	// Координатор адаптивной маршрутизации: планировщик фоновых проб
	// запускается вместе с сервером (в режиме off задач нет — простой).
	if s.reachCoord != nil {
		s.reachCoord.Start()
	}
	go s.acceptLoop(tr, lock)
	return nil
}

// reconcileConnectionStatus — безопасное продолжение после перезапуска
// (F4-06, DS4-01): сеанс не пережил перезапуск демона (worker — дочерний
// процесс прежнего экземпляра), сохранённый running устарел — сбрасываем в
// stopped; незавершённый переход (starting/stopping) переводится в recovery
// и остаётся видимым клиенту до разрешения. Сироты прежнего поколения
// автоматически не удаляются (требуют проверки на ОС — VM): непроверенная
// очистка запрещена.
func (s *Server) reconcileConnectionStatus() error {
	changed := false
	_, err := s.store.Update(func(st *storage.State) (bool, error) {
		// Ветка решения — чистая модель (M02): running устарел → stopped;
		// незавершённый переход → recovery; прочие состояния без изменений.
		if target := session.DecideRecover(connStatus(st)); target != "" {
			if terr := transitionSession(st, target, ObsStartupReconcile); terr != nil {
				return false, terr
			}
			changed = true
		}
		return changed, nil
	})
	if err != nil {
		return err
	}
	if changed {
		s.emit(observability.Event{OperationID: "connection-reconcile", ModuleID: "daemon", Generation: 1, ResultCode: observability.CodeOK}, "connection.status_reset_after_restart")
	}
	return nil
}

// ensureSupervisor создаёт объект надзора worker'а, не запуская его цикл:
// по умолчанию — worker-роль этого же бинарника (доверенный путь,
// фиксированный аргумент).
func (s *Server) ensureSupervisor() error {
	if s.supervisor != nil {
		return nil
	}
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
	cfg := supervisor.Config{
		ModuleID: "worker",
		OnReady:  func() { s.workerGen.Add(1) },
	}
	if s.supervisorConfig != nil {
		cfg.ReadyTimeout = s.supervisorConfig.ReadyTimeout
		cfg.MaxRestarts = s.supervisorConfig.MaxRestarts
		cfg.Window = s.supervisorConfig.Window
		cfg.BaseDelay = s.supervisorConfig.BaseDelay
		cfg.MaxDelay = s.supervisorConfig.MaxDelay
		cfg.StablePeriod = s.supervisorConfig.StablePeriod
	}
	s.supervisor = supervisor.New(cfg, spawn)
	return nil
}

// runSupervisor запускает цикл надзора (один раз на объект, пока предыдущий
// цикл не завершён).
func (s *Server) runSupervisor() {
	ctx, cancel := context.WithCancel(context.Background())
	s.supCancel = cancel
	done := make(chan struct{})
	s.supDone = done
	sup := s.supervisor
	go func() {
		defer close(done)
		_ = sup.Run(ctx)
	}()
}

// supervisorLoopActive — цикл надзора запущен и ещё не завершён.
func (s *Server) supervisorLoopActive() bool {
	if s.supDone == nil {
		return false
	}
	select {
	case <-s.supDone:
		return false
	default:
		return true
	}
}

// startSupervisor создаёт и запускает надзор worker'а (штатный старт).
func (s *Server) startSupervisor() error {
	if err := s.ensureSupervisor(); err != nil {
		return err
	}
	s.runSupervisor()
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
		// Отменить текущий start/restart до ожидания надзора и исполнителя.
		s.preemptSession()
		s.routingWG.Wait()
		s.systemProxySafeOff()
		for _, id := range []string{zapret2.ID, tgwsproxy.ID} {
			if s.moduleRT != nil && s.moduleRT.moduleRunning(id) {
				_, _ = s.moduleRuntimeStop(nil, "shutdown", id)
			}
		}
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
		// R05: собственный исполнитель сеанса гасится при остановке демона;
		// при неподтверждённом выходе маркер владельца сохраняется.
		_ = s.stopSessionExecutor()
		// Пул узлов живой сессии закрывается: lease освобождаются.
		s.closeLivePool()
		if s.releaseTUN != nil {
			_ = s.releaseTUN()
		}
		// Координатор адаптивной маршрутизации: остановка планировщика.
		if s.reachCoord != nil {
			s.reachCoord.Stop()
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

// serve обслуживает соединение от hello до закрытия.
// Первое сообщение — core.hello или updater.hello, затем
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

// handshake — первое сообщение соединения: core.hello или updater.hello. Возвращает канал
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
	if method != "updater.hello" && (s.updaterOnly || method != "core.hello") {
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
	if perr := ValidateParams(method, params); perr != nil {
		s.sendRaw(conn, errorResponse(id, perr))
		return "", false
	}
	hello := s.handleHello
	if method == "updater.hello" {
		hello = s.handleUpdaterHello
	}
	result, derr := hello(params)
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
// Бюджет запросов — на соединение: реестр rpc создаётся на соединение.
func (s *Server) serveCommands(conn transport.Connection, reader *protocol.MessageReader) {
	reg := s.buildRPCRegistry()
	for {
		raw, ok := s.nextMessage(conn, reader)
		if !ok {
			return
		}
		resp, close := s.handleMessage(raw, reg)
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

// serveEvents обслуживает канал событий. Первое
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
	// Endpoint обновления не рекламирует события ядра: метод core-семейства
	// отклоняется до подписки (F1-05).
	if s.updaterOnly {
		s.sendRaw(conn, errorResponse(id, protocol.MethodNotFound(method)))
		return
	}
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
	if params["instance_id"] != s.instanceID {
		s.sendRaw(conn, errorResponse(id, protocol.NewError(protocol.KindResyncRequired, "экземпляр службы изменился")))
		return
	}
	afterSeq := int64(0)
	if n, ok := params["after_seq"].(json.Number); ok {
		if v, err := n.Int64(); err == nil {
			afterSeq = v
		}
	}
	bus := s.bus
	wantStats, _ := params["stats"].(bool)
	if wantStats {
		bus = s.statsBus
		if afterSeq == 0 {
			afterSeq = bus.LatestSeq()
		}
	}
	sub, err := bus.Subscribe(afterSeq, protocol.MaxEventQueue)
	if err != nil {
		s.sendRaw(conn, errorResponse(id, protocol.NewError(protocol.KindResyncRequired,
			"требуется переподписка")))
		return
	}
	defer bus.Unsubscribe(sub)
	// M12: жизненный цикл сборщика статистики — запуск после первой
	// подписки, остановка после последней (один сборщик на источник).
	if wantStats {
		s.statsSubscriberAdded()
		defer s.statsSubscriberRemoved()
	}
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

// eventParams формирует данные уведомления.
func (s *Server) eventParams(ev kernel.Event) map[string]any {
	return map[string]any{
		"instance_id": s.instanceID,
		"seq":         ev.Seq,
		"topic":       ev.Type,
		"data":        ev.Data,
	}
}

// encodeEvent — нотификация события; чрезмерная — требование снимка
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
// Возвращает (ответ, разрыв соединения). Диспетчеризация — rpc.Registry
// (единый путь: реестр из контракта, валидаторы, бюджет, коды ошибок).
func (s *Server) handleMessage(raw []byte, reg *rpc.Registry) ([]byte, bool) {
	msg, perr := protocol.ParseMessage(raw)
	if perr != nil {
		// Ошибку разбора можно ответить только при известном id.
		var id any
		return errorResponse(id, perr), false
	}
	if !protocol.HasID(msg) {
		// Уведомления клиента не требуют ответа.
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
	result, derr := reg.Dispatch(context.Background(), method, params)
	if derr != nil {
		return errorResponse(id, derr), false
	}
	return successResponse(id, result)
}

// dispatch — диспетчеризация через rpc.Registry (серверный реестр; путь
// тестов и прямых вызовов). Продакшен-соединения используют реестр на
// соединение (бюджет запросов — на соединение, контракт IPC).
func (s *Server) dispatch(method string, params map[string]any) (map[string]any, *protocol.Error) {
	return s.rpcRegistry.Dispatch(context.Background(), method, params)
}

// handleJobsList — список заданий (internal/kernel/jobs).
func (s *Server) handleJobsList(params map[string]any) (map[string]any, *protocol.Error) {
	state, _ := params["state"].(string)
	limit := int64(50)
	if n, ok := params["limit"].(json.Number); ok {
		limit, _ = n.Int64()
		limit = max(1, min(limit, 500))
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

// handleHello согласует версию API и возможности.
// При отсутствии общей версии или возможностей возвращается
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
	// update) не объявляются до подключения адаптеров.
	available := map[string]bool{}
	for _, cap := range s.kernel.Capabilities() {
		available[cap] = true
	}
	for _, cap := range CapabilitiesFor("core") {
		available[cap] = true
	}
	if !s.supervisorReady() {
		delete(available, "connection.control")
		delete(available, "panic")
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
	// DS4-01: виды готовности разделены — API отвечает; хранилище читаемо;
	// диагностический worker под надзором running; конфигурация профиля
	// полна; сеанс подтверждён живым worker'ом. Диагностическая готовность
	// (status=ok) не требует настроенного профиля и запущенного сеанса.
	st, err := s.store.Load()
	storageReady := err == nil
	apiReady := true
	workerReady := s.supervisor != nil && s.supervisor.State() == supervisor.StateRunning
	configReady := false
	missing := []string{"state"}
	session := map[string]any{"state": SessionStopped, "generation": 0, "observation": ObsStateOnly}
	if storageReady && st != nil {
		missing = missingSessionConfig(st)
		configReady = len(missing) == 0
		session = effectiveSession(st, workerReady)
	}
	sessionRunning := session["state"] == SessionRunning
	// R04: утрата обязательного процесса видна клиенту — сеанс running при
	// мёртвом исполнителе не подтверждается (деградация с причиной).
	if sessionRunning {
		if ex := s.currentExecutor(); ex != nil && !ex.Status().Running {
			session = map[string]any{
				"state":       SessionDegraded,
				"generation":  session["generation"],
				"observation": session["observation"],
				"reason":      "исполнитель сеанса завершился: подтверждённого сеанса нет",
			}
			sessionRunning = false
		}
	}
	status := "ok"
	if !storageReady || !workerReady {
		status = "degraded"
	}
	// QR07: исполнитель сеанса отражается отдельно от API, worker'а,
	// конфигурации и платформы; причина деградации видна в reason.
	executorState := executorHealth(s.currentExecutor(), sessionRunning)
	if sessionRunning && executorState["path"] == "unavailable" {
		session["state"] = SessionDegraded
		session["reason"] = executorState["reason"]
		sessionRunning = false
	}
	readiness := map[string]any{
		"http_path":          sessionRunning && executorState["path"] == "verified",
		"api":                apiReady,
		"storage":            storageReady,
		"worker":             workerReady,
		"diagnostics_worker": workerReady,
		"config":             configReady,
		"session":            sessionRunning,
		"executor":           executorState["ready"],
	}
	out := map[string]any{
		"status":         status,
		"version":        CoreVersion,
		"api_version":    protocol.APIVersion,
		"instance_id":    s.instanceID,
		"profile_id":     s.profileID,
		"readiness":      readiness,
		"session":        session,
		"executor":       executorState,
		"graph":          healthGraph(session, executorState),
		"config_missing": missing,
		"platform":       platformHealth(s.platformProbe),
	}
	if g := s.guardHealth(); g != nil {
		out["guard"] = g
		graph := out["graph"].(map[string]any)
		graph["nodes"] = append(graph["nodes"].([]map[string]any), map[string]any{"id": "linux_guard", "state": g["state"], "scope": g["scope"]})
	}
	// M13: диагностика политики восстановления (активный исполнитель
	// по умолчанию выключен; пассивные рекомендации отделены).
	if st != nil {
		out["failover"] = s.failoverDiagnostics(st)
	}
	return out, nil
}

func (s *Server) handleStateGet() (map[string]any, *protocol.Error) {
	// Читаем курсор до снимка. Повтор события безопаснее пропуска изменения.
	seq := s.bus.LatestSeq()
	st, err := s.store.Load()
	if err != nil {
		return nil, protocol.InternalError("чтение состояния: " + err.Error())
	}
	return map[string]any{"revision": st.Revision, "data": publicSnapshot(st.Data), "instance_id": s.instanceID, "event_seq": seq}, nil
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
	return runService(dataDir, log, false, nil, nil, nil, nil, nil, Adapters{})
}

// RunWithProbe запускает демон с подключённым ОС-адаптером (DI из cmd).
func RunWithProbe(dataDir string, log *observability.Logger, probe PlatformProbe) error {
	return runService(dataDir, log, false, probe, nil, nil, nil, nil, Adapters{})
}

// RunWithExecutor запускает демон с ОС-адаптером, исполнительным процессом
// сеанса, портом возврата owned-ресурса и elevated-исполнителем (DI из cmd,
// QR07/QR08/W2). elevated — делегирование elevated-операций помощнику;
// nil — elevated-операции не поддерживаются (platform-dependent).
func RunWithExecutor(dataDir string, log *observability.Logger, probe PlatformProbe, executor SessionExecutor, reaper ExecutorReaper, elevated ElevatedOpExecutor, release func() error) error {
	return runService(dataDir, log, false, probe, executor, reaper, elevated, release, Adapters{})
}

// RunWithAdapters — запуск с набором портов эффектов (P0.4.4): пустые
// поля Adapters — соответствующий эффект не подключается.
func RunWithAdapters(dataDir string, log *observability.Logger, probe PlatformProbe, executor SessionExecutor, reaper ExecutorReaper, elevated ElevatedOpExecutor, release func() error, adapters Adapters) error {
	return runService(dataDir, log, false, probe, executor, reaper, elevated, release, adapters)
}

func RunUpdater(dir string) error {
	return runService(dir, nil, true, nil, nil, nil, nil, nil, Adapters{})
}

func runService(dataDir string, log *observability.Logger, updaterOnly bool, probe PlatformProbe, executor SessionExecutor, reaper ExecutorReaper, elevated ElevatedOpExecutor, release func() error, adapters Adapters) error {
	server, err := NewServer(dataDir)
	if err != nil {
		return err
	}
	if updaterOnly {
		server.updaterOnly = true
		server.dataDir = filepath.Join(dataDir, "updater")
		server.journal = storage.NewJournal(server.dataDir)
		server.rpcRegistry = server.buildRPCRegistry()
	}
	server.releaseTUN = release
	server.SetLogger(log)
	if probe != nil {
		server.SetPlatformProbe(probe)
	}
	if executor != nil {
		server.SetSessionExecutor(executor)
		server.bindRecoveryPolicy(executor)
		if g, ok := executor.(guardPort); ok && g.GuardEnabled() {
			server.SetGuardAdapter(g)
		}
		if src, ok := executor.(interface {
			StatsSource
			EngineStatsEnabled() bool
		}); ok && src.EngineStatsEnabled() {
			server.SetStatsSource(src)
		}
	}
	if reaper != nil {
		server.SetExecutorReaper(reaper)
	}
	if elevated != nil {
		server.SetElevatedOpExecutor(elevated)
	}
	// Порты эффектов (P0.4.4/P0.5.3): подключаются только непустые.
	if adapters.SystemProxy != nil {
		server.SetSystemProxyPort(adapters.SystemProxy)
	}
	if adapters.HealthProber != nil {
		server.SetHealthProber(adapters.HealthProber)
	}
	if !updaterOnly {
		server.wireRoutingModules(adapters.DPI)
	}
	if adapters.Network != nil {
		server.SetNetworkDetector(adapters.Network)
	}
	if adapters.Tgws != nil {
		server.SetTgwsController(adapters.Tgws)
	}
	if adapters.DRoute != nil {
		server.SetDRouteController(adapters.DRoute)
	}
	if adapters.TrayDir != nil {
		server.SetTrayDirFn(adapters.TrayDir)
	}
	if adapters.ComponentsDir != "" {
		server.SetComponentsDir(adapters.ComponentsDir)
	}
	if adapters.NodeProber != nil {
		server.SetNodeProber(adapters.NodeProber)
	}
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
