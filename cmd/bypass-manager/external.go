package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/component"
	"github.com/Blazeeers/bypass-manager/internal/component/flowproxy"
	"github.com/Blazeeers/bypass-manager/internal/component/pathquality"
	"github.com/Blazeeers/bypass-manager/internal/daemon"
	"github.com/Blazeeers/bypass-manager/internal/domain/config"
	"github.com/Blazeeers/bypass-manager/internal/domain/routing"
	"github.com/Blazeeers/bypass-manager/internal/modulestore"
)

// tunExclude — список исключений полного туннеля (P1.4): приватные
// диапазоны, адрес сервера узла (если это IPv4) и подсеть адреса моста
// (198.18.0.0/30 — маскированный префикс, иначе FullBridgeConfig отклонит).
func tunExclude(node component.Node) []string {
	exclude := append([]string(nil), routing.DefaultTunBypassSubnets...)
	exclude = append(exclude, "198.18.0.0/30")
	if target := node.Target(); target != "" {
		if ip := net.ParseIP(target); ip != nil && ip.To4() != nil {
			exclude = append(exclude, target+"/32")
		}
	}
	return exclude
}

// childProc — минимальный интерфейс процесса движка/моста: реальный
// component.Child или фейк в unit-тестах восстановления сети §5.
type childProc interface {
	DoneCh() <-chan struct{}
	Alive() bool
	PID() int
	Stop() error
}

type realChild struct{ c *component.Child }

func (r realChild) DoneCh() <-chan struct{} { return r.c.Done }
func (r realChild) Alive() bool             { return r.c.Alive() }
func (r realChild) PID() int                { return r.c.PID() }
func (r realChild) Stop() error             { return r.c.Stop() }

// externalRun — один подтверждённый запуск внешнего движка (и моста):
// процесс, привязка к интерфейсу, конвейер пути. Пересоздаётся при смене
// сети (§5): старый run останавливается до запуска нового (одно активное
// поколение).
type externalRun struct {
	split              *splitPlan
	bridgeName         string
	child              childProc
	release            func() error // освобождение TUN/моста (nil — нет)
	cleanup            func()       // очистка adaptive relay (Retire + Close)
	path               *pathMonitor
	addr               string
	engine             string
	engineVersion      string
	tun                bool
	mainOutboundDirect bool
	outboundDirect     map[string]bool
	nativePolicyRules  []daemon.NativePolicyRule
	releaseLease       func()
	adapter            *flowproxy.Adapter // адаптер совместимости UDP (nil — мост идёт в движок напрямую)
	adapterPort        int
	udpTransport       string
}

func (r *externalRun) pid() int {
	if r == nil || r.child == nil {
		return 0
	}
	return r.child.PID()
}

// stopResources идемпотентно останавливает процесс, снимает TUN и очищает
// adaptive. Порядок: процесс → мост/TUN → relay.
func (r *externalRun) stopResources() error {
	if r == nil {
		return nil
	}
	var errs []error
	if r.child != nil {
		if err := r.child.Stop(); err != nil {
			errs = append(errs, fmt.Errorf("stop engine: %w", err))
		}
	}
	if r.release != nil {
		release := r.release
		r.release = nil
		if err := release(); err != nil {
			errs = append(errs, fmt.Errorf("release bridge: %w", err))
		}
	}
	if r.adapter != nil {
		adapter := r.adapter
		r.adapter = nil
		_ = adapter.Close()
	}
	if r.cleanup != nil {
		cleanup := r.cleanup
		r.cleanup = nil
		cleanup()
	}
	if r.releaseLease != nil {
		releaseLease := r.releaseLease
		r.releaseLease = nil
		releaseLease()
	}
	return errors.Join(errs...)
}

type externalSession struct {
	mu         sync.Mutex
	run        *externalRun
	state      daemon.ExecutorStatus
	finished   chan struct{}
	cleanupErr error
	// watchCtx/watchCancel — контекст поколения наблюдателя (M01): Stop
	// отменяет его немедленно, пробы и восстановление после смены сети
	// прерываются вместе с наблюдателем.
	watchCtx    context.Context
	watchCancel context.CancelFunc

	// Пересборка движка при смене сети (§5): новый конфиг с привязкой к
	// текущему исходному интерфейсу, подтверждение пути и передачи данных.
	// nil — пересборка недоступна (сессия переводится в unavailable).
	rebuild func(ctx context.Context) (*externalRun, error)
	// Наблюдение сети (§5): ключ снимка (маршрут/index/адреса/DNS без TUN),
	// события ОС, период резервного опроса, окно объединения уведомлений.
	netKey      func(ctx context.Context) string
	netEvents   <-chan struct{}
	netPoll     time.Duration
	netDebounce time.Duration
	// sleep — ожидание backoff (nil — таймер); подмена в тестах.
	sleep func(ctx context.Context, d time.Duration) bool
	// retryDelays — ограниченная последовательность задержек повторов при
	// недоступной сети (nil — defaultNetRetryDelays); число попыток =
	// len(retryDelays)+1, после чего сессия ждёт следующей смены сети.
	retryDelays []time.Duration
	// now — источник времени наблюдателя (nil — time.Now); wakeGap — порог
	// разрыва между итерациями, после которого считается пробуждение после
	// сна: путь должен быть подтверждён заново до Running=true.
	now     func() time.Time
	wakeGap time.Duration

	// netGen — счётчик поколений восстановления после смены сети
	// (наблюдаемость и тесты: одно активное поколение на переход).
	netGen     atomic.Uint64
	lastNetKey string
}

// pathProbeBudget — предельное время одной проверки наблюдателя (пробы и
// критерий данных): зависшая проба не блокирует наблюдателя дольше бюджета.
const pathProbeBudget = 10 * time.Second

const (
	defaultNetPoll     = 30 * time.Second
	defaultNetDebounce = 300 * time.Millisecond
	// defaultWakeGap — разрыв между итерациями наблюдателя, считающийся
	// пробуждением после сна (обычный тик пути — 5 с, резервный опрос — 30 с
	// может дать разрыв до 30 с у ожидающего select, поэтому порог выше
	// периода опроса и проверяется только по монотонному времени).
	defaultWakeGap = 45 * time.Second
)

func (s *externalSession) nowTime() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

// defaultNetRetryDelays — ограниченный backoff восстановления: 1+2+4+8+16+30 с
// (7 попыток), затем ожидание следующей смены сети (без бесконечного цикла).
var defaultNetRetryDelays = []time.Duration{
	1 * time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 16 * time.Second, 30 * time.Second,
}

func (s *externalSession) currentRun() *externalRun {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.run
}

func (s *externalSession) bridge() string {
	if r := s.currentRun(); r != nil {
		return r.bridgeName
	}
	return ""
}

func (s *externalSession) enginePID() int {
	if r := s.currentRun(); r != nil {
		return r.pid()
	}
	return 0
}

func (s *externalSession) health() daemon.ExecutorStatus {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.state
	if s.run == nil {
		return st
	}
	st.MainOutboundDirect = s.run.mainOutboundDirect
	st.MainOutboundKnown = true
	st.OutboundDirect = s.run.outboundDirect
	st.NativePolicyRules = s.run.nativePolicyRules
	st.EngineVersion = s.run.engineVersion
	st.UDPAdapterPort = s.run.adapterPort
	st.UDPTransport = s.run.udpTransport
	if s.run.child == nil || !s.run.child.Alive() {
		st.Running = false
		st.Path = "unavailable"
		st.Reason = "внешний компонент завершился"
	}
	return st
}

// externalLaunchSpec — параметры запуска/пересборки внешнего движка.
type externalLaunchSpec struct {
	dir, registry, alias string
	gen                  int64
	managed, noMonitor   bool
	routing              *config.Input
	capture              string
	observe              func(string, time.Duration)
	node                 component.Node
	binDir               string
	adaptiveFactory      func() *daemon.AdaptiveSession
}

// launchRun создаёт и подтверждает один запуск: конфиг движка с привязкой
// выходов к текущему исходному интерфейсу, процесс, TUN/мост, оценка пути.
// Adaptive (если есть) монтируется в конфиг и получает Ready() только после
// подтверждения пути. Возвращает run либо ошибку (все созданные ресурсы
// освобождены).
func (spec *externalLaunchSpec) launchRun(ctx context.Context, adaptive *daemon.AdaptiveSession) (*externalRun, error) {
	node := spec.node
	fullTunnel := spec.capture == "tun_full"
	split := spec.capture == "tun_split"
	if err := ctx.Err(); err != nil {
		if adaptive != nil {
			adaptive.Retire()
		}
		return nil, err
	}
	// Adaptive, не дошедшая до installAdaptive (ошибка конфига/порта/движка),
	// должна быть Retire'нута: иначе свежая сессия из AdaptiveFactory
	// остаётся с незакрытым пулом/циклами. После installAdaptive очисткой
	// владеет cleanup (run.cleanup при успехе или defer ниже при ошибке).
	adaptiveOwned := false
	if adaptive != nil {
		defer func() {
			if !adaptiveOwned {
				adaptive.Retire()
			}
		}()
	}
	var lease func()
	var err error
	if spec.registry != "" {
		lease, err = modulestore.New(spec.registry).Lease(node.Engine)
		if err != nil {
			return nil, err
		}
		defer func() {
			if lease != nil {
				lease()
			}
		}()
	}
	ln, err := spec.listenProxy()
	if err != nil {
		return nil, err
	}
	port := ln.Addr().(*net.TCPAddr).Port
	addr := ln.Addr().String()
	ln.Close()
	cfg, err := engineConfigFromDir(spec.dir, node, spec.alias, port, spec.routing)
	if err != nil {
		return nil, err
	}
	if spec.routing != nil && node.Engine == "xray" && !node.TUN {
		preparedRouting := prepareEngineRoutingInput(spec.dir, spec.alias, node, port, spec.routing)
		if err := prepareXrayRuntime(cfg.(map[string]any), spec.binDir, node, port, preparedRouting); err != nil {
			return nil, err
		}
	}
	native, nerr := nativePolicyRulesFromNode(node, port)
	if nerr != nil {
		return nil, stageWrap(daemon.ExecutorStageNodeConfigInvalid, nerr)
	}
	var cleanup func()
	if adaptive != nil {
		if fullTunnel || node.TUN {
			return nil, stageWrap(daemon.ExecutorStageNodeConfigInvalid, errors.New("adaptive routing unavailable for TUN"))
		}
		cleanup, err = installAdaptive(cfg.(map[string]any), node.Engine, port, adaptive, spec.dir, spec.alias, native...)
		if err != nil {
			return nil, err
		}
		adaptiveOwned = true
		defer func() {
			if cleanup != nil {
				cleanup()
			}
		}()
	}
	var plan *splitPlan
	var fullIface string
	if fullTunnel && runtime.GOOS == "linux" {
		// Linux full tunnel captures the VPN server address like any other
		// destination; only loopback and the bridge subnet are excluded from
		// the TUN (linuxFullExclude). The engine's own external sockets are
		// pinned to the physical uplink before the bridge routes are installed.
		iface, e := splitInterface(ctx)
		if e != nil {
			return nil, e
		}
		policy, ok := cfg.(map[string]any)
		if !ok {
			return nil, stageWrap(daemon.ExecutorStageNodeConfigInvalid, errors.New("invalid full tunnel policy"))
		}
		if e := pinFullExits(policy, node.Engine, iface); e != nil {
			return nil, stageWrap(daemon.ExecutorStageNodeConfigInvalid, e)
		}
		fullIface = iface
	}
	if split {
		if spec.routing == nil || !spec.routing.TunSplit {
			return nil, stageWrap(daemon.ExecutorStageNodeConfigInvalid, errors.New("missing tun_split routing policy"))
		}
		iface, e := splitInterface(ctx)
		if e != nil {
			if strings.Contains(e.Error(), "capability_missing") {
				return nil, e
			}
			return nil, stageWrap(daemon.ExecutorStageSplitInterfaceMissing, e)
		}
		policy, ok := cfg.(map[string]any)
		if !ok {
			return nil, stageWrap(daemon.ExecutorStageNodeConfigInvalid, errors.New("invalid split policy"))
		}
		if e := pinSplitExits(policy, node.Engine, iface); e != nil {
			return nil, stageWrap(daemon.ExecutorStageSplitConfigInvalid, e)
		}
		plan = &splitPlan{name: "bypass-tun-" + relayPassword()[:4], iface: iface, dir: spec.dir, registry: spec.registry, managed: spec.managed, leased: node.Engine == "sing-box"}
	}
	child, err := component.Start(spec.binDir, node.Engine, cfg)
	if err != nil {
		return nil, stageWrap(daemon.ExecutorStageEngineStartFailed, err)
	}
	transport := ""
	switch {
	case fullTunnel:
		transport = string(component.TransportTunFull)
	case split:
		transport = string(component.TransportTunSplit)
	case node.TUN:
		transport = string(component.TransportTunHost)
	}
	version := component.EngineVersion(node.Engine, runtime.GOOS)
	run := &externalRun{
		split: plan, child: realChild{c: child}, cleanup: cleanup, addr: addr,
		engine: node.Engine, engineVersion: version, udpTransport: transport,
		mainOutboundDirect: nodeOutboundDirectOnly(node),
		outboundDirect:     outboundCapabilities(spec.dir, spec.alias, node, spec.routing),
		nativePolicyRules:  native,
	}
	cleanup = nil // теперь владеет run
	fail := func(cerr error) (*externalRun, error) {
		stopErr := run.stopResources()
		if stopErr != nil {
			return nil, errors.Join(cerr, stopErr)
		}
		return nil, cerr
	}
	// Адаптер совместимости UDP: в TUN-режиме мост sing-box кладёт в
	// UDP ASSOCIATE адрес назначения, а socks-inbound Xray 26.11.9 такую
	// ассоциацию не релеит. Адаптер принимает мост и открывает ассоциацию
	// к Xray с DST 0.0.0.0:0; waitPathWith/пробы по-прежнему идут на порт
	// движка. Решение — по таблице возможностей (overrides selfcheck из
	// data-dir).
	bridgePort := port
	if transport != "" && node.Engine == "xray" {
		overrides := component.ReadCapabilityOverrides(spec.dir)
		tr := component.Transport(transport)
		state := component.Evaluate(node.Engine, version, runtime.GOOS, tr, component.CapabilityTunUDPv6Bridge, overrides)
		if component.NeedsUDPCompatibilityAdapter(node.Engine, version, runtime.GOOS, tr, overrides) {
			adapter, aerr := flowproxy.NewAdapter(flowproxy.AdapterOptions{
				Upstream:        addr,
				Idle:            120 * time.Second,
				MaxAssociations: 64,
				Logf:            log.Printf,
			})
			if aerr != nil {
				return fail(stageWrap(daemon.ExecutorStageEngineStartFailed, aerr))
			}
			run.adapter = adapter
			run.adapterPort = adapter.Port()
			go adapter.Serve()
			bridgePort = adapter.Port()
			log.Printf("udp adapter: engine=%s transport=%s state=%s listen=127.0.0.1:%d upstream=%s",
				node.Engine, transport, state.State, adapter.Port(), addr)
		}
	}
	// Wait for the process to accept SOCKS connections, then verify the route.
	if err := waitPathWith(ctx, run.child, node, addr); err != nil {
		return fail(err)
	}
	var release func() error
	if fullTunnel {
		// Полный туннель (P1.4): TUN ловит весь трафик кроме exclude;
		// финальный outbound — SOCKS на bridgePort (адаптер или движок).
		// Linux-адаптер игнорирует переданный exclude и использует
		// собственный минимальный список.
		release, run.bridgeName, err = openFullTunnelWith(ctx, spec.dir, spec.registry, spec.managed, node.Engine == "sing-box", fullIface, bridgePort, tunExclude(node))
		run.release = release
		if err == nil {
			err = waitPathWith(ctx, run.child, node, "")
		}
		if err != nil {
			return fail(err)
		}
		run.tun = true
	} else if split {
		// Split capture sends new TUN flows into the common policy entry and
		// only allows exits permitted by the rule. Opening it is delegated to
		// the platform adapter, which refuses with capability_missing when it
		// cannot guarantee a loop-free direct exit.
		release, err = openSplitTunnel(ctx, bridgePort, plan)
		run.release = release
		if err == nil {
			err = waitPathWith(ctx, run.child, node, "")
		}
		if err != nil {
			return fail(err)
		}
		run.tun = true
	} else if node.TUN {
		release, err = openTunnel(node.Target(), bridgePort, node.Routes)
		run.release = release
		if err == nil {
			err = waitPathWith(ctx, run.child, node, "")
		}
		if err != nil {
			return fail(err)
		}
		run.tun = true
	}
	// Единая оценка пути наблюдателя. Цель 0 — Probe через SOCKS. Цель 1 —
	// Probe2 (вторая независимая цель, INC-0001-A) через SOCKS; без Probe2 —
	// путь TUN (при TUN); без второй привязки — одиночный режим (проба не
	// отправляется).
	var secondProbe pathProbe
	if node.Probe2 != "" {
		secondProbe = func(ctx context.Context) error { return node.Probe2Path(ctx, addr) }
	} else if node.TUN || fullTunnel || split {
		secondProbe = func(ctx context.Context) error { return node.ProbePath(ctx, "") }
	}
	// Критерий данных: DataProbe — потоковая проба с детерминированным спросом
	// (INC-0001-B): данные текут → DataOK, обрыв/пустой поток → DataStopped.
	// Контекст поколения проверки передаётся в потоковый запрос (M01):
	// Stop отменяет запрос немедленно. Без DataProbe поток не ожидается —
	// простой допустим (критерий не задан).
	var dataCrit pathData
	if node.DataProbe != "" {
		dataCrit = func(ctx context.Context) pathquality.DataState {
			if err := node.DataProbePath(ctx, addr); err != nil {
				return pathquality.DataStopped
			}
			return pathquality.DataOK
		}
	}
	run.path = newPathMonitor(
		func(ctx context.Context) error { return node.ProbePath(ctx, addr) },
		secondProbe,
		dataCrit,
		pathquality.CurrentObserver,
	)
	if adaptive != nil {
		adaptive.Ready()
	}
	// Lease модуля движка живёт столько же, сколько run: освобождается в
	// stopResources (Stop, смена сети, завершение процесса).
	run.releaseLease = lease
	lease = nil
	return run, nil
}

func waitPathWith(ctx context.Context, child childProc, node component.Node, addr string) error {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	for {
		if child != nil && !child.Alive() {
			return stageWrap(daemon.ExecutorStageEngineExited, errors.New("внешний компонент завершился до проверки пути"))
		}
		if err := node.ProbePath(ctx, addr); err == nil && (child == nil || child.Alive()) {
			return nil
		}
		select {
		case <-childDone(child):
			return stageWrap(daemon.ExecutorStageEngineExited, errors.New("внешний компонент завершился"))
		case <-ctx.Done():
			return stageWrap(daemon.ExecutorStageProbeFailed, errors.New("проверка сетевого пути не прошла"))
		case <-time.After(150 * time.Millisecond):
		}
	}
}

func childDone(child childProc) <-chan struct{} {
	if child == nil {
		return nil
	}
	return child.DoneCh()
}

// confirmDataPath — подтверждение передачи данных после пересборки (§5):
// при заданном DataProbe поток должен реально пойти до Running=true.
func confirmDataPath(ctx context.Context, node component.Node, addr string) error {
	if node.DataProbe == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	for {
		if err := node.DataProbePath(ctx, addr); err == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return stageWrap(daemon.ExecutorStageProbeFailed, errors.New("передача данных после смены сети не подтверждена"))
		case <-time.After(150 * time.Millisecond):
		}
	}
}

func startExternal(ctx context.Context, dir, registry, alias string, gen int64, managed, noMonitor bool, routingInput *config.Input, capture string, observe func(string, time.Duration), factory func() *daemon.AdaptiveSession, adaptive ...*daemon.AdaptiveSession) (*externalSession, error) {
	// Capture mode is explicit end to end: legacy empty means existing proxy
	// entries; strict full tunnel is derived only from tun_full. A node that
	// brings its own TUN is rejected before any system change in split mode.
	switch capture {
	case "", "existing_proxy", "tun_full", "tun_split":
	default:
		return nil, fmt.Errorf("unknown capture mode %q", capture)
	}
	if capture == "" {
		capture = "existing_proxy"
	}
	node, err := component.Load(dir, alias)
	if errors.Is(err, os.ErrNotExist) {
		return nil, stageWrap(daemon.ExecutorStageNodesMissing, err)
	}
	if err != nil {
		return nil, stageWrap(daemon.ExecutorStageNodeConfigInvalid, err)
	}
	if capture == "tun_split" && node.TUN {
		return nil, stageWrap(daemon.ExecutorStageNodeConfigInvalid, errors.New("tun_split incompatible: node brings its own TUN"))
	}
	var initialAdaptive *daemon.AdaptiveSession
	if len(adaptive) > 0 {
		initialAdaptive = adaptive[0]
	}
	if initialAdaptive != nil && (capture == "tun_full" || node.TUN) {
		return nil, stageWrap(daemon.ExecutorStageNodeConfigInvalid, errors.New("adaptive routing unavailable for TUN"))
	}
	binDir, err := engineDir(dir, registry, node.Engine, managed)
	if err != nil {
		return nil, stageWrap(daemon.ExecutorStageEngineStartFailed, err)
	}
	spec := &externalLaunchSpec{
		dir: dir, registry: registry, alias: alias, gen: gen, managed: managed, noMonitor: noMonitor,
		routing: routingInput, capture: capture, observe: observe, node: node, binDir: binDir,
		adaptiveFactory: factory,
	}
	run, err := spec.launchRun(ctx, initialAdaptive)
	if err != nil {
		// Причина отказа запуска — в daemon-лог (stderr); в ответ/журнал
		// уходит только безопасный код стадии (ExecutorStartError).
		log.Printf("external: launchRun failed: stage=%s err=%v", ExecutorStartStageCode(err), err)
		return nil, err
	}
	s := &externalSession{
		run:      run,
		finished: make(chan struct{}),
		state: daemon.ExecutorStatus{
			Generation: gen, ListenAddr: run.addr, PID: run.pid(), Engine: node.Engine,
			EngineVersion: run.engineVersion, UDPAdapterPort: run.adapterPort, UDPTransport: run.udpTransport,
			TUN: run.tun, MainOutboundDirect: run.mainOutboundDirect, MainOutboundKnown: true, OutboundDirect: run.outboundDirect,
			NativePolicyRules: run.nativePolicyRules,
			Running:           true, Path: "verified", PathMeasuredAt: time.Now(),
		},
	}
	// Пересборка при смене сети (§5): свежий adaptive из фабрики (старый
	// Retire'нут очисткой run), новый конфиг с привязкой к текущему
	// интерфейсу, подтверждение пути и передачи данных до Running=true.
	s.rebuild = func(rctx context.Context) (*externalRun, error) {
		var next *daemon.AdaptiveSession
		if initialAdaptive != nil {
			if spec.adaptiveFactory == nil {
				return nil, errors.New("adaptive factory unavailable for network rebuild")
			}
			next = spec.adaptiveFactory()
		}
		fresh, lerr := spec.launchRun(rctx, next)
		if lerr != nil {
			log.Printf("external: rebuild launchRun failed: stage=%s err=%v", ExecutorStartStageCode(lerr), lerr)
			return nil, lerr
		}
		if derr := confirmDataPath(rctx, node, fresh.addr); derr != nil {
			_ = fresh.stopResources()
			return nil, derr
		}
		return fresh, nil
	}
	// Наблюдение сети (§5): снимок исходной сети от платформенного детектора
	// (маршрут/index/адреса/DNS, без bypass-tun-*), события ОС и редкий опрос.
	s.watchCtx, s.watchCancel = context.WithCancel(context.Background())
	det := netInfoPort()
	if sd, ok := det.(interface {
		Snapshot(context.Context) routing.NetworkSnapshot
	}); ok {
		s.netKey = func(c context.Context) string { return sd.Snapshot(c).StableKey() }
	}
	if src, ok := det.(interface {
		Watch(context.Context) <-chan struct{}
	}); ok {
		s.netEvents = src.Watch(s.watchCtx)
	}
	s.netPoll = defaultNetPoll
	s.netDebounce = defaultNetDebounce
	go func() {
		defer close(s.finished)
		s.watch(noMonitor, observe)
	}()
	return s, nil
}

// watch — наблюдатель сессии: путь, готовность TUN, события сети и
// восстановление. Одно активное поколение run: старый run останавливается
// до запуска нового; Stop отменяет watchCtx и прерывает восстановление.
func (s *externalSession) watch(disabled bool, observe func(string, time.Duration)) {
	// Выход наблюдателя по любой причине (в т.ч. <-childDoneC при падении
	// движка) отменяет ctx поколения: подписки src.Watch (iphlpapi/netlink)
	// не живут до Stop().
	if s.watchCancel != nil {
		defer s.watchCancel()
	}
	run := s.currentRun()
	var pathC <-chan time.Time
	var pathT *time.Timer
	if !disabled && run != nil && run.path != nil {
		pathT = time.NewTimer(run.path.interval)
		pathC = pathT.C
		defer pathT.Stop()
	}
	var checkC <-chan time.Time
	if run != nil && (run.split != nil || run.bridgeName != "") {
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		checkC = ticker.C
	}
	var pollC <-chan time.Time
	if s.netKey != nil {
		poll := s.netPoll
		if poll <= 0 {
			poll = defaultNetPoll
		}
		pt := time.NewTicker(poll)
		pollC = pt.C
		defer pt.Stop()
		// Начальный ключ сети фиксируется до первого сравнения: смена
		// определяется относительно него.
		s.mu.Lock()
		s.lastNetKey = ""
		s.mu.Unlock()
		s.reviewNetwork(s.watchCtx)
	}
	var deb *time.Timer
	var debC <-chan time.Time
	var coalescer networkEventCoalescer
	quiet := s.netDebounce
	if quiet <= 0 {
		quiet = defaultNetDebounce
	}
	coalescer.quiet, coalescer.max = quiet, 2*quiet
	armDebounce := func(d time.Duration) {
		if d < 0 {
			d = 0
		}
		if deb == nil {
			deb = time.NewTimer(d)
		} else {
			if !deb.Stop() {
				select {
				case <-deb.C:
				default:
				}
			}
			deb.Reset(d)
		}
		debC = deb.C
	}
	defer func() {
		if deb != nil {
			deb.Stop()
		}
	}()
	suspect := false
	// netEvents — локальная копия канала событий ОС: после закрытия
	// снимается из select (nil), чтобы не крутить busy-loop; остаются ctx,
	// таймеры пути и резервный опрос.
	netEvents := s.netEvents
	wakeGap := s.wakeGap
	if wakeGap <= 0 {
		wakeGap = defaultWakeGap
	}
	lastLoop := s.nowTime()
	for {
		nowLoop := s.nowTime()
		if nowLoop.Sub(lastLoop) > wakeGap {
			// Пробуждение после сна (в симуляции — скачок инъецированного
			// времени): прежнее подтверждение пути устарело.
			lastLoop = nowLoop
			s.onWake(s.watchCtx)
			lastLoop = s.nowTime()
			continue
		}
		lastLoop = nowLoop
		run = s.currentRun()
		var childDoneC <-chan struct{}
		if run != nil {
			childDoneC = childDone(run.child)
		}
		select {
		case <-s.watchCtx.Done():
			if r := s.currentRun(); r != nil {
				err := r.stopResources()
				s.mu.Lock()
				s.run = nil
				s.cleanupErr = errors.Join(s.cleanupErr, err)
				s.state.Running = false
				s.state.EngineVersion = ""
				s.state.UDPAdapterPort = 0
				s.state.UDPTransport = ""
				s.state.MainOutboundDirect = false
				s.state.MainOutboundKnown = true
				s.state.OutboundDirect = nil
				s.state.NativePolicyRules = nil
				s.mu.Unlock()
			}
			return
		case <-childDoneC:
			engine := ""
			if run != nil {
				engine = run.engine
			}
			err := run.stopResources()
			s.mu.Lock()
			if s.run == run {
				s.run = nil
			}
			s.cleanupErr = errors.Join(s.cleanupErr, err)
			s.state = daemon.ExecutorStatus{Reason: "внешний процесс завершился", Path: "unavailable", Engine: engine, MainOutboundKnown: true}
			s.mu.Unlock()
			return
		case <-checkC:
			if run != nil {
				if run.split != nil {
					iface, err := net.InterfaceByName(run.split.iface)
					if err != nil || iface.Flags&net.FlagUp == 0 || !splitReady(run.split.name) {
						checkC = nil
						_ = run.child.Stop()
					}
				} else if run.bridgeName != "" && !fullTunnelReady(run.bridgeName) {
					checkC = nil
					_ = run.child.Stop()
				}
			}
		case <-pollC:
			s.reviewNetwork(s.watchCtx)
		case _, ok := <-netEvents:
			if !ok {
				// Источник событий ОС закрыл канал (API недоступен) —
				// переходим на резервный опрос, без spin на закрытом канале.
				netEvents = nil
				continue
			}
			armDebounce(time.Until(coalescer.notify(time.Now())))
		case <-debC:
			now := time.Now()
			if !coalescer.due(now) {
				armDebounce(time.Until(coalescer.deadline()))
				continue
			}
			coalescer.reset()
			if deb != nil {
				deb.Stop()
			}
			debC = nil
			s.reviewNetwork(s.watchCtx)
		case <-pathC:
			if run == nil || run.path == nil {
				continue
			}
			started := time.Now()
			// Контекст поколения с предельным временем на проверку (M01):
			// зависшая проба ограничена бюджетом, Stop отменяет контекст.
			ctx, cancel := context.WithTimeout(s.watchCtx, pathProbeBudget)
			state := run.path.tick(ctx, time.Now())
			// Перепроверка suspect: подтверждение отказа пути отдельным наблюдением.
			if suspect && state == "suspect" {
				state = run.path.recheck(ctx, time.Now())
			}
			cancel()
			suspect = state == "suspect"
			pathT.Reset(run.path.nextDelay(state, time.Since(started)))
			s.mu.Lock()
			if s.watchCtx.Err() != nil || s.run != run {
				s.mu.Unlock()
				continue
			}
			s.state.ProbeCycles++
			s.state.LastCycle = time.Since(started)
			observe(state, s.state.LastCycle)
			s.state.Path = state
			s.state.PathMeasuredAt = time.Now()
			s.state.Reason = ""
			if state == "unavailable" {
				s.state.Reason = "путь не подтверждён перепроверкой"
			} else if state == "suspect" {
				s.state.Reason = "путь под вопросом: одна цель недоступна или данные не подтверждены"
			}
			s.mu.Unlock()
		}
	}
}

// sampleNetKey читает ключ сети с ограничением времени (снимок на Windows
// запускает PowerShell — не дольше 8 с).
func (s *externalSession) sampleNetKey(ctx context.Context) string {
	if s.netKey == nil || ctx.Err() != nil {
		return ""
	}
	cctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	return s.netKey(cctx)
}

// reviewNetwork — один пересмотр сети: ключ изменился → восстановление.
// Пустой ключ (детектор ничего не сообщил) инициализирует наблюдение, но
// не считается сменой.
func (s *externalSession) reviewNetwork(ctx context.Context) {
	if s.netKey == nil || ctx.Err() != nil {
		return
	}
	key := s.sampleNetKey(ctx)
	if ctx.Err() != nil || key == "" {
		return
	}
	s.mu.Lock()
	prev := s.lastNetKey
	s.lastNetKey = key
	s.mu.Unlock()
	if prev == "" || prev == key {
		return
	}
	s.recoverNetwork(ctx)
}

// onWake — пробуждение после сна (§5): подтверждение пути сбрасывается
// (Running=false до новой проверки). Если путь подтверждён заново — сессия
// возвращается в Running без пересборки; если нет — пересборка с backoff.
func (s *externalSession) onWake(ctx context.Context) {
	run := s.currentRun()
	if run == nil || ctx.Err() != nil {
		return
	}
	s.mu.Lock()
	s.state.Running = false
	s.state.Path = "unknown"
	s.state.PathMeasuredAt = time.Time{}
	s.state.Reason = "пробуждение: путь не подтверждён"
	s.mu.Unlock()
	pctx, cancel := context.WithTimeout(ctx, pathProbeBudget)
	state := run.path.tick(pctx, s.nowTime())
	if state == "suspect" {
		state = run.path.recheck(pctx, s.nowTime())
	}
	cancel()
	if ctx.Err() != nil {
		return
	}
	if state == "verified" && s.currentRun() == run {
		s.mu.Lock()
		if s.run == run {
			s.state.Running = true
			s.state.Path = "verified"
			s.state.PathMeasuredAt = time.Now()
			s.state.Reason = ""
		}
		s.mu.Unlock()
		return
	}
	// Ключ сети после сна мог измениться: фиксируем его, чтобы следующий
	// пересмотр не запустил вторую пересборку.
	if key := s.sampleNetKey(ctx); key != "" {
		s.mu.Lock()
		s.lastNetKey = key
		s.mu.Unlock()
	}
	s.recoverNetwork(ctx)
}

// recoverNetwork — смена сети (§5): поколение сети увеличивается, старый
// run останавливается (пробы отменены, TUN снят, adaptive Retire), Running
// сбрасывается до подтверждения нового пути. Пересборка повторяется с
// ограниченным backoff; после исчерпания попыток сессия остаётся
// unavailable до следующей смены сети (никакого бесконечного цикла).
func (s *externalSession) recoverNetwork(ctx context.Context) {
	s.netGen.Add(1)
	s.mu.Lock()
	old := s.run
	s.run = nil
	s.state.Running = false
	s.state.Path = "unknown"
	s.state.PathMeasuredAt = time.Time{}
	s.state.Reason = "смена сети: путь не подтверждён"
	s.state.PID = 0
	s.state.EngineVersion = ""
	s.state.UDPAdapterPort = 0
	s.state.UDPTransport = ""
	s.state.MainOutboundDirect = false
	s.state.MainOutboundKnown = true
	s.state.OutboundDirect = nil
	s.state.NativePolicyRules = nil
	s.mu.Unlock()
	if old != nil {
		if err := old.stopResources(); err != nil {
			s.mu.Lock()
			s.cleanupErr = errors.Join(s.cleanupErr, err)
			s.mu.Unlock()
		}
	}
	if s.rebuild == nil {
		s.mu.Lock()
		s.state.Path = "unavailable"
		s.state.Reason = "смена сети: пересборка недоступна"
		s.state.PathMeasuredAt = time.Now()
		s.mu.Unlock()
		return
	}
	delays := s.retryDelays
	if delays == nil {
		delays = defaultNetRetryDelays
	}
	attempts := len(delays) + 1
	var lastErr error
	for attempt := 0; attempt < attempts; attempt++ {
		if ctx.Err() != nil {
			return
		}
		run, err := s.rebuild(ctx)
		if err == nil && run != nil {
			s.installRun(run)
			return
		}
		if err == nil {
			err = errors.New("пустой результат пересборки")
		}
		lastErr = err
		if ctx.Err() != nil {
			return
		}
		if attempt < len(delays) {
			if !s.waitRetry(ctx, delays[attempt]) {
				return
			}
		}
	}
	if lastErr == nil {
		lastErr = errors.New("неизвестная ошибка")
	}
	s.mu.Lock()
	s.state.Running = false
	s.state.Path = "unavailable"
	s.state.Reason = "восстановление после смены сети исчерпало попытки: " + lastErr.Error()
	s.state.PathMeasuredAt = time.Now()
	s.mu.Unlock()
}

func (s *externalSession) installRun(run *externalRun) {
	s.mu.Lock()
	s.run = run
	s.state.PID = run.pid()
	s.state.ListenAddr = run.addr
	s.state.Engine = run.engine
	s.state.EngineVersion = run.engineVersion
	s.state.UDPAdapterPort = run.adapterPort
	s.state.UDPTransport = run.udpTransport
	s.state.TUN = run.tun
	s.state.MainOutboundDirect = run.mainOutboundDirect
	s.state.MainOutboundKnown = true
	s.state.OutboundDirect = run.outboundDirect
	s.state.NativePolicyRules = run.nativePolicyRules
	s.state.Running = true
	s.state.Path = "verified"
	s.state.PathMeasuredAt = time.Now()
	s.state.Reason = ""
	s.mu.Unlock()
}

func (s *externalSession) waitRetry(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	if s.sleep != nil {
		return s.sleep(ctx, d)
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

func (s *externalSession) stop(ctx context.Context) error {
	// Stop отменяет контекст наблюдения немедленно: пробы, ожидание backoff и
	// пересборка прерываются, процесс (если есть) гасится, TUN снимается.
	if s.watchCancel != nil {
		s.watchCancel()
	}
	if run := s.currentRun(); run != nil && run.child != nil {
		_ = run.child.Stop()
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-s.finished:
		s.mu.Lock()
		err := s.cleanupErr
		s.mu.Unlock()
		return err
	}
}

func (spec *externalLaunchSpec) listenProxy() (net.Listener, error) {
	preferred := 0
	if spec.capture == "existing_proxy" && spec.routing != nil {
		preferred = spec.routing.PreferredProxyPort
	}
	ln, err := net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", preferred))
	if err != nil && preferred != 0 {
		ln, err = net.Listen("tcp4", "127.0.0.1:0")
	}
	return ln, err
}
