package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/Blazeeers/bypass-manager/internal/kernel/stats"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/buildinfo"
	"github.com/Blazeeers/bypass-manager/internal/component/pathquality"
	"github.com/Blazeeers/bypass-manager/internal/daemon"
	"github.com/Blazeeers/bypass-manager/internal/engine"
	"github.com/Blazeeers/bypass-manager/internal/guardipc"
)

// processExecutor — реализация жизненного цикла исполнительного процесса
// сеанса (QR07): запускает доверенный бинарник комплекта с фиксированной
// ролью engine (путь — сам бинарник, не из запроса), подтверждает Ready
// кадром с проверкой версии, останавливает ждя выхода процесса.
type processExecutor struct {
	guardEnabled  bool
	statsEnabled  bool
	statsKey      string
	lastStatsMS   int64
	requireGuard  bool
	advisor       advice
	components    string
	registry      string
	managed       bool
	noMonitor     bool
	cancelMonitor context.CancelFunc
	external      *externalSession
	mu            sync.Mutex
	cmd           *exec.Cmd
	done          chan struct{}
	status        daemon.ExecutorStatus
}

func newProcessExecutor() *processExecutor {
	return &processExecutor{}
}

// Start запускает исполнителя и ждёт Ready в пределах контекста. Два
// активных поколения не допускаются: прежний процесс должен быть остановлен
// вызывающей стороной (stop/restart демона).
func (e *processExecutor) Start(ctx context.Context, cand daemon.ExecutorCandidate) (daemon.ExecutorStatus, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.external != nil {
		select {
		case <-e.external.finished:
			if e.external.cleanupErr != nil {
				return e.external.health(), e.external.cleanupErr
			}
			e.external = nil
		default:
			return e.external.health(), errors.New("предыдущий внешний сеанс ещё активен")
		}
	}
	if e.cmd != nil {
		return e.status, errors.New("исполнитель уже запущен")
	}
	sampleRef := daemon.ExecutorCandidate{NodeID: cand.NodeID, CatalogRevision: cand.CatalogRevision}
	capture := cand.CaptureMode
	if capture == "" {
		capture = "existing_proxy"
		if cand.FullTunnel {
			capture = "tun_full"
		}
	}
	if cand.FullTunnel && capture != "tun_full" || capture == "tun_full" && cand.Adaptive != nil {
		return e.status, errors.New("capture mode conflict: strict full tunnel cannot carry adaptive split entry")
	}
	if capture == "tun_split" && cand.FullTunnel {
		return e.status, errors.New("capture mode conflict: split requested as full tunnel")
	}
	if alias, ok := strings.CutPrefix(cand.UpstreamAddr, "external:"); ok {
		ext, err := startExternal(ctx, e.components, e.registry, alias, cand.Generation, e.managed, e.noMonitor, cand.Routing, capture, func(state string, cost time.Duration) { e.advisor.observe(sampleRef, state, cost, time.Now()) }, cand.AdaptiveFactory, cand.Adaptive)
		if err != nil {
			stage := ExecutorStartStageCode(err)
			log.Printf("executor: startExternal failed: stage=%s err=%v", stage, err)
			// Безопасный код стадии для daemon (Data ошибки/журнал/событие);
			// capability_missing не подменяем и не оборачиваем.
			if stage != daemon.ExecutorStageCapabilityMissing {
				err = &daemon.ExecutorStartError{Code: stage, Err: err}
			}
			return daemon.ExecutorStatus{}, err
		}
		e.external = ext
		return ext.health(), nil
	}
	bin, err := os.Executable()
	if err != nil {
		return e.status, fmt.Errorf("доверенный бинарник: %w", err)
	}
	args := []string{"engine",
		"-listen", cand.ListenAddr,
		"-config-stdin",
		"-gen", strconv.FormatInt(cand.Generation, 10),
	}
	if cand.OwnedFile != "" {
		args = append(args, "-owned-file", cand.OwnedFile)
	}
	cmd := exec.Command(bin, args...)
	e.statsKey = ""
	e.lastStatsMS = 0
	if e.statsEnabled {
		var secret [32]byte
		if _, err := rand.Read(secret[:]); err != nil {
			return e.status, err
		}
		e.statsKey = hex.EncodeToString(secret[:])
	}
	input, err := json.Marshal(engineInput{Token: cand.Token, Upstream: cand.UpstreamAddr, StatsKey: e.statsKey})
	if err != nil || len(input) > 8192 {
		return e.status, errors.New("invalid engine input")
	}
	cmd.Stdin = bytes.NewReader(input)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return e.status, err
	}
	cmd.Stderr = io.Discard
	if err := cmd.Start(); err != nil {
		return e.status, fmt.Errorf("запуск исполнителя: %w", err)
	}
	done := make(chan struct{})
	e.cmd = cmd
	e.done = done
	monitorCtx, cancelMonitor := context.WithCancel(context.Background())
	e.cancelMonitor = cancelMonitor
	go func() {
		err := cmd.Wait()
		cancelMonitor()
		// close(done) до блокировки за mutex: Start ждёт выхода процесса
		// и не должен упираться в собственный захват.
		close(done)
		e.mu.Lock()
		if e.cmd == cmd {
			e.cmd = nil
			e.status = daemon.ExecutorStatus{Reason: "процесс исполнителя завершился"}
			if err != nil {
				e.status.Reason = "процесс исполнителя завершился с ошибкой"
			}
		}
		e.mu.Unlock()
	}()
	ready, rerr := readReadyFrame(ctx, stdout)
	if rerr == nil && (ready.Version != buildinfo.Version() || ready.Gen != cand.Generation) {
		rerr = errors.New("не совпала версия или поколение исполнителя")
	}
	if rerr == nil {
		rerr = probePath(ctx, ready.Listen)
	}
	if rerr != nil {
		cmd.Process.Kill()
		<-done
		// Start already holds e.mu. Wait closes done before acquiring it.
		e.cmd = nil
		e.status = daemon.ExecutorStatus{Reason: "контрольный HTTP-путь не подтверждён", Path: "unavailable"}
		if cand.OwnedFile != "" {
			_ = os.Remove(cand.OwnedFile)
		}
		return e.status, rerr
	}
	e.status = daemon.ExecutorStatus{
		Running: true, Path: "verified", PathMeasuredAt: time.Now(), Generation: cand.Generation, ListenAddr: ready.Listen,
		PID: cmd.Process.Pid,
	}
	if !e.noMonitor {
		go e.monitorPath(monitorCtx, cmd, done, ready.Listen, sampleRef)
	}
	return e.status, nil
}

// probePath uses the same local forwarding process as the client. A redirect
// must never let a probe leave the selected path.
func probePath(ctx context.Context, addr string) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, "http://"+addr+"/probe", nil)
	if err != nil {
		return err
	}
	tr := &http.Transport{DisableKeepAlives: true}
	resp, err := tr.RoundTrip(req)
	if err != nil {
		return errors.New("контрольный запрос не выполнен")
	}
	resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("контрольный запрос: HTTP %d", resp.StatusCode)
	}
	return nil
}

func (e *processExecutor) monitorPath(parent context.Context, cmd *exec.Cmd, done <-chan struct{}, addr string, cand daemon.ExecutorCandidate) {
	// Единая оценка пути (pathquality): внутреннему наблюдателю доступна одна
	// локальная цель (адрес пересылки) — одиночный режим. Поток данных не
	// ожидается — простой допустим.
	mon := newPathMonitor(
		func(ctx context.Context) error { return probePath(ctx, addr) },
		nil,
		func(context.Context) pathquality.DataState { return pathquality.DataNoDemand },
		pathquality.CurrentObserver,
	)
	ticker := time.NewTicker(mon.interval)
	defer ticker.Stop()
	suspect := false
	for {
		select {
		case <-done:
			return
		case <-ticker.C:
			// Контекст с предельным временем на проверку (M01): зависшая
			// проба ограничена бюджетом наблюдателя.
			started := time.Now()
			ctx, cancel := context.WithTimeout(parent, pathProbeBudget)
			state := mon.tick(ctx, time.Now())
			if suspect && state == "suspect" {
				state = mon.recheck(ctx, time.Now())
			}
			cancel()
			suspect = state == "suspect"
			e.mu.Lock()
			if e.cmd != cmd {
				e.mu.Unlock()
				return
			}
			if parent.Err() != nil {
				e.mu.Unlock()
				return
			}
			e.status.ProbeCycles++
			e.status.LastCycle = time.Since(started)
			e.advisor.observe(cand, state, e.status.LastCycle, time.Now())
			e.status.Path = state
			e.status.PathMeasuredAt = time.Now()
			e.status.Reason = ""
			if state == "unavailable" {
				e.status.Reason = "путь не подтверждён перепроверкой"
			} else if state == "suspect" {
				e.status.Reason = "путь под вопросом: цель недоступна или данные не подтверждены"
			}
			e.mu.Unlock()
		}
	}
}

// Stop ждёт выхода собственного процесса исполнителя в пределах контекста.
func (e *processExecutor) Stop(ctx context.Context) (daemon.ExecutorStatus, error) {
	e.mu.Lock()
	if ext := e.external; ext != nil {
		e.mu.Unlock()
		err := ext.stop(ctx)
		if err != nil {
			log.Printf("external stop failed: %v", err)
		}
		e.mu.Lock()
		if err == nil && e.external == ext {
			e.external = nil
			e.status = daemon.ExecutorStatus{}
		}
		e.mu.Unlock()
		return ext.health(), err
	}
	cmd := e.cmd
	done := e.done
	if e.cancelMonitor != nil {
		e.cancelMonitor()
	}
	e.mu.Unlock()
	if cmd == nil {
		e.mu.Lock()
		st := e.status
		e.mu.Unlock()
		return st, nil
	}
	if cmd.Process != nil {
		cmd.Process.Kill()
	}
	select {
	case <-done:
	case <-ctx.Done():
		return daemon.ExecutorStatus{Running: true, Reason: "процесс исполнителя не вышел в срок"}, ctx.Err()
	}
	e.mu.Lock()
	if e.cmd == cmd {
		e.cmd = nil
		e.status = daemon.ExecutorStatus{}
	}
	st := e.status
	e.mu.Unlock()
	return st, nil
}

// Status — текущее наблюдаемое состояние исполнителя.
func (e *processExecutor) Status() daemon.ExecutorStatus {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.external != nil {
		return e.external.health()
	}
	return e.status
}

// liveChild — R06: pid — наш неотобранный дочерний процесс (владение
// доказано дескриптором; переиспользование PID невозможно, пока дочерний
// процесс необран). Используется reaper'ом для сверки после аварии.
func (e *processExecutor) liveChild(pid int) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.cmd != nil && e.cmd.Process != nil && e.cmd.Process.Pid == pid
}

// readReadyFrame читает кадр готовности исполнителя из stdout в пределах
// контекста; проверяет тип, версию протокола и поколение.
func readReadyFrame(ctx context.Context, r io.Reader) (engine.Ready, error) {
	type result struct {
		ready engine.Ready
		err   error
	}
	ch := make(chan result, 1)
	go func() {
		sc := bufio.NewScanner(r)
		if !sc.Scan() {
			ch <- result{err: errors.New("нет кадра готовности исполнителя")}
			return
		}
		var ready engine.Ready
		if err := json.Unmarshal(sc.Bytes(), &ready); err != nil {
			ch <- result{err: fmt.Errorf("кадр готовности: %w", err)}
			return
		}
		if ready.Type != engine.TypeReady || ready.V != engine.ProtocolVersion {
			ch <- result{err: fmt.Errorf("кадр готовности: тип %q версия %d", ready.Type, ready.V)}
			return
		}
		ch <- result{ready: ready}
	}()
	select {
	case res := <-ch:
		return res.ready, res.err
	case <-ctx.Done():
		return engine.Ready{}, ctx.Err()
	}
}

func (e *processExecutor) GuardEnabled() bool { return e.guardEnabled }
func (e *processExecutor) GuardCall(q guardipc.Request) (guardipc.Report, error) {
	return guardipc.Call(q)
}

func (e *processExecutor) RequireNamespaceGuard() bool { return e.requireGuard }

func (e *processExecutor) EngineStatsEnabled() bool { return e.statsEnabled }
func (e *processExecutor) ReadStats() (stats.Measurement, bool) {
	e.mu.Lock()
	key, st, ext := e.statsKey, e.status, e.external
	e.mu.Unlock()
	if ext != nil || !st.Running || key == "" || !strings.HasPrefix(st.ListenAddr, "127.0.0.1:") {
		return stats.Measurement{}, false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 750*time.Millisecond)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", "http://"+st.ListenAddr+engine.MetricsPath, nil)
	if err != nil {
		return stats.Measurement{}, false
	}
	req.Header.Set(engine.MetricsHeader, key)
	tr := &http.Transport{DisableKeepAlives: true, MaxResponseHeaderBytes: 4096}
	resp, err := tr.RoundTrip(req)
	if err != nil {
		return stats.Measurement{}, false
	}
	defer resp.Body.Close()
	var sample engine.Traffic
	if resp.StatusCode != 200 || json.NewDecoder(io.LimitReader(resp.Body, 512)).Decode(&sample) != nil || sample.Generation != st.Generation {
		return stats.Measurement{}, false
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.external != nil || e.statsKey != key || !e.status.Running {
		return stats.Measurement{}, false
	}
	now := time.Now().UnixMilli()
	dur := now - e.lastStatsMS
	if e.lastStatsMS == 0 {
		dur = 0
	}
	e.lastStatsMS = now
	return stats.Measurement{Source: "http_body", Scope: stats.ScopeProcess, Generation: int(st.Generation), RX: sample.RX, TX: sample.TX, TimeMS: now, Seq: now, DurationMS: dur}, true
}
