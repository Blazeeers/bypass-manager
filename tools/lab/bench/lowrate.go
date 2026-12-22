//go:build lab

package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/component/flowproxy"
	"github.com/Blazeeers/bypass-manager/internal/daemon"
	"github.com/Blazeeers/bypass-manager/internal/domain/automation"
	"github.com/Blazeeers/bypass-manager/internal/domain/quality"
	"github.com/Blazeeers/bypass-manager/internal/kernel"
	"github.com/Blazeeers/bypass-manager/internal/probe/udpresponder"
)

// Вариант E, сценарий lowrate — локальный loopback-стенд §4 «низкая скорость
// при хорошем ping»:
//   - выход A (прямой путь) — малый RTT, серверный лимитер echo 1 МиБ/с,
//     затем 1024 Б/с (лимитер на сервере, монотонные часы time.Now/Since),
//     затем восстановление 1 МиБ/с;
//   - выход B (proxy) — RTT выше на задержку CONNECT +60 мс, скорость
//     нормальная;
//   - UDP — управляемые нумерованные последовательности udpresponder с
//     известными номерами (потери seq%5==0, jitter-задержки чёт/нечет).
// Стартовые настройки: quality.StarterClassifierConfig() (окна 5 с, 3 плохих
// окна, минимум 30 с между переключениями, 3 хороших окна восстановления).

const (
	eRate1Bps       = 1 << 20 // нормальная начальная скорость выхода A
	eRate2Bps       = 1024    // ограничение сервера, Б/с
	eDelayBMs       = 60      // добавка RTT выхода B (задержка CONNECT на сервере)
	eBaselineMs     = 36_000  // 7 полных окон 5 с нормальной скорости A
	eThrottleMs     = 40_000  // сколько A ограничен до 1024 Б/с, затем восстановление
	eAttemptMs      = 3_000
	eAttemptChunk   = 512
	eAttemptNormal  = 256 << 10 // порог «нормальной» скорости попытки, Б/с
	eSlowedMax      = 16 << 10  // порог «ограниченной» скорости попытки, Б/с
	eIdleMs         = 12_000
	eSmallRateBps   = 2048
	eSmallMs        = 32_000
	eSmallChunk     = 512
	eAutoTailMs     = 20_000
	eManualRestMs   = 16_000
	eUDPLossEvery   = 5
	eUDPDelayEvenMs = 20

	eReasonQualityDegraded = "quality_degraded"
)

// ---------- типы результата E ----------

type ETimelinePoint struct {
	Phase            string   `json:"phase"`
	AtMs             int64    `json:"atMs"`
	DirectState      string   `json:"directState,omitempty"`
	DirectBps        *float64 `json:"directBps,omitempty"`
	ProxyBps         *float64 `json:"proxyBps,omitempty"`
	DirectRTTMS      *float64 `json:"directRttMs,omitempty"`
	DirectJitterMS   *float64 `json:"directJitterMs,omitempty"`
	DirectLoss       *float64 `json:"directLoss,omitempty"`
	DirectLossSample int      `json:"directLossSample,omitempty"`
	Event            string   `json:"event,omitempty"`
}

type EAttempt struct {
	Phase      string  `json:"phase"`
	Mode       string  `json:"mode"`
	Primary    string  `json:"primary"`
	Reason     string  `json:"reason"`
	BytesRecv  int64   `json:"bytesRecv"`
	Bps        float64 `json:"bps"`
	DurationMs int64   `json:"durationMs"`
}

type EUDPResult struct {
	Exit         string  `json:"exit"`
	Responder    string  `json:"responder"`
	RTTMS        float64 `json:"rttMs"`
	JitterMS     float64 `json:"jitterMs"`
	Loss         float64 `json:"loss"`
	LossSample   int     `json:"lossSample"`
	Received     int     `json:"received"`
	Reordered    int     `json:"reordered"`
	Duplicated   int     `json:"duplicated"`
	RespReceived uint64  `json:"responderReceived"`
	RespDropped  uint64  `json:"responderDropped"`
	RespSent     uint64  `json:"responderSent"`
	RespDelayed  uint64  `json:"responderDelayed"`
}

type EStats struct {
	Settings map[string]any `json:"settings"`
	// Временная шкала авто-прогона: фаза, Б/с, RTT/jitter мс, потери/sample.
	Timeline []ETimelinePoint `json:"timeline"`
	Attempts []EAttempt       `json:"attempts"`
	UDP      []EUDPResult     `json:"udp,omitempty"`
	Checks   []Verdict        `json:"checks"`

	IdleCounters   daemon.LabCounters `json:"idleCounters"`
	IdleDegraded   int                `json:"idleDegraded"`
	IdleKeys       int                `json:"idleKeys"`
	SmallCounters  daemon.LabCounters `json:"smallCounters"`
	SmallDegraded  int                `json:"smallDegraded"`
	SmallState     string             `json:"smallState"`
	SmallDirectBps *float64           `json:"smallDirectBps,omitempty"`

	Counters    daemon.LabCounters `json:"counters"`
	UDPCounters daemon.LabCounters `json:"udpCounters"`
	BudgetLimit int64              `json:"budgetLimit"`
	Decisions   map[string]int     `json:"decisionsByPrimary"`
	Reasons     map[string]int     `json:"decisionsByReason"`
	Events      []map[string]any   `json:"events"`
	Released    bool               `json:"released"`
	ReleaseNote string             `json:"releaseNote,omitempty"`
}

func (e *EStats) addCheck(name, target, measured string, ok bool) {
	e.Checks = append(e.Checks, Verdict{Check: name, Target: target, Measured: measured, Pass: passIf(ok)})
}

func buildEVerdicts(_ string, eResults []Result) []Verdict {
	var out []Verdict
	for _, r := range eResults {
		if r.E == nil {
			out = append(out, Verdict{Check: "вариант E: данные", Target: "есть", Measured: "нет", Pass: "нет"})
			continue
		}
		out = append(out, r.E.Checks...)
	}
	return out
}

func fnum(v *float64) string {
	if v == nil {
		return "—"
	}
	return fmt.Sprintf("%.0f", *v)
}

func lossStr(v *float64, sample int) string {
	if v == nil {
		return "—"
	}
	return fmt.Sprintf("%.3f / %d", *v, sample)
}

func mdMapInt(m map[string]int) string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sortStrings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%s=%d", k, m[k]))
	}
	if len(parts) == 0 {
		return "—"
	}
	return strings.Join(parts, ", ")
}

func sortStrings(s []string) {
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && s[j] < s[j-1]; j-- {
			s[j], s[j-1] = s[j-1], s[j]
		}
	}
}

func eTopDelta(before, after map[string]int) string {
	best, bestN := "", 0
	for k, v := range after {
		if d := v - before[k]; d > bestN {
			best, bestN = k, d
		}
	}
	return best
}

// ---------- управляемый UDP-ответчик (нумерованные последовательности) ----------

type udpRespConfig struct {
	DropEvery   int `json:"dropEvery,omitempty"`
	DelayEvenMs int `json:"delayEvenMs,omitempty"`
	DelayOddMs  int `json:"delayOddMs,omitempty"`
}

type udpRespReady struct {
	Ready bool   `json:"ready"`
	Addr  string `json:"addr"`
	Error string `json:"error,omitempty"`
}

// runUDPRespHelper — отдельный процесс-ответчик udpresponder с политикой
// потерь/задержек по известным номерам seq (стенд §4).
func runUDPRespHelper(b64 string) int {
	var cfg udpRespConfig
	if err := decodeCfg(b64, &cfg); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		b, _ := json.Marshal(udpRespReady{Error: err.Error()})
		fmt.Println(string(b))
		return 1
	}
	var pol udpresponder.Policy
	if cfg.DropEvery > 0 {
		every := uint32(cfg.DropEvery)
		pol.Drop = func(seq uint32) bool { return seq%every == 0 }
	}
	if cfg.DelayEvenMs > 0 || cfg.DelayOddMs > 0 {
		ev := time.Duration(cfg.DelayEvenMs) * time.Millisecond
		od := time.Duration(cfg.DelayOddMs) * time.Millisecond
		pol.Delay = func(seq uint32) time.Duration {
			if seq%2 == 0 {
				return ev
			}
			return od
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	resp := udpresponder.NewResponder(conn, pol)
	done := make(chan struct{})
	go func() { defer close(done); _ = resp.Serve(ctx) }()
	b, _ := json.Marshal(udpRespReady{Ready: true, Addr: conn.LocalAddr().String()})
	fmt.Println(string(b))
	_, _ = io.Copy(io.Discard, os.Stdin)
	cancel()
	_ = conn.Close()
	<-done
	st := resp.Stats()
	out, _ := json.Marshal(map[string]any{"stats": st})
	fmt.Println(string(out))
	return 0
}

type udpRespProc struct {
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	out    *bufio.Reader
	stderr *bytes.Buffer
	addr   string
}

func startUDPRespProc(cfg udpRespConfig) (*udpRespProc, error) {
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	cmd := exec.Command(exe, "udpresp", encodeCfg(cfg))
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	p := &udpRespProc{cmd: cmd, stdin: stdin, stderr: &bytes.Buffer{}}
	cmd.Stderr = p.stderr
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	p.out = bufio.NewReader(stdout)
	lineCh := make(chan string, 1)
	errCh := make(chan error, 1)
	go func() {
		l, rerr := p.out.ReadString('\n')
		if rerr != nil {
			errCh <- rerr
			return
		}
		lineCh <- l
	}()
	select {
	case l := <-lineCh:
		var r udpRespReady
		if jerr := json.Unmarshal([]byte(strings.TrimSpace(l)), &r); jerr != nil || !r.Ready {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
			return nil, fmt.Errorf("udpresp ready: %q (%s)", strings.TrimSpace(l), p.stderr.String())
		}
		p.addr = r.Addr
		return p, nil
	case rerr := <-errCh:
		_ = cmd.Wait()
		return nil, fmt.Errorf("udpresp ready: %v (%s)", rerr, p.stderr.String())
	case <-time.After(10 * time.Second):
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return nil, errors.New("udpresp: таймаут готовности")
	}
}

func (u *udpRespProc) stop() udpresponder.Stats {
	_ = u.stdin.Close()
	lineCh := make(chan string, 1)
	go func() {
		l, rerr := u.out.ReadString('\n')
		if rerr == nil {
			lineCh <- l
		}
	}()
	var st udpresponder.Stats
	select {
	case l := <-lineCh:
		var wrap struct {
			Stats udpresponder.Stats `json:"stats"`
		}
		if err := json.Unmarshal([]byte(strings.TrimSpace(l)), &wrap); err == nil {
			st = wrap.Stats
		}
	case <-time.After(15 * time.Second):
		_ = u.cmd.Process.Kill()
	}
	done := make(chan struct{})
	go func() { _ = u.cmd.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		_ = u.cmd.Process.Kill()
		<-done
	}
	return st
}

// ---------- журнал событий шины ----------

type eEventLog struct {
	mu   sync.Mutex
	list []map[string]any
}

func eStartEventLog(sub *kernel.Subscription) *eEventLog {
	l := &eEventLog{}
	go func() {
		for ev := range sub.Events() {
			m, ok := ev.Data.(map[string]any)
			if !ok {
				continue
			}
			cp := make(map[string]any, len(m)+1)
			for k, v := range m {
				cp[k] = v
			}
			cp["event_type"] = ev.Type
			l.mu.Lock()
			if len(l.list) < 512 {
				l.list = append(l.list, cp)
			}
			l.mu.Unlock()
		}
	}()
	return l
}

func (l *eEventLog) snapshot() []map[string]any {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make([]map[string]any, len(l.list))
	copy(out, l.list)
	return out
}

func (l *eEventLog) count(typ string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := 0
	for _, m := range l.list {
		if t, _ := m["type"].(string); t == typ {
			n++
		}
	}
	return n
}

func (l *eEventLog) first(typ string) map[string]any {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, m := range l.list {
		if t, _ := m["type"].(string); t == typ {
			return m
		}
	}
	return nil
}

// ---------- сессия E ----------

// Optional real transport between the adaptive relay and the controlled
// bottlenecks. Both engines must complete an authenticated echo before use.
func (env *eEnv) attachEngines(e *EStats, exits map[string]flowproxy.UpstreamConfig) error {
	if os.Getenv("BM_LOW_RATE_ENGINES") != "1" {
		return nil
	}
	for _, pair := range []struct{ tag, name string }{{"direct", "xray"}, {"proxy", "sing-box"}} {
		up := exits[pair.tag]
		proc, err := startEngineVia(pair.name, "", env.echoA.ready.TCP[1], up.Addr)
		if err != nil {
			return fmt.Errorf("start %s: %w", pair.name, err)
		}
		env.engines = append(env.engines, proc)
		up.Addr = proc.socksAddr
		exits[pair.tag] = up
		e.Settings["engine_"+pair.tag] = pair.name
	}
	return nil
}

type eEnv struct {
	engines        []*engineProc
	echoA, echoB   *echoProc
	exitA, exitB   *upstreamProc
	srv            *flowproxy.Server
	sess           *daemon.AdaptiveSession
	cleanup        func()
	col            *DCollector
	socksAddr      string
	sub            *kernel.Subscription
	ev             *eEventLog
	alreadyStopped bool
}

func (e *eEnv) close() (released bool, note string) {
	if e.alreadyStopped {
		return true, ""
	}
	e.alreadyStopped = true
	runtime.GC()
	baseG := runtime.NumGoroutine()
	baseFD := processFDs()
	if e.srv != nil {
		_ = e.srv.Close()
	}
	if e.sess != nil {
		e.sess.Retire()
	}
	if e.cleanup != nil {
		e.cleanup()
		e.cleanup = nil
	}
	if e.sess != nil && e.sub != nil {
		e.sess.LabUnsubscribe(e.sub)
		e.sub = nil
	}
	for _, proc := range e.engines {
		proc.stop()
	}
	if e.echoA != nil {
		e.echoA.stop()
		e.echoA = nil
	}
	if e.echoB != nil {
		e.echoB.stop()
		e.echoB = nil
	}
	if e.exitA != nil {
		e.exitA.stop()
		e.exitA = nil
	}
	if e.exitB != nil {
		e.exitB.stop()
		e.exitB = nil
	}
	var activeAfter, udpAfter int64
	var flowsAfter int
	if e.srv != nil {
		activeAfter, udpAfter, flowsAfter = e.srv.Active(), e.srv.ActiveUDP(), len(e.srv.Flows())
	}
	deadline := time.Now().Add(6 * time.Second)
	var gAfter, fdAfter int
	released = false
	for {
		runtime.GC()
		gAfter = runtime.NumGoroutine()
		fdAfter = processFDs()
		released, note = computeReleased(runtime.GOOS, activeAfter, udpAfter, flowsAfter, baseG, gAfter, baseFD, fdAfter)
		if released || !time.Now().Before(deadline) {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	return released, note
}

// eWaitFlowsDrain ждёт закрытия активных потоков relay (до 3 с).
func eWaitFlowsDrain(e *eEnv) {
	if e.srv == nil {
		return
	}
	dl := time.Now().Add(3 * time.Second)
	for time.Now().Before(dl) && (e.srv.Active() > 0 || e.srv.ActiveUDP() > 0 || len(e.srv.Flows()) > 0) {
		time.Sleep(10 * time.Millisecond)
	}
}

func eAutoSettings() (automation.Settings, error) {
	auto := automation.Defaults()
	return auto.ApplyPatch(map[string]any{"overrides": map[string]any{"ask_before_switch": false}})
}

func eManualSettings() (automation.Settings, error) {
	auto := automation.Defaults()
	auto.Preset = automation.PresetManual
	if err := auto.Validate(); err != nil {
		return auto, err
	}
	return auto, nil
}

func eLastWindowBps(tr *quality.Tracker, key quality.Key, now time.Time) *float64 {
	wins := tr.Windows(key, now)
	for i := len(wins) - 1; i >= 0; i-- {
		if wins[i].Valid && wins[i].DemandConfirmed[quality.DirDownload] {
			v := wins[i].Sustained[quality.DirDownload]
			return &v
		}
	}
	if len(wins) > 0 {
		v := wins[len(wins)-1].Sustained[quality.DirDownload]
		return &v
	}
	return nil
}

func eAttempt(rc runConfig, col *DCollector, phase, mode, target, socksAddr string, dur time.Duration) (EAttempt, error) {
	bp, br := col.decisionCounts()
	gc := genConfig{
		Scenario: "throttle", Variant: "E", DurationMs: dur.Milliseconds() + 200,
		Seed: rc.Seed, EchoTCP: []string{target}, SocksAddr: socksAddr, SocksUser: socksUser, SocksPass: socksPass,
		ChunkSize: eAttemptChunk, Window: 16, MaxChunks: 1 << 20,
		Phase1Ms: dur.Milliseconds(), Phase2Ms: 100,
	}
	t0 := time.Now()
	gr, err := runGenProc(gc, dur+30*time.Second)
	elapsed := time.Since(t0)
	ap, ar := col.decisionCounts()
	att := EAttempt{Phase: phase, Mode: mode, BytesRecv: gr.BytesRecv, DurationMs: elapsed.Milliseconds(),
		Primary: eTopDelta(bp, ap), Reason: eTopDelta(br, ar)}
	if elapsed > 0 {
		att.Bps = float64(gr.BytesRecv) / elapsed.Seconds()
	}
	return att, err
}

// ---------- авто-режим: A деградирует → следующая попытка через B → восстановление ----------

func eRunAuto(rc runConfig, logf func(string), e *EStats) error {
	auto, err := eAutoSettings()
	if err != nil {
		return err
	}
	echoCfgPlain := echoConfig{TCPListeners: 2}
	echoA, err := startEchoProc(echoCfgPlain)
	if err != nil {
		return fmt.Errorf("echoA: %w", err)
	}
	echoB, err := startEchoProc(echoCfgPlain)
	if err != nil {
		echoA.stop()
		return fmt.Errorf("echoB: %w", err)
	}
	exitA, err := startUpstreamProc(upstreamConfig{
		User: upUser, Pass: upPass,
		Throttle: true, Recover: true,
		Phase1Ms: eBaselineMs, Phase2Ms: eThrottleMs,
		Rate1Bps: eRate1Bps, Rate2Bps: eRate2Bps,
	})
	if err != nil {
		echoA.stop()
		echoB.stop()
		return fmt.Errorf("exitA: %w", err)
	}
	exitB, err := startUpstreamProc(upstreamConfig{
		User: upUser, Pass: upPass, ConnectDelayMs: eDelayBMs,
		RewriteTCP: map[string]string{echoA.ready.TCP[0]: echoB.ready.TCP[0]},
	})
	if err != nil {
		echoA.stop()
		echoB.stop()
		exitA.stop()
		return fmt.Errorf("exitB: %w", err)
	}
	env := &eEnv{echoA: echoA, echoB: echoB, exitA: exitA, exitB: exitB}
	defer func() {
		if rel, note := env.close(); rel {
			_ = note
		}
	}()
	upstreams := map[string]flowproxy.UpstreamConfig{
		"direct": {Tag: "direct", Addr: exitA.addr, Username: upUser, Password: upPass},
		"proxy":  {Tag: "proxy", Addr: exitB.addr, Username: upUser, Password: upPass},
	}
	if err := env.attachEngines(e, upstreams); err != nil {
		return err
	}
	cfg := quality.StarterClassifierConfig()
	sess, cleanup, err := daemon.NewLabSession(daemon.LabOptions{
		Automation: auto, Reachability: map[string]any{"mode": "profiles", "active_checks": "off", "persist": false},
		AllowLoopback: true, QualityConfig: &cfg,
	})
	if err != nil {
		return err
	}
	env.sess, env.cleanup = sess, cleanup
	dialTCP, dialUDP := dExitDials(upstreams)
	sess.ConfigureExitsWithUDP(nil, dialTCP, dialUDP)
	col := newDCollector(sess, uint64(rc.Seed)^0xE1)
	env.col = col
	srv, socksAddr, err := startDProxy(upstreams, col, sess)
	if err != nil {
		return err
	}
	env.srv, env.socksAddr = srv, socksAddr
	wireSessionFlows(sess, srv)
	sess.Ready()
	sub, err := sess.LabSubscribe(512)
	if err != nil {
		return err
	}
	env.sub = sub
	ev := eStartEventLog(sub)
	env.ev = ev

	target := echoA.ready.TCP[0]
	keyDirect, ok := sess.LabQualityKey(target, "direct", false)
	if !ok {
		return errors.New("нет ключа direct")
	}
	keyProxy, _ := sess.LabQualityKey(target, "proxy", false)
	tr := sess.LabTracker()

	// Длинный непрерывный поток большого объекта через SOCKS; выход A
	// ограничивает сервер (echo-лимитер upstream A).
	longTotalMs := int64(eBaselineMs + eThrottleMs + 120_000 + eAutoTailMs)
	gc := genConfig{
		Scenario: "throttle", Variant: "E", DurationMs: longTotalMs,
		Seed: rc.Seed, EchoTCP: []string{target}, SocksAddr: socksAddr, SocksUser: socksUser, SocksPass: socksPass,
		ChunkSize: 16 * 1024, Window: 16, MaxChunks: 1 << 20,
		Phase1Ms: eBaselineMs, Phase2Ms: longTotalMs - eBaselineMs,
	}
	type genOut struct {
		res genResult
		err error
	}
	genCh := make(chan genOut, 1)
	t0 := time.Now()
	go func() {
		r, gerr := runGenProc(gc, time.Duration(longTotalMs+60_000)*time.Millisecond)
		genCh <- genOut{r, gerr}
	}()
	logf(fmt.Sprintf("  E/auto: поток запущен, A=1МиБ/с до %d мс, затем 1024 Б/с на %d мс, затем восстановление", eBaselineMs, eThrottleMs))

	var tlMu sync.Mutex
	timeline := []ETimelinePoint{}
	sample := func(phase, event string) {
		now := time.Now()
		pt := ETimelinePoint{Phase: phase, AtMs: now.Sub(t0).Milliseconds(), DirectState: sess.LabState(keyDirect), Event: event}
		pt.DirectBps = eLastWindowBps(tr, keyDirect, now)
		pt.ProxyBps = eLastWindowBps(tr, keyProxy, now)
		if obs := tr.Observed(keyDirect); obs.RTTValid || obs.JitterValid || obs.LossValid {
			if obs.RTTValid {
				v := obs.RTTMS
				pt.DirectRTTMS = &v
			}
			if obs.JitterValid {
				v := obs.JitterMS
				pt.DirectJitterMS = &v
			}
			if obs.LossValid {
				v := obs.Loss
				pt.DirectLoss = &v
				pt.DirectLossSample = obs.LossSample
			}
		}
		tlMu.Lock()
		timeline = append(timeline, pt)
		tlMu.Unlock()
	}
	stopTL := make(chan struct{})
	tlDone := make(chan struct{})
	go func() {
		defer close(tlDone)
		tick := time.NewTicker(2 * time.Second)
		defer tick.Stop()
		for {
			select {
			case <-stopTL:
				return
			case <-tick.C:
				el := time.Since(t0)
				phase := "baseline"
				if el >= time.Duration(eBaselineMs)*time.Millisecond {
					phase = "throttle"
				}
				if el >= time.Duration(eBaselineMs+eThrottleMs)*time.Millisecond {
					phase = "recovery"
				}
				sample(phase, "")
			}
		}
	}()

	// Ожидание первого байта: поток реально идёт через A.
	firstDL := time.Now().Add(8 * time.Second)
	for time.Now().Before(firstDL) {
		if bps := eLastWindowBps(tr, keyDirect, time.Now()); bps != nil && *bps > 0 {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}

	// 1) Деградация direct (три плохих окна, подтверждённый спрос).
	degradeDL := time.Now().Add(time.Duration(eBaselineMs+eThrottleMs)*time.Millisecond + 10*time.Second)
	primary, _, reason := sess.Plan(target, false)
	for time.Now().Before(degradeDL) {
		primary, _, reason = sess.Plan(target, false)
		if primary == "proxy" && reason == eReasonQualityDegraded {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	degradedAt := time.Now()
	stateAfter := sess.LabState(keyDirect)
	sample("degraded", "quality.degraded")
	degEv := ev.first("quality.degraded")
	e.addCheck("три плохих окна при подтверждённом спросе → degraded",
		"slow_windows=3, window_goodput_bps≈1024, state=degraded",
		fmt.Sprintf("primary=%s reason=%s state=%s slow_windows=%v window_goodput_bps=%v", primary, reason, stateAfter, mapVal(degEv, "slow_windows"), mapVal(degEv, "window_goodput_bps")),
		primary == "proxy" && reason == eReasonQualityDegraded && stateAfter == "degraded" &&
			mapVal(degEv, "slow_windows") == 3 && mapFloat(degEv, "window_goodput_bps") >= 512 && mapFloat(degEv, "window_goodput_bps") <= 2048)
	if degEv != nil {
		tl, _ := degEv["timeline"].([]map[string]any)
		cands, _ := degEv["candidates"].([]map[string]any)
		cr, _ := degEv["choice_reason"].(string)
		rr, _ := degEv["reject_reason"].(string)
		unit, _ := degEv["goodput_unit"].(string)
		e.addCheck("событие API: шкала, Б/с, причины, кандидаты, timeline",
			"goodput_unit=bytes/s, window_s=5, timeline>0, candidates>0, choice_reason, reject_reason",
			fmt.Sprintf("goodput_unit=%q window_s=%v timeline=%d candidates=%d choice=%q reject=%q", unit, degEv["window_s"], len(tl), len(cands), cr, rr),
			unit == "bytes/s" && mapVal(degEv, "window_s") == 5 && len(tl) > 0 && len(cands) > 0 && cr != "" && rr == "")
	} else {
		e.addCheck("событие API: шкала, Б/с, причины, кандидаты, timeline", "quality.degraded", "событие не найдено", false)
	}

	// 2) Следующая попытка в автоматическом режиме идёт через B.
	att1, aerr := eAttempt(rc, col, "after_degrade", "auto", target, socksAddr, time.Duration(eAttemptMs)*time.Millisecond)
	if aerr != nil {
		logf(fmt.Sprintf("  E/auto: попытка 1: %v", aerr))
	}
	e.Attempts = append(e.Attempts, att1)
	sample("attempt_after_degrade", "attempt")
	e.addCheck("авто: следующая попытка идёт через B",
		"primary=proxy, reason=quality_degraded, скорость ≥ 256 КиБ/с",
		fmt.Sprintf("primary=%s reason=%s bps=%.0f bytes=%d", att1.Primary, att1.Reason, att1.Bps, att1.BytesRecv),
		att1.Primary == "proxy" && att1.Reason == eReasonQualityDegraded && att1.Bps >= eAttemptNormal)

	// 3) Восстановление: hold 120 с + три хороших окна (StarterClassifierConfig).
	recoverDL := degradedAt.Add(120*time.Second + 45*time.Second)
	recovered := false
	for time.Now().Before(recoverDL) {
		p, _, r := sess.Plan(target, false)
		if p == "direct" && r != eReasonQualityDegraded {
			recovered = true
			break
		}
		time.Sleep(250 * time.Millisecond)
	}
	recoveredAfter := time.Since(degradedAt)
	sample("recovered", "quality.recovered")
	recEv := ev.first("quality.recovered")
	e.addCheck("восстановление: hold ≥120 с и три хороших окна → direct",
		"quality.recovered, Plan=direct, задержка ≥120 с",
		fmt.Sprintf("recovered=%v через %.1f с, событие=%v, state=%s", recovered, recoveredAfter.Seconds(), recEv != nil, sess.LabState(keyDirect)),
		recovered && recoveredAfter >= 120*time.Second && recEv != nil)

	// 4) Попытка после восстановления снова идёт через A (direct).
	att2, aerr2 := eAttempt(rc, col, "after_recovery", "auto", target, socksAddr, time.Duration(eAttemptMs)*time.Millisecond)
	if aerr2 != nil {
		logf(fmt.Sprintf("  E/auto: попытка 2: %v", aerr2))
	}
	e.Attempts = append(e.Attempts, att2)
	sample("attempt_after_recovery", "attempt")
	e.addCheck("после восстановления новая попытка идёт через A (direct)",
		"primary=direct, reason≠quality_degraded, скорость ≥ 256 КиБ/с",
		fmt.Sprintf("primary=%s reason=%s bps=%.0f", att2.Primary, att2.Reason, att2.Bps),
		att2.Primary == "direct" && att2.Reason != eReasonQualityDegraded && att2.Bps >= eAttemptNormal)

	// Ждём завершения длинного потока и закрываем стенд.
	var gerr error
	select {
	case out := <-genCh:
		gerr = out.err
		if gerr != nil {
			logf(fmt.Sprintf("  E/auto: длинный поток: %v", gerr))
		}
	case <-time.After(time.Duration(longTotalMs)*time.Millisecond + 70*time.Second):
		gerr = errors.New("длинный генератор не завершился")
	}
	close(stopTL)
	<-tlDone
	eWaitFlowsDrain(env)
	e.Counters = sess.LabCounters()
	e.BudgetLimit = automation.BudgetBytes(auto.Budget)
	e.Decisions, e.Reasons = col.decisionCounts()
	e.Timeline = timeline
	e.Events = ev.snapshot()
	rel, note := env.close()
	e.Released, e.ReleaseNote = rel, note

	// Проверки по временной шкале: нормальная скорость A до лимита и 1024 Б/с в лимите.
	var baseVals, throttleVals []float64
	for _, p := range timeline {
		if p.DirectBps == nil {
			continue
		}
		if p.Phase == "baseline" {
			baseVals = append(baseVals, *p.DirectBps)
		}
		if p.Phase == "throttle" {
			throttleVals = append(throttleVals, *p.DirectBps)
		}
	}
	baseLast := 0.0
	if len(baseVals) > 0 {
		baseLast = baseVals[len(baseVals)-1]
	}
	thrLast := 0.0
	if len(throttleVals) > 0 {
		thrLast = throttleVals[len(throttleVals)-1]
	}
	e.addCheck("выход A до ограничения: нормальная скорость",
		"≥ 64 КиБ/с", fmt.Sprintf("медиана %.0f Б/с, последняя %.0f Б/с (точек %d)", statOf(baseVals).Median, baseLast, len(baseVals)),
		len(baseVals) > 0 && statOf(baseVals).Median >= 64*1024)
	e.addCheck("выход A после серверного ограничения: 1024 Б/с",
		"512..2048 Б/с", fmt.Sprintf("последняя %.0f Б/с (точек %d)", thrLast, len(throttleVals)),
		len(throttleVals) > 0 && thrLast >= 512 && thrLast <= 2048)
	e.addCheck("освобождение ресурсов после Close (авто)",
		"Released=да", fmt.Sprintf("Released=%v %s", rel, note), rel)
	e.addCheck("активные проверки в рамках бюджета (авто, пассивный классификатор)",
		"байты проб ≤ лимита, попыток 0", fmt.Sprintf("limit=%d tcp=%d udp=%d attempts=%d runs=%d", e.BudgetLimit, e.Counters.TCPBytes, e.Counters.UDPBytes, e.Counters.Attempts, e.Counters.QualityRuns),
		e.Counters.TCPBytes+e.Counters.UDPBytes <= e.BudgetLimit && e.Counters.Attempts == 0 && e.Counters.QualityRuns == 0)
	if gerr != nil {
		e.addCheck("длинный генератор завершился штатно", "без ошибки", gerr.Error(), false)
	}
	return nil
}

func mapVal(m map[string]any, key string) any {
	if m == nil {
		return nil
	}
	return m[key]
}

func mapFloat(m map[string]any, key string) float64 {
	if m == nil {
		return 0
	}
	if v, ok := m[key].(float64); ok {
		return v
	}
	return 0
}

// ---------- ручной режим: маршрут A сохраняется, диагностика доступна ----------

func eRunManual(rc runConfig, logf func(string), e *EStats) error {
	auto, err := eManualSettings()
	if err != nil {
		return err
	}
	echoCfgPlain := echoConfig{TCPListeners: 2}
	echoA, err := startEchoProc(echoCfgPlain)
	if err != nil {
		return fmt.Errorf("echoA: %w", err)
	}
	echoB, err := startEchoProc(echoCfgPlain)
	if err != nil {
		echoA.stop()
		return fmt.Errorf("echoB: %w", err)
	}
	exitA, err := startUpstreamProc(upstreamConfig{
		User: upUser, Pass: upPass,
		Throttle: true, Phase1Ms: eBaselineMs, Phase2Ms: eManualRestMs,
		Rate1Bps: eRate1Bps, Rate2Bps: eRate2Bps,
	})
	if err != nil {
		echoA.stop()
		echoB.stop()
		return fmt.Errorf("exitA: %w", err)
	}
	exitB, err := startUpstreamProc(upstreamConfig{
		User: upUser, Pass: upPass, ConnectDelayMs: eDelayBMs,
		RewriteTCP: map[string]string{echoA.ready.TCP[0]: echoB.ready.TCP[0]},
	})
	if err != nil {
		echoA.stop()
		echoB.stop()
		exitA.stop()
		return fmt.Errorf("exitB: %w", err)
	}
	env := &eEnv{echoA: echoA, echoB: echoB, exitA: exitA, exitB: exitB}
	defer env.close()
	upstreams := map[string]flowproxy.UpstreamConfig{
		"direct": {Tag: "direct", Addr: exitA.addr, Username: upUser, Password: upPass},
		"proxy":  {Tag: "proxy", Addr: exitB.addr, Username: upUser, Password: upPass},
	}
	if err := env.attachEngines(e, upstreams); err != nil {
		return err
	}
	cfg := quality.StarterClassifierConfig()
	sess, cleanup, err := daemon.NewLabSession(daemon.LabOptions{
		Automation: auto, Reachability: map[string]any{"mode": "profiles", "active_checks": "off", "persist": false},
		AllowLoopback: true, QualityConfig: &cfg,
	})
	if err != nil {
		return err
	}
	env.sess, env.cleanup = sess, cleanup
	dialTCP, dialUDP := dExitDials(upstreams)
	sess.ConfigureExitsWithUDP(nil, dialTCP, dialUDP)
	col := newDCollector(sess, uint64(rc.Seed)^0xE2)
	env.col = col
	srv, socksAddr, err := startDProxy(upstreams, col, sess)
	if err != nil {
		return err
	}
	env.srv, env.socksAddr = srv, socksAddr
	wireSessionFlows(sess, srv)
	sess.Ready()
	sub, err := sess.LabSubscribe(512)
	if err != nil {
		return err
	}
	env.sub = sub
	ev := eStartEventLog(sub)
	env.ev = ev

	target := echoA.ready.TCP[0]
	keyDirect, ok := sess.LabQualityKey(target, "direct", false)
	if !ok {
		return errors.New("нет ключа direct")
	}
	totalMs := int64(eBaselineMs + eManualRestMs)
	gc := genConfig{
		Scenario: "throttle", Variant: "E", DurationMs: totalMs,
		Seed: rc.Seed, EchoTCP: []string{target}, SocksAddr: socksAddr, SocksUser: socksUser, SocksPass: socksPass,
		ChunkSize: 16 * 1024, Window: 16, MaxChunks: 1 << 20,
		Phase1Ms: eBaselineMs, Phase2Ms: totalMs - eBaselineMs,
	}
	genCh := make(chan error, 1)
	go func() {
		_, gerr := runGenProc(gc, time.Duration(totalMs+60_000)*time.Millisecond)
		genCh <- gerr
	}()
	dl := time.Now().Add(time.Duration(eBaselineMs+eManualRestMs)*time.Millisecond + 12*time.Second)
	for time.Now().Before(dl) && sess.LabState(keyDirect) != "degraded" {
		time.Sleep(200 * time.Millisecond)
	}
	state := sess.LabState(keyDirect)
	att, aerr := eAttempt(rc, col, "manual_degraded", "manual", target, socksAddr, time.Duration(eAttemptMs)*time.Millisecond)
	if aerr != nil {
		logf(fmt.Sprintf("  E/manual: попытка: %v", aerr))
	}
	e.Attempts = append(e.Attempts, att)
	primary, allowed, reason := sess.Plan(target, false)
	degEv := ev.first("quality.degraded")
	actions := ev.count("routing.action_required")
	blocked, _ := degEv["blocked_by"].(string)
	allowedStr := strings.Join(allowed, ",")
	e.addCheck("ручной режим: маршрут A сохраняется",
		"state=degraded, Plan=direct, попытка direct и медленная (~1024 Б/с), без авто-переключения",
		fmt.Sprintf("state=%s Plan=%s [%s] reason=%s попытка primary=%s bps=%.0f blocked_by=%q action_required=%d", state, primary, allowedStr, reason, att.Primary, att.Bps, blocked, actions),
		state == "degraded" && primary == "direct" && att.Primary == "direct" && reason != eReasonQualityDegraded &&
			att.Bps <= eSlowedMax && blocked == "select_path_off" && actions == 0)
	if degEv != nil {
		tl, _ := degEv["timeline"].([]map[string]any)
		cands, _ := degEv["candidates"].([]map[string]any)
		e.addCheck("ручной режим: диагностика доступна (API-событие)",
			"quality.degraded с blocked_by, Б/с, кандидатами, причинами и timeline",
			fmt.Sprintf("blocked_by=%q window_goodput_bps=%v timeline=%d candidates=%d choice_reason=%v reject_reason=%v", blocked, degEv["window_goodput_bps"], len(tl), len(cands), degEv["choice_reason"], degEv["reject_reason"]),
			blocked == "select_path_off" && len(tl) > 0 && len(cands) > 0 && mapFloat(degEv, "window_goodput_bps") <= 2048 && degEv["choice_reason"] != nil && degEv["reject_reason"] == "select_path_off")
	} else {
		e.addCheck("ручной режим: диагностика доступна (API-событие)", "quality.degraded", "событие не найдено", false)
	}
	select {
	case <-genCh:
	case <-time.After(time.Duration(totalMs)*time.Millisecond + 60*time.Second):
	}
	eWaitFlowsDrain(env)
	rel, note := env.close()
	e.addCheck("ручной режим: освобождение ресурсов после Close",
		"Released=да", fmt.Sprintf("Released=%v %s", rel, note), rel)
	return nil
}

// ---------- простой и малый поток: не классифицируются как замедление ----------

func eRunIdleSmall(rc runConfig, logf func(string), e *EStats) error {
	auto, err := eAutoSettings()
	if err != nil {
		return err
	}
	// Приёмник с серверным ограничением 2 КиБ/с: малый поток (чат/голос/
	// телеметрия игры) — ниже минимального уровня класса general (16 КиБ/с).
	echoA, err := startEchoProc(echoConfig{
		TCPListeners: 2, Throttle: true, Phase1Ms: 1 << 40, Phase2Ms: 1,
		Rate1Bps: eSmallRateBps, Rate2Bps: eSmallRateBps,
	})
	if err != nil {
		return fmt.Errorf("echoA: %w", err)
	}
	exitA, err := startUpstreamProc(upstreamConfig{User: upUser, Pass: upPass})
	if err != nil {
		echoA.stop()
		return fmt.Errorf("exitA: %w", err)
	}
	env := &eEnv{echoA: echoA, exitA: exitA}
	defer env.close()
	upstreams := map[string]flowproxy.UpstreamConfig{
		"direct": {Tag: "direct", Addr: exitA.addr, Username: upUser, Password: upPass},
		"proxy":  {Tag: "proxy", Addr: exitA.addr, Username: upUser, Password: upPass},
	}
	cfg := quality.StarterClassifierConfig()
	sess, cleanup, err := daemon.NewLabSession(daemon.LabOptions{
		Automation: auto, Reachability: map[string]any{"mode": "profiles", "active_checks": "off", "persist": false},
		AllowLoopback: true, QualityConfig: &cfg,
	})
	if err != nil {
		return err
	}
	env.sess, env.cleanup = sess, cleanup
	dialTCP, dialUDP := dExitDials(upstreams)
	sess.ConfigureExitsWithUDP(nil, dialTCP, dialUDP)
	col := newDCollector(sess, uint64(rc.Seed)^0xE3)
	env.col = col
	srv, socksAddr, err := startDProxy(upstreams, col, sess)
	if err != nil {
		return err
	}
	env.srv, env.socksAddr = srv, socksAddr
	wireSessionFlows(sess, srv)
	sess.Ready()
	sub, err := sess.LabSubscribe(512)
	if err != nil {
		return err
	}
	env.sub = sub
	ev := eStartEventLog(sub)
	env.ev = ev
	target := echoA.ready.TCP[0]
	keyDirect, ok := sess.LabQualityKey(target, "direct", false)
	if !ok {
		return errors.New("нет ключа direct")
	}
	tr := sess.LabTracker()

	// 1) Простой: 12 с без трафика — ноль проверок, ключей и событий.
	time.Sleep(time.Duration(eIdleMs) * time.Millisecond)
	e.IdleCounters = sess.LabCounters()
	e.IdleDegraded = ev.count("quality.degraded")
	e.IdleKeys = len(tr.Keys())
	e.addCheck("простой: ноль активных проверок и постоянных загрузок",
		"probes=0, qualityRequests=0, attempts=0, keys=0, degraded=0",
		fmt.Sprintf("probes=%d qualityRequests=%d attempts=%d skipped=%d keys=%d degraded=%d",
			e.IdleCounters.ScheduledProbes, e.IdleCounters.QualityRequests, e.IdleCounters.Attempts, e.IdleCounters.Skipped, e.IdleKeys, e.IdleDegraded),
		e.IdleCounters.ScheduledProbes == 0 && e.IdleCounters.QualityRequests == 0 && e.IdleCounters.Attempts == 0 &&
			e.IdleCounters.Skipped == 0 && e.IdleKeys == 0 && e.IdleDegraded == 0)

	// 2) Малый поток 2 КиБ/с в течение 32 с (6+ окон): не degraded.
	sgc := genConfig{
		Scenario: "throttle", Variant: "E", DurationMs: eSmallMs,
		Seed: rc.Seed, EchoTCP: []string{target}, SocksAddr: socksAddr, SocksUser: socksUser, SocksPass: socksPass,
		ChunkSize: eSmallChunk, Window: 8, MaxChunks: 1 << 20,
		Phase1Ms: eSmallMs, Phase2Ms: 100,
	}
	_, gerr := runGenProc(sgc, time.Duration(eSmallMs)*time.Millisecond+30*time.Second)
	if gerr != nil {
		logf(fmt.Sprintf("  E/small: генератор: %v", gerr))
	}
	time.Sleep(300 * time.Millisecond)
	e.SmallCounters = sess.LabCounters()
	e.SmallDegraded = ev.count("quality.degraded")
	e.SmallState = sess.LabState(keyDirect)
	e.SmallDirectBps = eLastWindowBps(tr, keyDirect, time.Now())
	p, allowed, reason := sess.Plan(target, false)
	e.addCheck("малый поток (2 КиБ/с, 32 с): не классифицируется как замедление",
		"state≠degraded, degraded=0, Plan=direct, попыток проб 0",
		fmt.Sprintf("state=%s degraded=%d Plan=%s [%s] reason=%s bps=%s attempts=%d",
			e.SmallState, e.SmallDegraded, p, strings.Join(allowed, ","), reason, fnum(e.SmallDirectBps), e.SmallCounters.Attempts),
		e.SmallState != "degraded" && e.SmallDegraded == 0 && p == "direct" && reason != eReasonQualityDegraded && e.SmallCounters.Attempts == 0)
	eWaitFlowsDrain(env)
	rel, note := env.close()
	e.addCheck("простой и малый поток: освобождение ресурсов после Close",
		"Released=да", fmt.Sprintf("Released=%v %s", rel, note), rel)
	return nil
}

// ---------- UDP: управляемые нумерованные последовательности ----------

func eUDPProfile() map[string]any {
	return map[string]any{
		"version": float64(1),
		"classes": map[string]any{
			"general": map[string]any{"required": map[string]any{"min_metrics": float64(1)}},
		},
	}
}

func eRunUDP(rc runConfig, logf func(string), e *EStats) error {
	auto, err := dAutomation("failover")
	if err != nil {
		return err
	}
	lossy, err := startUDPRespProc(udpRespConfig{DropEvery: eUDPLossEvery, DelayEvenMs: eUDPDelayEvenMs})
	if err != nil {
		return fmt.Errorf("udpresp lossy: %w", err)
	}
	clean, err := startUDPRespProc(udpRespConfig{})
	if err != nil {
		lossy.stop()
		return fmt.Errorf("udpresp clean: %w", err)
	}
	var lossyStats, cleanStats udpresponder.Stats
	stopped := false
	defer func() {
		if !stopped {
			lossy.stop()
			clean.stop()
		}
	}()
	target := lossy.addr // доверенная цель UDP-проб: нумерованные пакеты BMU1
	exitA, err := startUpstreamProc(upstreamConfig{User: upUser, Pass: upPass})
	if err != nil {
		lossy.stop()
		clean.stop()
		return fmt.Errorf("exitA: %w", err)
	}
	exitB, err := startUpstreamProc(upstreamConfig{
		User: upUser, Pass: upPass,
		RewriteUDP: map[string]string{lossy.addr: clean.addr},
	})
	if err != nil {
		exitA.stop()
		lossy.stop()
		clean.stop()
		return fmt.Errorf("exitB: %w", err)
	}
	env := &eEnv{exitA: exitA, exitB: exitB}
	upstreams := map[string]flowproxy.UpstreamConfig{
		"proxy":    {Tag: "proxy", Addr: exitA.addr, Username: upUser, Password: upPass},
		reserveTag: {Tag: reserveTag, Addr: exitB.addr, Username: upUser, Password: upPass},
	}
	cfg := quality.StarterClassifierConfig()
	sess, cleanup, err := daemon.NewLabSession(daemon.LabOptions{
		Automation: auto, Reachability: map[string]any{"mode": "profiles", "active_checks": "off", "persist": false},
		AllowLoopback: true, QualityConfig: &cfg,
		QualityProfile: eUDPProfile(), QualityUDPTarget: target,
	})
	if err != nil {
		env.close()
		lossy.stop()
		clean.stop()
		return err
	}
	env.sess, env.cleanup = sess, cleanup
	dialTCP, dialUDP := dExitDials(upstreams)
	sess.ConfigureExitsWithUDP([]daemon.AlternateExit{{ID: "B", Alias: "receiver-b", Tag: reserveTag, Protocols: []string{"udp"}}}, dialTCP, dialUDP)
	col := newDCollector(sess, uint64(rc.Seed)^0xE4)
	env.col = col
	srv, _, err := startDProxy(upstreams, col, sess)
	if err != nil {
		env.close()
		lossy.stop()
		clean.stop()
		return err
	}
	env.srv = srv
	wireSessionFlows(sess, srv)
	sess.Ready()
	tr := sess.LabTracker()

	// Три окна UDP-сравнения (quality.Rank требует 3 разных WindowID): каждое
	// окно — активные нумерованные серии через оба выхода.
	var k quality.Key
	for i := 0; i < 3; i++ {
		var ok bool
		k, ok = sess.LabCompareUDP(target, false)
		if !ok {
			env.close()
			lossy.stop()
			clean.stop()
			return errors.New("UDP-ключ не построен")
		}
		time.Sleep(150 * time.Millisecond)
	}
	keyProxy := k
	keyAlt := k
	keyAlt.NodeID = quality.NodeID("B")
	obsProxy := tr.Observed(keyProxy)
	obsAlt := tr.Observed(keyAlt)

	primary, allowed, reason := sess.PlanFlow(0, target, true)
	allowedStr := strings.Join(allowed, ",")
	counters := sess.LabCounters()
	e.UDPCounters = counters
	limit := automation.BudgetBytes(auto.Budget)
	eWaitFlowsDrain(env)
	rel, _ := env.close()
	lossyStats = lossy.stop()
	cleanStats = clean.stop()
	stopped = true
	_ = logf

	// Ключи выхода proxy: base-кандидат в compareUDPExits — exitLockedKey(k, "proxy").
	// (qualityKey(target, "proxy", true) уже даёт NodeID="proxy".)
	if obsProxy.LossSample != 0 && obsAlt.LossSample != 0 {
		e.UDP = append(e.UDP,
			EUDPResult{Exit: "proxy (A)", Responder: "udpresp lossy", RTTMS: obsProxy.RTTMS, JitterMS: obsProxy.JitterMS,
				Loss: obsProxy.Loss, LossSample: obsProxy.LossSample, Received: obsProxy.LossSample - int(obsProxy.Loss*float64(obsProxy.LossSample)+0.5),
				Reordered: obsProxy.Reordered, Duplicated: obsProxy.Duplicated,
				RespReceived: lossyStats.Received, RespDropped: lossyStats.Dropped, RespSent: lossyStats.Sent, RespDelayed: lossyStats.Delayed},
			EUDPResult{Exit: "alt-b (B)", Responder: "udpresp clean", RTTMS: obsAlt.RTTMS, JitterMS: obsAlt.JitterMS,
				Loss: obsAlt.Loss, LossSample: obsAlt.LossSample, Received: obsAlt.LossSample - int(obsAlt.Loss*float64(obsAlt.LossSample)+0.5),
				Reordered: obsAlt.Reordered, Duplicated: obsAlt.Duplicated,
				RespReceived: cleanStats.Received, RespDropped: cleanStats.Dropped, RespSent: cleanStats.Sent, RespDelayed: cleanStats.Delayed},
		)
	}
	e.addCheck("UDP: управляемая серия нумерованных пакетов через A (потери/задержки)",
		"loss≈0.2, sample=30, RTT измерен (≥0 мс на loopback), jitter>0 мс; ответчик отбросил seq%5==0",
		fmt.Sprintf("loss=%.3f sample=%d rtt=%.2f мс jitter=%.2f мс; ответчик received=%d dropped=%d", obsProxy.Loss, obsProxy.LossSample, obsProxy.RTTMS, obsProxy.JitterMS, lossyStats.Received, lossyStats.Dropped),
		obsProxy.LossValid && obsProxy.LossSample == 30 && obsProxy.Loss >= 0.15 && obsProxy.Loss <= 0.25 && obsProxy.RTTValid && obsProxy.JitterValid && obsProxy.JitterMS > 0 && lossyStats.Dropped > 0)
	e.addCheck("UDP: управляемая серия через B (чистый выход)",
		"loss=0, sample=30, jitter B меньше jitter A, RTT B ≤ RTT A",
		fmt.Sprintf("loss=%.3f sample=%d rtt=%.2f мс jitter=%.2f мс; ответчик received=%d dropped=%d", obsAlt.Loss, obsAlt.LossSample, obsAlt.RTTMS, obsAlt.JitterMS, cleanStats.Received, cleanStats.Dropped),
		obsAlt.LossValid && obsAlt.LossSample == 30 && obsAlt.Loss == 0 && obsAlt.RTTValid && obsAlt.JitterValid && cleanStats.Dropped == 0 &&
			obsAlt.RTTMS <= obsProxy.RTTMS && obsAlt.JitterMS < obsProxy.JitterMS)
	e.addCheck("UDP: quality.Rank выбрал выход B по потерям/jitter",
		"primary=alt-b, reason=confirmed_goodput",
		fmt.Sprintf("primary=%s allowed=[%s] reason=%s", primary, allowedStr, reason),
		primary == reserveTag && strings.Contains(allowedStr, reserveTag) && reason == "confirmed_goodput")
	e.addCheck("UDP: активные пробы в рамках бюджета, бюджет учтён",
		"0 < UDP-байты ≤ лимита, попыток>0, misses нет",
		fmt.Sprintf("limit=%d udpBytes=%d udpPackets=%d attempts=%d ok=%d failed=%d", limit, counters.UDPBytes, counters.UDPPackets, counters.Attempts, counters.OK, counters.Failed),
		counters.UDPBytes > 0 && counters.UDPBytes <= limit && counters.Attempts > 0 && counters.Failed == 0)
	e.addCheck("UDP: освобождение ресурсов после Close",
		"Released=да", fmt.Sprintf("Released=%v", rel), rel)
	return nil
}

// ---------- точка входа варианта E ----------

func measureE(rc runConfig, spec scenarioSpec, repeat, order int, logf func(string)) (Result, error) {
	start := time.Now()
	res := Result{Scenario: spec.Name, Variant: "E", Repeat: repeat, Order: order, WarmupMs: rc.Warmup.Milliseconds()}
	cfg := quality.StarterClassifierConfig()
	e := &EStats{Settings: map[string]any{
		"window_s": 5, "consecutive_bad_windows": cfg.ConsecutiveWindows,
		"min_switch_interval_s": int(cfg.MinSwitchInterval / time.Second),
		"recovery_observations": cfg.RecoveryObservations, "recovery_gap_s": int(cfg.RecoveryGap / time.Second),
		"hold_s": int(cfg.Hold / time.Second), "max_switches": cfg.MaxSwitches, "switch_window_s": int(cfg.SwitchWindow / time.Second),
		"exit_a": map[string]any{"rate1_bps": eRate1Bps, "rate2_bps": eRate2Bps, "baseline_ms": eBaselineMs, "throttle_ms": eThrottleMs, "limiter": "server echo/upstream, monotonic time.Now/Since"},
		"exit_b": map[string]any{"connect_delay_ms": eDelayBMs, "rate": "normal"},
		"udp":    map[string]any{"packets": 30, "drop_every": eUDPLossEvery, "delay_even_ms": eUDPDelayEvenMs},
	}}
	logf("E/lowrate: авто-режим (A: 1МиБ/с → 1024 Б/с → восстановление; B: RTT +60 мс)")
	if err := eRunAuto(rc, logf, e); err != nil {
		res.E = e
		res.WallMs = time.Since(start).Milliseconds()
		res.DurationMs = res.WallMs
		return res, fmt.Errorf("lowrate/auto: %w", err)
	}
	logf("E/lowrate: ручной режим (A сохраняется, диагностика)")
	if err := eRunManual(rc, logf, e); err != nil {
		res.E = e
		res.WallMs = time.Since(start).Milliseconds()
		res.DurationMs = res.WallMs
		return res, fmt.Errorf("lowrate/manual: %w", err)
	}
	logf("E/lowrate: простой и малый поток")
	if err := eRunIdleSmall(rc, logf, e); err != nil {
		res.E = e
		res.WallMs = time.Since(start).Milliseconds()
		res.DurationMs = res.WallMs
		return res, fmt.Errorf("lowrate/idle-small: %w", err)
	}
	logf("E/lowrate: управляемые UDP-последовательности")
	if err := eRunUDP(rc, logf, e); err != nil {
		res.E = e
		res.WallMs = time.Since(start).Milliseconds()
		res.DurationMs = res.WallMs
		return res, fmt.Errorf("lowrate/udp: %w", err)
	}
	res.E = e
	res.WallMs = time.Since(start).Milliseconds()
	res.DurationMs = res.WallMs
	return res, nil
}
