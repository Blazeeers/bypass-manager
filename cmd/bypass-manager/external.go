package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"runtime"
	"sync"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/component"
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

type externalSession struct {
	split      *splitPlan
	bridgeName string
	child      *component.Child
	node       component.Node
	release    func() error
	mu         sync.Mutex
	state      daemon.ExecutorStatus
	finished   chan struct{}
	cleanupErr error
	// path — единая оценка пути наблюдателя (pathquality): две цели и
	// критерий данных; состояние пути отдельно от сеанса и процесса.
	path *pathMonitor
	// watchCtx/watchCancel — контекст поколения наблюдателя (M01): Stop
	// отменяет его немедленно, пробы прерываются вместе с наблюдателем.
	watchCtx    context.Context
	watchCancel context.CancelFunc
}

// pathProbeBudget — предельное время одной проверки наблюдателя (пробы и
// критерий данных): зависшая проба не блокирует наблюдателя дольше бюджета.
const pathProbeBudget = 10 * time.Second

func (s *externalSession) health() daemon.ExecutorStatus {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.state
	if !s.child.Alive() {
		st.Running = false
		st.Path = "unavailable"
		st.Reason = "внешний компонент завершился"
	}
	return st
}

func startExternal(ctx context.Context, dir, registry, alias string, gen int64, managed, noMonitor bool, routing *config.Input, capture string, observe func(string, time.Duration), adaptive ...*daemon.AdaptiveSession) (*externalSession, error) {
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
	fullTunnel := capture == "tun_full"
	split := capture == "tun_split"
	node, err := component.Load(dir, alias)
	if err != nil {
		return nil, err
	}
	if split && node.TUN {
		return nil, errors.New("tun_split incompatible: node brings its own TUN")
	}
	var lease func()
	if registry != "" {
		lease, err = modulestore.New(registry).Lease(node.Engine)
		if err != nil {
			return nil, err
		}
		defer func() {
			if lease != nil {
				lease()
			}
		}()
	}
	binDir, err := engineDir(dir, registry, node.Engine, managed)
	if err != nil {
		return nil, err
	}
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	port := ln.Addr().(*net.TCPAddr).Port
	addr := ln.Addr().String()
	ln.Close()
	cfg, err := engineConfigFromDir(dir, node, alias, port, routing)
	if err != nil {
		return nil, err
	}
	if routing != nil && node.Engine == "xray" && !node.TUN {
		if err := prepareXrayRuntime(cfg.(map[string]any), binDir, node, port); err != nil {
			return nil, err
		}
	}
	var cleanup func()
	var live bool
	if len(adaptive) > 0 && adaptive[0] != nil {
		if fullTunnel || node.TUN {
			return nil, errors.New("adaptive routing unavailable for TUN")
		}
		cleanup, err = installAdaptive(cfg.(map[string]any), node.Engine, port, adaptive[0], dir, alias)
		if err != nil {
			return nil, err
		}
		defer func() {
			if !live {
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
			return nil, errors.New("invalid full tunnel policy")
		}
		if e := pinFullExits(policy, node.Engine, iface); e != nil {
			return nil, e
		}
		fullIface = iface
	}
	if split {
		if routing == nil || !routing.TunSplit {
			return nil, errors.New("missing tun_split routing policy")
		}
		iface, e := splitInterface(ctx)
		if e != nil {
			return nil, e
		}
		policy, ok := cfg.(map[string]any)
		if !ok {
			return nil, errors.New("invalid split policy")
		}
		if e := pinSplitExits(policy, node.Engine, iface); e != nil {
			return nil, e
		}
		plan = &splitPlan{name: "bypass-tun-" + relayPassword()[:4], iface: iface, dir: dir, registry: registry, managed: managed, leased: node.Engine == "sing-box"}
	}
	child, err := component.Start(binDir, node.Engine, cfg)
	if err != nil {
		return nil, err
	}
	s := &externalSession{split: plan, child: child, node: node, finished: make(chan struct{}), state: daemon.ExecutorStatus{Generation: gen, ListenAddr: addr, PID: child.PID(), Engine: node.Engine}}
	// Wait for the process to accept SOCKS connections, then verify the route.
	if err := s.waitPath(ctx, addr); err != nil {
		_ = child.Stop()
		return nil, err
	}
	if fullTunnel {
		// Полный туннель (P1.4): TUN ловит весь трафик кроме exclude;
		// финальный outbound — SOCKS на port. Linux-адаптер игнорирует
		// переданный exclude и использует собственный минимальный список.
		s.release, s.bridgeName, err = openFullTunnelWith(ctx, dir, registry, managed, node.Engine == "sing-box", fullIface, port, tunExclude(node))
		if err == nil {
			err = s.waitPath(ctx, "")
		}
		if err != nil {
			if s.release != nil {
				err = errors.Join(err, s.release())
			}
			return nil, errors.Join(err, child.Stop())
		}
		s.state.TUN = true
	} else if split {
		// Split capture sends new TUN flows into the common policy entry and
		// only allows exits permitted by the rule. Opening it is delegated to
		// the platform adapter, which refuses with capability_missing when it
		// cannot guarantee a loop-free direct exit.
		s.release, err = openSplitTunnel(ctx, port, plan)
		if err == nil {
			err = s.waitPath(ctx, "")
		}
		if err != nil {
			if s.release != nil {
				err = errors.Join(err, s.release())
			}
			return nil, errors.Join(err, child.Stop())
		}
		s.state.TUN = true
	} else if node.TUN {
		s.release, err = openTunnel(node.Target(), port, node.Routes)
		if err == nil {
			err = s.waitPath(ctx, "")
		}
		if err != nil {
			if s.release != nil {
				err = errors.Join(err, s.release())
			}
			return nil, errors.Join(err, child.Stop())
		}
		s.state.TUN = true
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
	s.path = newPathMonitor(
		func(ctx context.Context) error { return node.ProbePath(ctx, addr) },
		secondProbe,
		dataCrit,
		pathquality.CurrentObserver,
	)
	s.state.Running = true
	s.state.Path = "verified"
	s.state.PathMeasuredAt = time.Now()
	s.watchCtx, s.watchCancel = context.WithCancel(context.Background())
	if cleanup != nil {
		live = true
		adaptive[0].Ready()
	}
	releaseLease := lease
	lease = nil
	go func() {
		defer close(s.finished)
		if cleanup != nil {
			defer cleanup()
		}
		if releaseLease != nil {
			defer releaseLease()
		}
		s.watch(noMonitor, observe)
	}()
	return s, nil
}

func (s *externalSession) waitPath(ctx context.Context, addr string) error {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	for {
		if !s.child.Alive() {
			return errors.New("внешний компонент завершился до проверки пути")
		}
		if err := s.node.ProbePath(ctx, addr); err == nil && s.child.Alive() {
			return nil
		}
		select {
		case <-s.child.Done:
			return errors.New("внешний компонент завершился")
		case <-ctx.Done():
			return errors.New("проверка сетевого пути не прошла")
		case <-time.After(150 * time.Millisecond):
		}
	}
}

func (s *externalSession) watch(disabled bool, observe func(string, time.Duration)) {
	var ticks <-chan time.Time
	if !disabled {
		t := time.NewTicker(s.path.interval)
		ticks = t.C
		defer t.Stop()
	}
	var check <-chan time.Time
	if s.split != nil || s.bridgeName != "" {
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		check = ticker.C
	}
	suspect := false
	for {
		select {
		case <-s.child.Done:
			if s.release != nil {
				s.cleanupErr = s.release()
			}
			s.mu.Lock()
			s.state = daemon.ExecutorStatus{Reason: "внешний процесс завершился", Path: "unavailable", Engine: s.node.Engine}
			s.mu.Unlock()
			return
		case <-check:
			if s.split != nil {
				iface, err := net.InterfaceByName(s.split.iface)
				if err != nil || iface.Flags&net.FlagUp == 0 || !splitReady(s.split.name) {
					check = nil
					_ = s.child.Stop()
				}
			} else if !fullTunnelReady(s.bridgeName) {
				check = nil
				_ = s.child.Stop()
			}
		case <-ticks:
			started := time.Now()
			// Контекст поколения с предельным временем на проверку (M01):
			// зависшая проба ограничена бюджетом, Stop отменяет контекст.
			ctx, cancel := context.WithTimeout(s.watchCtx, pathProbeBudget)
			state := s.path.tick(ctx, time.Now())
			// Перепроверка suspect: подтверждение отказа пути отдельным наблюдением.
			if suspect && state == "suspect" {
				state = s.path.recheck(ctx, time.Now())
			}
			cancel()
			suspect = state == "suspect"
			s.mu.Lock()
			if s.watchCtx.Err() != nil {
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

func (s *externalSession) stop(ctx context.Context) error {
	// Stop отменяет контекст наблюдения немедленно: пробы прерываются,
	// тела ответов закрываются отменой запроса, таймер тикера — defer'ом.
	s.watchCancel()
	if err := s.child.Stop(); err != nil {
		return err
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-s.finished:
		return s.cleanupErr
	}
}
