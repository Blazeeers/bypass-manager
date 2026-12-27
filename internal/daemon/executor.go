package daemon

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/domain/config"
	"github.com/Blazeeers/bypass-manager/internal/guardipc"
	"github.com/Blazeeers/bypass-manager/internal/observability"
	"github.com/Blazeeers/bypass-manager/internal/protocol"
)

// QR07: жизненный цикл исполнительного процесса сеанса. Порт объявлен в
// допустимом слое (daemon); реализация подключается через cmd/bypass-manager
// (DI, depguard: daemon не импортирует реализацию). Диагностика (worker)
// остаётся отдельной: исполнитель — это процесс-сеанс, который слушает
// локальный порт и перенаправляет запросы к адресу узла.

// ExecutorCandidate — проверенный кандидат запуска исполнителя: поколение
// сеанса, адрес прослушивания, адрес узла, токен цепочки и путь маркера
// владельца (QR08). Routing — вход BuildConfig для движка Xray (P0.3.2);
// nil — старое поведение (компиляция узла без маршрутизации).
type ExecutorCandidate struct {
	NodeID          string
	CatalogRevision int
	Generation      int64
	ListenAddr      string
	UpstreamAddr    string
	Token           string
	OwnedFile       string
	Routing         *config.Input
	Adaptive        *AdaptiveSession
	// AdaptiveFactory — фабрика свежей adaptive-сессии для пересборки
	// движка при смене сети (P1 §5): старый adaptive после Retire не
	// переиспользуется; профиль и строгие запреты берутся из текущего
	// состояния. nil — пересборка с adaptive недоступна.
	AdaptiveFactory func() *AdaptiveSession
	// FullTunnel — полный туннель (P1.4):cmd поднимает openFullTunnel
	// вместо openTunnel; ExecutorStatus.TUN=true. Выводится только из
	// строгого режима (CaptureMode==tun_full), никогда из факта захвата.
	FullTunnel bool
	// CaptureMode — типизированный режим захвата: existing_proxy, tun_split
	// или tun_full. Передаётся платформенному адаптеру без догадок по флагам.
	CaptureMode string
}

// ExecutorStatus — наблюдаемый статус исполнителя: запуск, поколение,
// выбранный адрес, PID процесса и причина отказа/деградации.
// PathMeasuredAt — время последнего измерения пути (снимок свежести, M01):
// читатель health проверяет свежесть независимо от живости наблюдателя.
type ExecutorStatus struct {
	ProbeCycles        int
	LastCycle          time.Duration
	Engine             string
	EngineVersion      string
	UDPAdapterPort     int
	UDPTransport       string
	TUN                bool
	MainOutboundDirect bool
	MainOutboundKnown  bool
	OutboundDirect     map[string]bool
	// NativePolicyRules are the ordered applied node-policy restrictions.
	// They are runtime-only and never serialized into diagnostics.
	NativePolicyRules []NativePolicyRule `json:"-"`
	Path              string             // verified, unavailable or empty when no HTTP probe exists
	PathMeasuredAt    time.Time
	Running           bool
	Generation        int64
	ListenAddr        string
	PID               int
	Reason            string
}

// ExecutorReaper — порт возврата owned-ресурса после аварии (QR08): демон
// вызывает его при согласовании старта с сохранённым реестром владельца.
// Реализация (cmd, ОС-зависимая) проверяет владение (pid + generation по
// маркеру) и завершает только собственный процесс; чужой не затрагивает.
// Возвращает nil при возврате/отсутствии процесса, ошибку — при конфликте.
type ExecutorReaper func(pid int, generation int64) error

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

// SetExecutorReaper задаёт порт возврата owned-ресурса после аварии (QR08).
func (s *Server) SetExecutorReaper(r ExecutorReaper) {
	s.executorMu.Lock()
	defer s.executorMu.Unlock()
	s.executorReaper = r
}

// ownedMarkerFile — путь маркера владельца исполнителя (пишет движок).
func (s *Server) ownedMarkerFile() string {
	return filepath.Join(s.dataDir, "executor-owned.json")
}

// reconcileOwnedExecutor — согласование после аварии (QR08): источник
// истины — маркер владельца, записанный движком (эффект запуска). Если он
// есть, процесс прежнего поколения должен быть возвращён: reaper сверяет
// владение (pid + generation) и завершает только собственный процесс.
// Чужой процесс не затрагивается (конфликт). Без порта возврата ресурс не
// трогаем (непроверенная очистка запрещена). Возвращает число возвращённых
// ресурсов и признак конфликта.
func (s *Server) reconcileOwnedExecutor() (reclaimed int, conflict bool) {
	raw, err := os.ReadFile(s.ownedMarkerFile())
	if err != nil {
		return 0, false // маркера нет — возвращать нечего
	}
	var marker struct {
		Generation int64  `json:"generation"`
		PID        int    `json:"pid"`
		Listen     string `json:"listen"`
	}
	if json.Unmarshal(raw, &marker) != nil || marker.PID <= 0 {
		return 0, false // битый маркер — не трогаем
	}
	s.executorMu.Lock()
	reaper := s.executorReaper
	s.executorMu.Unlock()
	if reaper == nil {
		return 0, false
	}
	if rerr := reaper(marker.PID, marker.Generation); rerr != nil {
		return 0, true
	}
	_ = os.Remove(s.ownedMarkerFile())
	return 1, false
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
// запуск и ожидание Ready ограничены бюджетом подтверждения и отменяются
// контекстом операции сеанса. Возвращает ошибку отказа или nil при
// подтверждённом поколении.
func (s *Server) confirmSessionExecutor(ctx context.Context) *protocol.Error {
	ex := s.currentExecutor()
	if ex == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if s.sessionCancelled(ctx) {
		return protocol.NewError(protocol.KindBusy, "сеанс не подтверждён: запуск отменён")
	}
	st, err := s.store.Load()
	if err != nil {
		return protocol.NewError(protocol.KindOutcomeUnknown, "итог старта требует сверки")
	}
	gen := connGeneration(st)
	applied, _ := st.Data["applied_node"].(string)
	upstream, uerr := nodeEndpoint(st.Data, applied)
	if uerr != nil {
		// R04: рабочий сеанс требует адреса узла. Исполнитель подключён —
		// запускать нечего: понятная причина отказа без ложного running
		// (неполный узел можно хранить и редактировать, но не запускать).
		return protocol.NewError(protocol.KindBusy, "рабочий сеанс не подтверждается: "+uerr.Error())
	}
	token, terr := newSessionToken()
	if terr != nil {
		return protocol.NewError(protocol.KindOutcomeUnknown, "токен сеанса не сгенерирован")
	}
	budget := sessionConfirmTimeout
	if strings.HasPrefix(upstream, "external:") {
		budget = 100 * time.Second
	}
	runCtx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	catalog, _ := st.Data["catalog"].(map[string]any)
	var proof guardipc.Report
	required, ok := ex.(interface{ RequireNamespaceGuard() bool })
	mustGuard := ok && required.RequireNamespaceGuard()
	if mustGuard {
		var verified bool
		proof, verified = s.namespaceProof()
		if !verified {
			return protocol.NewError(protocol.KindBusy, "защита namespace не подтверждена")
		}
	}
	eff := s.executorRouting(st)
	routingInput, rerr := s.buildRoutingInput(st, eff)
	if rerr != nil {
		return protocol.InternalError("сборка конфигурации маршрутизации")
	}
	// FullTunnel derives only from the strict mode; split capture still keeps
	// a policy entry and must never be passed to the executor as full tunnel.
	fullTunnel := routingInput.FullTunnel()
	captureMode := routingInput.CaptureMode()
	adaptive := s.newAdaptive(st, applied, routingInput)
	var adaptiveFactory func() *AdaptiveSession
	if adaptive != nil {
		adaptiveFactory = func() *AdaptiveSession {
			cur := st
			if loaded, lerr := s.store.Load(); lerr == nil {
				cur = loaded
			}
			in := routingInput
			if r2, rerr := s.buildRoutingInput(cur, s.executorRouting(cur)); rerr == nil {
				in = r2
			}
			return s.newAdaptive(cur, applied, in)
		}
	}
	startT0 := time.Now()
	est, serr := ex.Start(runCtx, ExecutorCandidate{NodeID: applied, CatalogRevision: intFromValue(catalog["rev"]),
		Generation: int64(gen), ListenAddr: "127.0.0.1:0", UpstreamAddr: upstream, Token: token,
		OwnedFile: s.ownedMarkerFile(), Routing: routingInput, Adaptive: adaptive, AdaptiveFactory: adaptiveFactory, FullTunnel: fullTunnel,
		CaptureMode: captureMode,
	})
	startMS := time.Since(startT0).Milliseconds()
	if mustGuard && !s.sameGuard(proof) {
		_ = s.stopSessionExecutor()
		return protocol.NewError(protocol.KindBusy, "защита изменилась во время запуска")
	}
	// Отмена операции/остановка сильнее результата запуска: running не
	// публикуется, а успевший стартовать исполнитель гасится ограниченным Stop.
	if s.sessionCancelled(ctx) {
		_ = s.stopSessionExecutor()
		return protocol.NewError(protocol.KindBusy, "сеанс не подтверждён: запуск отменён")
	}
	if serr != nil {
		s.clearExecutorMainOutbound()
		if adaptive != nil {
			adaptive.engineStartFailed()
		}
		// A platform that cannot guarantee safe capture refuses before any
		// system change; surface that as capability_missing, not a generic
		// start failure.
		if strings.Contains(serr.Error(), "capability_missing") {
			s.emit(observability.Event{ModuleID: "executor", Generation: int64(gen), DurationMS: startMS, ResultCode: ExecutorStageCapabilityMissing}, "executor.start_failed")
			return &protocol.Error{
				Kind:    protocol.KindBusy,
				Message: "сеанс не подтверждён: " + serr.Error(),
				Data:    map[string]any{"reason_code": "capability_missing"},
			}
		}
		// Безопасная стадия отказа — в событие журнала, Data ошибки и
		// журнал операции; сырой текст ошибки в код/журнал не попадает
		// (он логируется на стороне исполнителя в cmd/bypass-manager).
		stage := executorStartStage(serr)
		s.emit(observability.Event{ModuleID: "executor", Generation: int64(gen), DurationMS: startMS, ResultCode: stage}, "executor.start_failed")
		return &protocol.Error{
			Kind:    protocol.KindBusy,
			Message: "сеанс не подтверждён: исполнитель не подтвердил запуск",
			Data:    map[string]any{"reason_code": ReasonExecutorStartFailed, "stage": stage},
		}
	}
	if !est.Running || est.Generation != int64(gen) {
		s.clearExecutorMainOutbound()
		if adaptive != nil {
			adaptive.engineStartFailed()
		}
		stage := ExecutorStageObserverStopped
		if est.Generation != int64(gen) {
			stage = ExecutorStageGenerationMismatch
		}
		s.emit(observability.Event{ModuleID: "executor", Generation: int64(gen), DurationMS: startMS, ResultCode: stage}, "executor.start_not_confirmed")
		return &protocol.Error{
			Kind:    protocol.KindBusy,
			Message: "сеанс не подтверждён: исполнитель не подтвердил запуск",
			Data:    map[string]any{"reason_code": ReasonExecutorStartFailed, "stage": stage},
		}
	}
	if est.MainOutboundKnown {
		s.publishExecutorOutboundCapabilitiesWithNative(est.MainOutboundDirect, est.OutboundDirect, est.NativePolicyRules)
	}
	s.recordRouting(eff, s.routingSettingsKey(st))
	// QR08: эффект запуска зафиксирован маркером владельца (пишет движок до
	// кадра Ready); при аварии демон вернёт ресурс по маркеру и порту reaper.
	return nil
}

// stopSessionExecutor — остановка исполнительного процесса (stop/restart/
// panic): ждёт выхода процесса в пределах бюджета подтверждения. R05:
// возвращает подтверждённый результат и ошибку; различает уже завершившийся
// процесс (идемпотентный повтор) и неопределённый исход (тайм-аут или процесс
// жив после команды) — при неопределённом исходе маркер владельца и сведения
// для сверки сохраняются, stopped не публикуется.
func (s *Server) stopSessionExecutor() error {
	ex := s.currentExecutor()
	if ex == nil {
		return nil
	}
	status := ex.Status()
	if !status.Running && status.Engine == "" {
		s.clearExecutorMainOutbound()
		return nil // уже завершившийся процесс: повтор идемпотентен
	}
	budget := sessionConfirmTimeout
	if status.TUN {
		budget = 35 * time.Second
	}
	ctx, cancel := context.WithTimeout(context.Background(), budget)
	defer cancel()
	_, serr := ex.Stop(ctx)
	if serr != nil && status.Engine != "" {
		return serr
	}
	if ex.Status().Running {
		if serr != nil {
			return fmt.Errorf("исполнитель не вышел после остановки: %v", serr)
		}
		return fmt.Errorf("исполнитель не вышел после остановки")
	}
	// Выход подтверждён наблюдением: ресурс возвращён, реестр владельца удалён.
	s.clearExecutorMainOutbound()
	_ = os.Remove(s.ownedMarkerFile())
	return nil
}

// pathFreshnessWindow — срок актуальности измерения пути (M01): три
// интервала текущего наблюдателя (5 с). Измерение старше окна — устаревшее:
// путь не подтверждён до нового результата (сон, смена сети/профиля/процесса).
const pathFreshnessWindow = 15 * time.Second

// executorHealth — наблюдаемое состояние исполнителя для health (QR07:
// исполнитель отражается отдельно от API, worker'а и конфигурации).
// Свежесть пути проверяется независимо от живости наблюдателя (M01).
func executorHealth(e SessionExecutor, sessionRunning bool) map[string]any {
	out := map[string]any{"ready": false, "path": "unknown"}
	if e == nil {
		out["reason"] = "исполнитель не подключён для этой ОС"
		return out
	}
	st := e.Status()
	if st.Engine != "" {
		out["engine"] = st.Engine
		out["protocol"] = "socks5"
		out["tun"] = st.TUN
	}
	if st.Path != "" {
		out["path"] = st.Path
	}
	// Снимок свежести: время последнего измерения и признак устаревания.
	// Устаревшее измерение не подтверждает путь: до нового результата путь
	// unknown (не verified), если только отказ не подтверждён ранее.
	measured := st.PathMeasuredAt
	age := time.Since(measured)
	stale := measured.IsZero() || age < 0 || age > pathFreshnessWindow
	out["probe_cycles"] = st.ProbeCycles
	if st.ProbeCycles > 0 {
		out["last_cycle_ms"] = st.LastCycle.Milliseconds()
	}
	out["path_measured_at"] = ""
	if !measured.IsZero() {
		out["path_measured_at"] = measured.UTC().Format(time.RFC3339)
	}
	out["path_stale"] = stale
	if stale && st.Path != "" && st.Path != "unavailable" {
		out["path"] = "unknown"
	}
	out["ready"] = st.Running && sessionRunning && st.Path != "unavailable"
	out["generation"] = int(st.Generation)
	if st.ListenAddr != "" {
		out["listen"] = st.ListenAddr
	}
	if st.EngineVersion != "" {
		out["engine_version"] = st.EngineVersion
	}
	if st.UDPTransport != "" {
		out["udp_transport"] = st.UDPTransport
	}
	if st.UDPAdapterPort > 0 {
		out["udp_adapter_port"] = st.UDPAdapterPort
	}
	if st.Reason != "" {
		out["reason"] = st.Reason
	}
	return out
}

// Offline graph snapshot. IDs are local to the daemon instance and generation.
func healthGraph(s, e map[string]any) map[string]any {
	state := "inactive"
	if e["ready"] == true {
		state = "ready"
	}
	return map[string]any{"generation": s["generation"],
		"nodes": []map[string]any{
			{"id": "session", "state": s["state"]},
			{"id": "executor", "state": state},
			{"id": "http_path", "state": e["path"]}},
		"edges": []map[string]string{{"from": "session", "to": "executor"}, {"from": "executor", "to": "http_path"}}}
}
