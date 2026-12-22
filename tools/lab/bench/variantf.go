//go:build lab

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/component/flowproxy"
	"github.com/Blazeeers/bypass-manager/internal/daemon"
	"github.com/Blazeeers/bypass-manager/internal/domain/automation"
	"github.com/Blazeeers/bypass-manager/internal/domain/quality"
	"github.com/Blazeeers/bypass-manager/internal/labstat"
)

// Варианты F (§6, existing_proxy, автоматический режим) и G (§6,
// existing_proxy, ручной режим): ядро стенда — flowproxy + реальная
// AdaptiveSession.PlanFlow; выход "proxy" — отдельный процесс реального
// движка (xray или sing-box), поднятый на свободном loopback-порту как
// локальный SOCKS5 с логином/паролем. Клиент-генератор запускается без
// proxy-переменных и подключается только к явному SOCKS-адресу.
//
// Каждые Sample (по умолчанию 5 с) снимаются: ядро (CPU в долях ядра по
// дельтам процессного времени, RSS, heap, goroutines, handles, threads,
// таблицы flowproxy/tracker, пробы и служебные байты), helper (echo-процесс
// стенда) и движок — по PID через internal/labstat. Сравнение — медианы
// первого и последнего окна покоя одинаковой длины Rest (60 с): рост >10%
// при значимой абсолютной дельте — FAIL; потоки/аренда в покое — FAIL.

type RoleSample struct {
	AtMs     int64   `json:"atMs"`
	CPUPct   float64 `json:"cpuPct"`
	RSSBytes uint64  `json:"rssBytes"`
	Handles  int     `json:"handles"`
	Threads  int     `json:"threads"`
}

type CoreSample struct {
	AtMs            int64   `json:"atMs"`
	CPUPct          float64 `json:"cpuPct"`
	RSSBytes        uint64  `json:"rssBytes"`
	HeapAllocBytes  uint64  `json:"heapAllocBytes"`
	HeapSysBytes    uint64  `json:"heapSysBytes"`
	SysBytes        uint64  `json:"sysBytes"`
	Goroutines      int     `json:"goroutines"`
	Handles         int     `json:"handles"`
	Threads         int     `json:"threads"`
	Flows           int     `json:"flows"`
	ActiveTCP       int64   `json:"activeTcp"`
	ActiveUDP       int64   `json:"activeUdp"`
	TrackerKeys     int     `json:"trackerKeys"`
	ScheduledProbes int64   `json:"scheduledProbes"`
	Attempts        int64   `json:"attempts"`
	ProbeBytes      int64   `json:"probeBytes"`
	Decisions       int     `json:"decisions"`
}

// Growth — относительное и абсолютное изменение метрики между первым и
// последним окном покоя. Units — единица измерения (МиБ, handles, threads,
// goroutines). Pass: "да" | "нет".
type Growth struct {
	Role     string  `json:"role"`
	Metric   string  `json:"metric"`
	First    float64 `json:"first"`
	Last     float64 `json:"last"`
	AbsDelta float64 `json:"absDelta"`
	Pct      float64 `json:"pct"`
	AbsFloor float64 `json:"absFloor"`
	Pass     string  `json:"pass"`
}

type FStats struct {
	LiveBefore      uint64 `json:"liveHeapBeforeBytes"`
	LiveAfter       uint64 `json:"liveHeapAfterBytes"`
	GCCount         uint32 `json:"gcCount"`
	Variant         string `json:"variant"`
	Mode            string `json:"mode"`
	Engine          string `json:"engine"`
	EngineVersion   string `json:"engineVersion,omitempty"`
	EngineBin       string `json:"engineBin,omitempty"`
	EnginePID       int    `json:"enginePid"`
	EngineSocksAddr string `json:"engineSocksAddr,omitempty"`
	HelperName      string `json:"helperName,omitempty"`
	HelperPID       int    `json:"helperPid,omitempty"`

	SampleMs int64 `json:"sampleMs"`
	RestMs   int64 `json:"restMs"`
	WindowMs int64 `json:"windowMs"`
	LoadMs   int64 `json:"loadMs"`
	TotalMs  int64 `json:"totalMs"`

	WindowBeforeStartMs int64 `json:"windowBeforeStartMs"`
	WindowBeforeEndMs   int64 `json:"windowBeforeEndMs"`
	WindowAfterStartMs  int64 `json:"windowAfterStartMs"`
	WindowAfterEndMs    int64 `json:"windowAfterEndMs"`

	Samples       []CoreSample `json:"samples"`
	Helper        []RoleSample `json:"helper,omitempty"`
	HelperError   string       `json:"helperError,omitempty"`
	EngineSamples []RoleSample `json:"engineSamples,omitempty"`
	EngineError   string       `json:"engineError,omitempty"`
	Growth        []Growth     `json:"growth"`

	DecisionLatency latencySummary `json:"decisionLatency"`
	Decisions       int            `json:"decisions"`
	DecisionsTCP    int            `json:"decisionsTcp"`
	DecisionsUDP    int            `json:"decisionsUdp"`
	ByPrimary       map[string]int `json:"byPrimary,omitempty"`
	ByReason        map[string]int `json:"byReason,omitempty"`

	Counters            daemon.LabCounters `json:"counters"`
	BudgetLimit         int64              `json:"budgetLimit"`
	GenErrors           int                `json:"genErrors"`
	GenProxyEnvStripped int                `json:"genProxyEnvStripped"`
	GenProxyEnvLeft     int                `json:"genProxyEnvLeft"`

	Released             bool   `json:"released"`
	ReleaseNote          string `json:"releaseNote,omitempty"`
	FlowsAfterClose      int    `json:"flowsAfterClose"`
	GoroutinesBase       int    `json:"goroutinesBase"`
	GoroutinesAfterClose int    `json:"goroutinesAfterClose"`
	FDsBase              int    `json:"fdsBase"`
	FDsAfterClose        int    `json:"fdsAfterClose"`
	FDsPeak              int    `json:"fdsPeak"`

	Checks []Verdict `json:"checks"`
}

func (f *FStats) addCheck(name, target, measured string, ok bool) {
	f.Checks = append(f.Checks, Verdict{Check: name, Target: target, Measured: measured, Pass: passIf(ok)})
}

func buildFVerdicts(fResults []Result) []Verdict {
	var out []Verdict
	for _, r := range fResults {
		if r.F == nil {
			out = append(out, Verdict{Check: "вариант " + r.Variant + ": данные", Target: "есть", Measured: "нет", Pass: "нет"})
			continue
		}
		out = append(out, r.F.Checks...)
	}
	return out
}

// ---------- proxy-переменные окружения ----------

func isProxyEnvKey(k string) bool {
	switch strings.ToUpper(k) {
	case "HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "NO_PROXY", "FTP_PROXY", "SOCKS_PROXY":
		return true
	}
	return false
}

// proxyEnvVars возвращает имена proxy-переменных окружения (без значений).
func proxyEnvVars(env []string) []string {
	var out []string
	for _, kv := range env {
		name, _, _ := strings.Cut(kv, "=")
		if isProxyEnvKey(name) {
			out = append(out, name)
		}
	}
	return out
}

// filterProxyEnv копирует окружение без proxy-переменных: клиент-генератор
// не должен подключаться к цели по переменным окружения.
func filterProxyEnv(env []string) []string {
	out := make([]string, 0, len(env))
	for _, kv := range env {
		name, _, _ := strings.Cut(kv, "=")
		if isProxyEnvKey(name) {
			continue
		}
		out = append(out, kv)
	}
	return out
}

// ---------- реальный движок ----------

type engineProc struct {
	name      string
	bin       string
	version   string
	socksAddr string
	dir       string
	cmd       *exec.Cmd
	stderr    *bytes.Buffer
	once      sync.Once
	// done закрывается после cmd.Wait (единственный вызов, из горутины
	// запуска): до <-done нельзя читать stderr, проверять ProcessState и
	// удалять каталог — os/exec ещё копирует вывод в буфер.
	done    chan struct{}
	waitErr error
}

func findEngineBin(name, explicit string) (string, error) {
	exe := name
	if runtime.GOOS == "windows" {
		exe += ".exe"
	}
	if explicit != "" {
		st, err := os.Stat(explicit)
		if err != nil || !st.Mode().IsRegular() {
			return "", fmt.Errorf("engine-bin %s: %v", explicit, err)
		}
		return explicit, nil
	}
	var cands []string
	if d := os.Getenv("BM_COMPONENTS"); d != "" {
		cands = append(cands, filepath.Join(d, exe))
	}
	if home, err := os.UserHomeDir(); err == nil {
		cands = append(cands, filepath.Join(home, "bypass-manager", "bin", exe))
	}
	if wd, err := os.Getwd(); err == nil {
		cands = append(cands, filepath.Join(wd, "bypass-manager", "bin", exe))
		cands = append(cands, filepath.Join(filepath.Dir(wd), "bypass-manager", "bin", exe))
	}
	if self, err := os.Executable(); err == nil {
		cands = append(cands, filepath.Join(filepath.Dir(self), exe))
	}
	for _, c := range cands {
		if st, err := os.Stat(c); err == nil && st.Mode().IsRegular() {
			return c, nil
		}
	}
	if p, err := exec.LookPath(exe); err == nil {
		return p, nil
	}
	return "", fmt.Errorf("движок %s не найден (искали в BM_COMPONENTS, ~/bypass-manager/bin, bypass-manager/bin, PATH; задайте -engine-bin)", name)
}

func engineVersion(bin string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, bin, "version").CombinedOutput()
	if err != nil {
		return ""
	}
	line := strings.TrimSpace(strings.SplitN(string(out), "\n", 2)[0])
	line = strings.ReplaceAll(line, "\r", "")
	if len(line) > 120 {
		line = line[:120]
	}
	return line
}

// buildEngineConfig — конфиг локального SOCKS5-входа движка с
// логином/паролем (lab-up/lab-up-pass) и прямым outbound на loopback.
// Только loopback: движок не слушает внешние адреса и никуда не ходит,
// кроме целей echo-приёмника стенда.
func buildEngineConfig(name string, port int) ([]byte, error) { return engineWithExit(name, port, "") }
func engineWithExit(name string, port int, exit string) ([]byte, error) {
	var cfg map[string]any
	switch name {
	case "xray":
		cfg = map[string]any{
			"log": map[string]any{"loglevel": "warning"},
			"inbounds": []any{map[string]any{
				"listen": "127.0.0.1", "port": port, "protocol": "socks",
				"settings": map[string]any{
					"auth":     "password",
					"accounts": []any{map[string]any{"user": upUser, "pass": upPass}},
					"udp":      true,
				},
			}},
			"outbounds": []any{map[string]any{"protocol": "freedom", "settings": map[string]any{}}},
		}
	case "sing-box":
		cfg = map[string]any{
			"log": map[string]any{"level": "warn"},
			"inbounds": []any{map[string]any{
				"type": "socks", "listen": "127.0.0.1", "listen_port": port,
				"users": []any{map[string]any{"username": upUser, "password": upPass}},
			}},
			"outbounds": []any{map[string]any{"type": "direct"}},
		}
	default:
		return nil, fmt.Errorf("неизвестный движок %q", name)
	}
	if exit != "" {
		ap, err := netip.ParseAddrPort(exit)
		if err != nil || !ap.Addr().IsLoopback() || ap.Port() == 0 {
			return nil, errors.New("bench exit must be loopback")
		}
		host := ap.Addr().String()
		if name == "xray" {
			server := map[string]any{"address": host, "port": ap.Port(), "users": []any{map[string]any{"user": upUser, "pass": upPass}}}
			cfg["outbounds"] = []any{map[string]any{"protocol": "socks", "settings": map[string]any{"servers": []any{server}}}}
		} else {
			cfg["outbounds"] = []any{map[string]any{"type": "socks", "server": host, "server_port": ap.Port(), "version": "5", "username": upUser, "password": upPass}}
		}
	}
	return json.MarshalIndent(cfg, "", "  ")
}

func freeLoopbackPort() (int, error) {
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	return port, nil
}

func startEngineProc(name, explicitBin, probeTarget string) (*engineProc, error) {
	return startEngineVia(name, explicitBin, probeTarget, "")
}
func startEngineVia(name, explicitBin, probeTarget, exit string) (*engineProc, error) {
	if name == "auto" {
		var lastErr error
		for _, cand := range []string{"xray", "sing-box"} {
			p, err := startEngineVia(cand, explicitBin, probeTarget, exit)
			if err == nil {
				return p, nil
			}
			lastErr = err
		}
		return nil, lastErr
	}
	bin, err := findEngineBin(name, explicitBin)
	if err != nil {
		return nil, err
	}
	port, err := freeLoopbackPort()
	if err != nil {
		return nil, err
	}
	dir, err := os.MkdirTemp("", "bm-bench-engine-")
	if err != nil {
		return nil, err
	}
	raw, err := engineWithExit(name, port, exit)
	if err != nil {
		_ = os.RemoveAll(dir)
		return nil, err
	}
	cfgPath := filepath.Join(dir, "config.json")
	if err := os.WriteFile(cfgPath, raw, 0o600); err != nil {
		_ = os.RemoveAll(dir)
		return nil, err
	}
	var stderr bytes.Buffer
	cmd := exec.Command(bin, "run", "-c", cfgPath)
	cmd.Dir = dir
	cmd.Stdout = &stderr
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		_ = os.RemoveAll(dir)
		return nil, fmt.Errorf("запуск %s: %w", name, err)
	}
	e := &engineProc{name: name, bin: bin, version: engineVersion(bin), socksAddr: fmt.Sprintf("127.0.0.1:%d", port), dir: dir, cmd: cmd, stderr: &stderr, done: make(chan struct{})}
	// Единственный cmd.Wait: закрывает done после завершения и копирования
	// stdout/stderr pipe-горутинами os/exec. ProcessState доступен только
	// после <-done.
	go func() {
		e.waitErr = cmd.Wait()
		close(e.done)
	}()
	earlyExit := func() (*engineProc, error) {
		out := e.output()
		_ = os.RemoveAll(dir)
		return nil, fmt.Errorf("%s завершился до готовности (err=%v): %s", name, e.waitErr, out)
	}
	deadline := time.Now().Add(12 * time.Second)
	for {
		select {
		case <-e.done:
			return earlyExit()
		default:
		}
		if err := probeEngineSOCKS(e.socksAddr, probeTarget); err == nil {
			return e, nil
		}
		if time.Now().After(deadline) {
			e.stop()
			return nil, fmt.Errorf("%s не принял SOCKS %s за 12 с: %s", name, e.socksAddr, e.output())
		}
		select {
		case <-e.done:
			return earlyExit()
		case <-time.After(150 * time.Millisecond):
		}
	}
}

// probeEngineSOCKS проверяет реальный путь: SOCKS5 с логином/паролем →
// CONNECT на echo-приёмник → отправка/приём 16 байт. Движок считается
// готовым только после успешного обмена, а не просто открытого порта.
func probeEngineSOCKS(addr, target string) error {
	conn, err := net.DialTimeout("tcp4", addr, 300*time.Millisecond)
	if err != nil {
		return err
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(1500 * time.Millisecond))
	if err := socksClientHandshake(conn, upUser, upPass); err != nil {
		return err
	}
	ap, err := netip.ParseAddrPort(target)
	if err != nil {
		return err
	}
	if _, err := conn.Write(flowproxy.WriteRequestBytes(1, ap)); err != nil {
		return err
	}
	rep, _, err := flowproxy.ReadResponse(conn)
	if err != nil || rep != 0 {
		return fmt.Errorf("socks connect rep=%d err=%v", rep, err)
	}
	msg := []byte("bm-bench-engine!")
	if _, err := conn.Write(msg); err != nil {
		return err
	}
	buf := make([]byte, len(msg))
	if _, err := io.ReadFull(conn, buf); err != nil {
		return err
	}
	if !bytes.Equal(buf, msg) {
		return errors.New("echo payload mismatch через движок")
	}
	return nil
}

// output возвращает накопленный stderr только после завершения cmd.Wait:
// до этого os/exec ещё может писать в буфер из pipe-горутины.
func (e *engineProc) output() string {
	if e == nil || e.done == nil {
		return ""
	}
	select {
	case <-e.done:
		return strings.TrimSpace(e.stderr.String())
	default:
		return ""
	}
}

func (e *engineProc) stop() {
	if e == nil {
		return
	}
	e.once.Do(func() {
		if e.cmd != nil && e.cmd.Process != nil {
			_ = e.cmd.Process.Kill()
		}
		waited := false
		if e.done != nil {
			select {
			case <-e.done:
				waited = true
			case <-time.After(10 * time.Second):
			}
		}
		// Каталог удаляем только после завершения cmd.Wait (иначе движок или
		// os/exec ещё держат файлы конфигурации/каналы).
		if waited && e.dir != "" {
			_ = os.RemoveAll(e.dir)
		}
	})
}

func (e *engineProc) pid() int {
	if e == nil || e.cmd == nil || e.cmd.Process == nil {
		return 0
	}
	return e.cmd.Process.Pid
}

// ---------- сэмплер ресурсов (§6): ядро, helper, движок ----------

type steadySampler struct {
	mu       sync.Mutex
	stop     chan struct{}
	done     chan struct{}
	interval time.Duration
	t0       time.Time
	srv      *flowproxy.Server
	sess     *daemon.AdaptiveSession
	col      *DCollector
	helper   int
	engine   int

	prevCore, prevHelper, prevEngine labstat.Counter
	haveHelper, haveEngine           bool
	helperErr, engineErr             string

	core   []CoreSample
	helpS  []RoleSample
	engS   []RoleSample
	lastAt time.Time
}

func (s *steadySampler) begin(interval time.Duration, srv *flowproxy.Server, sess *daemon.AdaptiveSession, col *DCollector, helperPID, enginePID int) {
	s.interval = interval
	s.t0 = time.Now()
	s.lastAt = s.t0
	s.srv, s.sess, s.col = srv, sess, col
	s.helper, s.engine = helperPID, enginePID
	s.stop = make(chan struct{})
	s.done = make(chan struct{})
	pids := []int{os.Getpid()}
	if helperPID > 0 {
		pids = append(pids, helperPID)
	}
	if enginePID > 0 {
		pids = append(pids, enginePID)
	}
	counters, errs := labstat.ReadMany(pids)
	if c, ok := counters[os.Getpid()]; ok {
		s.prevCore = c
	}
	if helperPID > 0 {
		if c, ok := counters[helperPID]; ok {
			s.prevHelper, s.haveHelper = c, true
		} else {
			s.helperErr = errString(errs[helperPID])
		}
	}
	if enginePID > 0 {
		if c, ok := counters[enginePID]; ok {
			s.prevEngine, s.haveEngine = c, true
		} else {
			s.engineErr = errString(errs[enginePID])
		}
	}
	go s.loop()
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func (s *steadySampler) loop() {
	defer close(s.done)
	t := time.NewTicker(s.interval)
	defer t.Stop()
	for {
		select {
		case <-s.stop:
			s.sample()
			return
		case <-t.C:
			s.sample()
		}
	}
}

func (s *steadySampler) sample() {
	now := time.Now()
	atMs := now.Sub(s.t0).Milliseconds()
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)

	core := CoreSample{
		AtMs: atMs, HeapAllocBytes: ms.HeapAlloc, HeapSysBytes: ms.HeapSys, SysBytes: ms.Sys,
		Goroutines: runtime.NumGoroutine(),
	}
	// ReadMany = Read на каждый PID: на Windows чтение процесса дёшево —
	// число потоков берётся через NtGetNextThread по хэндлу процесса
	// (~0.01 мс), без общесистемного Toolhelp-снимка (см. internal/labstat).
	pids := []int{os.Getpid()}
	if s.helper > 0 {
		pids = append(pids, s.helper)
	}
	if s.engine > 0 {
		pids = append(pids, s.engine)
	}
	counters, errs := labstat.ReadMany(pids)
	if cur, ok := counters[os.Getpid()]; ok {
		d := labstat.Diff(s.prevCore, cur)
		s.prevCore = cur
		core.CPUPct, core.RSSBytes, core.Handles, core.Threads = d.CPUPct, d.RSSBytes, d.Handles, d.Threads
	}
	if s.srv != nil {
		core.ActiveTCP, core.ActiveUDP, core.Flows = s.srv.Active(), s.srv.ActiveUDP(), len(s.srv.Flows())
	}
	if s.sess != nil {
		if tr := s.sess.LabTracker(); tr != nil {
			core.TrackerKeys = len(tr.Keys())
		}
		c := s.sess.LabCounters()
		core.ScheduledProbes, core.Attempts = c.ScheduledProbes, c.Attempts
		core.ProbeBytes = c.TCPBytes + c.UDPBytes
	}
	if s.col != nil {
		d, _, _, _, _, _, _, _ := s.col.snapshot()
		core.Decisions = d
	}

	var hs, es *RoleSample
	if s.helper > 0 {
		if cur, ok := counters[s.helper]; ok {
			d := labstat.Diff(s.prevHelper, cur)
			s.prevHelper = cur
			r := RoleSample{AtMs: atMs, CPUPct: d.CPUPct, RSSBytes: d.RSSBytes, Handles: d.Handles, Threads: d.Threads}
			hs = &r
		} else {
			s.helperErr = errString(errs[s.helper])
		}
	}
	if s.engine > 0 {
		if cur, ok := counters[s.engine]; ok {
			d := labstat.Diff(s.prevEngine, cur)
			s.prevEngine = cur
			r := RoleSample{AtMs: atMs, CPUPct: d.CPUPct, RSSBytes: d.RSSBytes, Handles: d.Handles, Threads: d.Threads}
			es = &r
		} else {
			s.engineErr = errString(errs[s.engine])
		}
	}

	s.mu.Lock()
	s.core = append(s.core, core)
	if hs != nil {
		s.helpS = append(s.helpS, *hs)
	}
	if es != nil {
		s.engS = append(s.engS, *es)
	}
	s.lastAt = now
	s.mu.Unlock()
}

func (s *steadySampler) end() (core []CoreSample, helper, engine []RoleSample, helperErr, engineErr string) {
	close(s.stop)
	<-s.done
	s.mu.Lock()
	defer s.mu.Unlock()
	core = append([]CoreSample(nil), s.core...)
	helper = append([]RoleSample(nil), s.helpS...)
	engine = append([]RoleSample(nil), s.engS...)
	return core, helper, engine, s.helperErr, s.engineErr
}

// ---------- окна и рост ----------

func percentileOfSamples(v []float64, q float64) float64 {
	if len(v) == 0 {
		return 0
	}
	s := append([]float64(nil), v...)
	// простая сортировка вставками: выборки окон малы (единицы-десятки)
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && s[j] < s[j-1]; j-- {
			s[j], s[j-1] = s[j-1], s[j]
		}
	}
	return percentile(s, q)
}

func medianOfSamples(v []float64) float64 { return percentileOfSamples(v, 0.5) }

func inWindow(atMs, fromMs, toMs int64) bool {
	return atMs >= fromMs && atMs <= toMs
}

func coreWindow(samples []CoreSample, fromMs, toMs int64) []CoreSample {
	var out []CoreSample
	for _, s := range samples {
		if inWindow(s.AtMs, fromMs, toMs) {
			out = append(out, s)
		}
	}
	return out
}

func roleWindow(samples []RoleSample, fromMs, toMs int64) []RoleSample {
	var out []RoleSample
	for _, s := range samples {
		if inWindow(s.AtMs, fromMs, toMs) {
			out = append(out, s)
		}
	}
	return out
}

// growthOf сравнивает медианы окон. Порог регрессии 10% (повод для анализа
// и повтора); малая абсолютная дельта ниже floor считается шумом квантования
// и не валит проверку, но абсолютные значения всегда печатаются рядом.
func growthOf(role, metric string, first, last, floor float64) Growth {
	abs := last - first
	pct := 0.0
	switch {
	case first > 0:
		pct = (last - first) / first * 100
	case last > 0:
		pct = 100
	}
	ok := pct <= 10.0 || abs <= floor
	return Growth{Role: role, Metric: metric, First: first, Last: last, AbsDelta: abs, Pct: pct, AbsFloor: floor, Pass: passIf(ok)}
}

func coreMetric(samples []CoreSample, f func(CoreSample) float64) []float64 {
	out := make([]float64, 0, len(samples))
	for _, s := range samples {
		out = append(out, f(s))
	}
	return out
}

func roleMetric(samples []RoleSample, f func(RoleSample) float64) []float64 {
	out := make([]float64, 0, len(samples))
	for _, s := range samples {
		out = append(out, f(s))
	}
	return out
}

func maxInt64(vals []float64) float64 {
	m := 0.0
	for i, v := range vals {
		if i == 0 || v > m {
			m = v
		}
	}
	return m
}

// ---------- измерение F/G ----------

const (
	fLongChunkMs = 60_000
	fLongPause   = 5 * time.Second
)

func fAutomation(autoMode bool) (automation.Settings, error) {
	s := automation.Defaults()
	s.DefaultPath = automation.PathProxy
	if autoMode {
		return s.ApplyPatch(map[string]any{"overrides": map[string]any{
			"unknown_destinations": automation.UnknownDefaultPath,
			"ask_before_switch":    false,
		}})
	}
	s.Preset = automation.PresetManual
	if err := s.Validate(); err != nil {
		return s, err
	}
	return s, nil
}

// subtractCounters — дельта счётчиков сессии между началом и концом замера.
func subtractCounters(a, b daemon.LabCounters) daemon.LabCounters {
	out := daemon.LabCounters{
		ScheduledProbes: b.ScheduledProbes - a.ScheduledProbes, ScheduledDropped: b.ScheduledDropped - a.ScheduledDropped,
		QualityRequests: b.QualityRequests - a.QualityRequests, QualityRuns: b.QualityRuns - a.QualityRuns,
		Attempts: b.Attempts - a.Attempts, OK: b.OK - a.OK, Failed: b.Failed - a.Failed, Skipped: b.Skipped - a.Skipped,
		TCPBytes: b.TCPBytes - a.TCPBytes, UDPBytes: b.UDPBytes - a.UDPBytes, UDPPackets: b.UDPPackets - a.UDPPackets,
	}
	if len(b.SkipReasons) > 0 {
		out.SkipReasons = map[string]int64{}
		for k, v := range b.SkipReasons {
			if d := v - a.SkipReasons[k]; d != 0 {
				out.SkipReasons[k] = d
			}
		}
	}
	return out
}

// steadyRestWindow — длина окна покоя для окна замера dur: не больше
// половины dur (после пола 500 мс), чтобы окна «начало» и «конец» не
// перекрывались даже на очень коротком масштабе; не меньше 50 мс.
func steadyRestWindow(rest, dur time.Duration) time.Duration {
	if rest > dur/2 {
		rest = dur / 2
	}
	if rest < 500*time.Millisecond {
		rest = 500 * time.Millisecond
	}
	if rest > dur/2 {
		rest = dur / 2
	}
	if rest < 50*time.Millisecond {
		rest = 50 * time.Millisecond
	}
	return rest
}

// windowsUsable — оба окна покоя содержат хотя бы один сэмпл.
func windowsUsable(before, after []CoreSample) bool {
	return len(before) > 0 && len(after) > 0
}

// idleWindowBounds — границы окон «начало» [0..beforeEndMs] и «конец»
// [afterStartMs..durMs] для idle: начало не отрицательное, окна не
// перекрываются (при restEff == dur/2 граница сдвигается на 1 мс).
func idleWindowBounds(dur, rest time.Duration) (beforeEndMs, afterStartMs int64) {
	beforeEndMs = rest.Milliseconds()
	afterStartMs = dur.Milliseconds() - rest.Milliseconds()
	if afterStartMs <= beforeEndMs {
		afterStartMs = beforeEndMs + 1
	}
	if afterStartMs > dur.Milliseconds() {
		afterStartMs = dur.Milliseconds()
	}
	if afterStartMs < 0 {
		afterStartMs = 0
	}
	return beforeEndMs, afterStartMs
}

// exchangeErrors — суммарные ошибки обмена замера: ошибки соединений,
// проверки полезной нагрузки, потери UDP и ошибки запуска/работы генератора
// (незавершённая порция long/mixed не должна проходить как «0 ошибок»).
func exchangeErrors(res Result, genErrors int) int64 {
	return res.ConnErrors + res.VerifyErrors + res.PacketsLost + int64(genErrors)
}

// fScenarioAllowed — варианты F/G поддерживают только idle, mixed и long:
// для прочих имён measureF запускал бы mixed под чужим именем и планом.
func fScenarioAllowed(name string) bool {
	switch name {
	case "idle", "mixed", "long":
		return true
	}
	return false
}

func measureF(rc runConfig, spec scenarioSpec, variant string, repeat, order int, logf func(string)) (Result, error) {
	sc := spec.Name
	if !fScenarioAllowed(sc) {
		return Result{Scenario: sc, Variant: variant, Repeat: repeat, Order: order},
			fmt.Errorf("вариант %s поддерживает только сценарии idle, mixed, long (получено %q)", variant, sc)
	}
	autoMode := variant == "F"
	mode := "auto"
	if !autoMode {
		mode = "manual"
	}
	dur := rc.duration(spec)
	warmup := rc.Warmup
	res := Result{Scenario: sc, Variant: variant, Repeat: repeat, Order: order, DurationMs: dur.Milliseconds(), WarmupMs: warmup.Milliseconds(), LatencyUnit: "connection+datagram-rtt"}
	f := &FStats{Variant: variant, Mode: mode, Engine: rc.Engine, RestMs: rc.Rest.Milliseconds(), SampleMs: rc.Sample.Milliseconds(), LoadMs: dur.Milliseconds()}

	echoCfg := echoConfig{TCPListeners: 4}
	echo, err := startEchoProc(echoCfg)
	if err != nil {
		return res, fmt.Errorf("echo: %w", err)
	}
	defer func() {
		if echo != nil {
			echo.stop()
		}
	}()
	f.HelperName = "echo (приёмник стенда)"
	f.HelperPID = echo.cmd.Process.Pid

	engine, err := startEngineProc(rc.Engine, rc.EngineBin, echo.ready.TCP[0])
	if err != nil {
		return res, err
	}
	defer engine.stop()
	f.Engine, f.EngineVersion, f.EngineBin, f.EnginePID, f.EngineSocksAddr = engine.name, engine.version, engine.bin, engine.pid(), engine.socksAddr
	logf(fmt.Sprintf("  %s/%s: движок %s (%s) pid=%d socks=%s", sc, variant, engine.name, engine.version, engine.pid(), engine.socksAddr))

	upstreams := map[string]flowproxy.UpstreamConfig{
		"proxy": {Tag: "proxy", Addr: engine.socksAddr, Username: upUser, Password: upPass},
	}
	auto, err := fAutomation(autoMode)
	if err != nil {
		return res, fmt.Errorf("automation: %w", err)
	}
	qcfg := quality.StarterClassifierConfig()
	sess, cleanup, err := daemon.NewLabSession(daemon.LabOptions{
		Automation: auto, Reachability: map[string]any{"mode": "profiles", "active_checks": "off", "persist": false},
		AllowLoopback: true, QualityConfig: &qcfg,
	})
	if err != nil {
		return res, err
	}
	var srv *flowproxy.Server
	var col *DCollector
	defer func() {
		if srv != nil {
			_ = srv.Close()
		}
		if sess != nil {
			sess.Retire()
		}
		if cleanup != nil {
			cleanup()
		}
	}()
	dialTCP, dialUDP := dExitDials(upstreams)
	sess.ConfigureExitsWithUDP(nil, dialTCP, dialUDP)
	col = newDCollector(sess, uint64(rc.Seed)^0xF1)
	srv, socksAddr, err := startDProxy(upstreams, col, sess)
	if err != nil {
		return res, err
	}
	wireSessionFlows(sess, srv)
	sess.Ready()
	f.BudgetLimit = automation.BudgetBytes(auto.Budget)

	buildGen := func(d time.Duration, seed int64) genConfig {
		return genConfig{
			Scenario: "mixed", Variant: variant, DurationMs: d.Milliseconds(), Seed: seed,
			EchoTCP: echo.ready.TCP, EchoUDP: echo.ready.UDP,
			SocksAddr: socksAddr, SocksUser: socksUser, SocksPass: socksPass,
		}
	}

	if sc == "idle" {
		if warmup > 0 {
			time.Sleep(warmup)
		}
	} else if warmup > 0 {
		gc := buildGen(warmup, rc.Seed)
		if _, werr := runGenProc(gc, warmup+60*time.Second); werr != nil {
			logf(fmt.Sprintf("  прогрев %s/%s: %v", sc, variant, werr))
		}
	}
	drainDeadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(drainDeadline) && (srv.Active() > 0 || srv.ActiveUDP() > 0 || len(srv.Flows()) > 0) {
		time.Sleep(10 * time.Millisecond)
	}

	// Окно покоя: одинаковой длины Rest (60 с) до и после нагрузки. При
	// коротком масштабе окно сжимается (не больше dur/2 и после пола 500 мс),
	// чтобы окна «начало» и «конец» не перекрывались и не уходили в минус.
	restEff := steadyRestWindow(rc.Rest, dur)
	interval := rc.Sample
	if interval > restEff/3 {
		interval = restEff / 3
	}
	if interval < 50*time.Millisecond {
		interval = 50 * time.Millisecond
	}
	f.RestMs, f.WindowMs = restEff.Milliseconds(), restEff.Milliseconds()
	f.SampleMs = interval.Milliseconds()

	runtime.GC()
	var baseline runtime.MemStats
	runtime.ReadMemStats(&baseline)
	f.LiveBefore = baseline.HeapAlloc
	baseG := runtime.NumGoroutine()
	baseFD := processFDs()
	cStart := sess.LabCounters()
	col.reset(time.Now())
	strippedVars := proxyEnvVars(os.Environ())
	f.GenProxyEnvStripped = len(strippedVars)
	f.GenProxyEnvLeft = len(proxyEnvVars(filterProxyEnv(os.Environ())))

	smp := &steadySampler{}
	cpu0 := processCPU()
	wall0 := time.Now()
	f.WindowBeforeStartMs, f.WindowBeforeEndMs = 0, restEff.Milliseconds()
	var totalSent, totalRecv, totalConns, totalConnsOK, totalErrors, totalVerify, pSent, pRecv, pLost int64
	var p50s, p95s, p99s []float64
	var latN int
	var genErrors int
	var keys []string
	latUnit := "connection+datagram-rtt"

	runMixed := func(d time.Duration, seed int64) genResult {
		gc := buildGen(d, seed)
		gr, gerr := runGenProc(gc, d+90*time.Second)
		if gerr != nil {
			genErrors++
			logf(fmt.Sprintf("  генератор %s/%s: %v", sc, variant, gerr))
			keys = appendErr(keys, "генератор: "+gerr.Error())
		}
		totalSent += gr.BytesSent
		totalRecv += gr.BytesRecv
		totalConns += gr.Conns
		totalConnsOK += gr.ConnsOK
		totalErrors += gr.Errors
		totalVerify += gr.VerifyErrors
		pSent += gr.PacketsSent
		pRecv += gr.PacketsRecv
		pLost += gr.PacketsLost
		for _, k := range gr.ErrorsSample {
			keys = appendErr(keys, k)
		}
		if gr.Latency.N > 0 {
			p50s = append(p50s, gr.Latency.P50Ms)
			p95s = append(p95s, gr.Latency.P95Ms)
			p99s = append(p99s, gr.Latency.P99Ms)
			latN += gr.Latency.N
		}
		return gr
	}

	if sc == "idle" {
		smp.begin(interval, srv, sess, col, f.HelperPID, f.EnginePID)
		time.Sleep(dur)
		beforeEnd, afterStart := idleWindowBounds(dur, restEff)
		f.WindowBeforeStartMs, f.WindowBeforeEndMs = 0, beforeEnd
		f.WindowAfterStartMs, f.WindowAfterEndMs = afterStart, dur.Milliseconds()
	} else {
		// restBefore: покой до нагрузки (окно сравнения «начало»).
		smp.begin(interval, srv, sess, col, f.HelperPID, f.EnginePID)
		time.Sleep(restEff)
		if sc == "long" {
			remaining := dur
			chunkIdx := 0
			for remaining > 0 {
				chunk := fLongChunkMs * time.Millisecond
				if chunk > remaining {
					chunk = remaining
				}
				runMixed(chunk, rc.Seed+int64(chunkIdx))
				chunkIdx++
				remaining -= chunk
				if remaining > 0 {
					pause := time.Duration(float64(fLongPause) * rc.Scale)
					if pause < 100*time.Millisecond {
						pause = 100 * time.Millisecond
					}
					if pause > remaining {
						pause = remaining
					}
					time.Sleep(pause)
					remaining -= pause
				}
			}
			latUnit = "connection+datagram-rtt (среднее по порциям)"
		} else if sc == "mixed" {
			runMixed(dur, rc.Seed)
		} else {
			return res, fmt.Errorf("вариант %s: сценарий %q не поддерживается (только idle, mixed, long)", variant, sc)
		}

		// Дождаться завершения потоков нагрузки до окна «конец».
		dl := time.Now().Add(5 * time.Second)
		for time.Now().Before(dl) && (srv.Active() > 0 || srv.ActiveUDP() > 0 || len(srv.Flows()) > 0) {
			time.Sleep(10 * time.Millisecond)
		}
		// Compare resting windows only after drain and identical GC.
		runtime.GC()
		loadEndMs := time.Since(smp.t0).Milliseconds()
		f.WindowAfterStartMs = loadEndMs
		f.WindowAfterEndMs = loadEndMs + restEff.Milliseconds()
		time.Sleep(restEff)
	}
	wall1 := time.Now()
	cpu1 := processCPU()
	coreSamples, helperSamples, engineSamples, helperErr, engineErr := smp.end()
	var finalMem runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&finalMem)
	f.LiveAfter = finalMem.HeapAlloc
	f.GCCount = finalMem.NumGC - baseline.NumGC
	res.GCCount = f.GCCount
	cEnd := sess.LabCounters()
	wall := wall1.Sub(wall0)
	f.TotalMs = wall.Milliseconds()
	f.Samples = coreSamples
	f.Helper, f.EngineSamples = helperSamples, engineSamples
	f.HelperError, f.EngineError = helperErr, engineErr
	f.Counters = subtractCounters(cStart, cEnd)
	f.Decisions, f.DecisionsTCP, f.DecisionsUDP, _, _, _, _, _ = col.snapshot()
	f.ByPrimary, f.ByReason = col.decisionCounts()
	f.DecisionLatency = col.decisionLatency()

	res.WallMs = wall.Milliseconds()
	res.CPUMs = float64(cpu1-cpu0) / float64(time.Millisecond)
	if wall > 0 {
		res.CPUPct = float64(cpu1-cpu0) / float64(wall) * 100
	}
	res.BytesSent, res.BytesRecv = totalSent, totalRecv
	res.Conns, res.ConnsOK, res.ConnErrors = totalConns, totalConnsOK, totalErrors
	res.VerifyErrors = totalVerify
	res.PacketsSent, res.PacketsRecv, res.PacketsLost = pSent, pRecv, pLost
	res.LatencyN = latN
	if len(p50s) > 0 {
		res.P50Ms, res.P95Ms, res.P99Ms = meanOf(p50s), meanOf(p95s), meanOf(p99s)
	}
	res.LatencyUnit = latUnit
	res.ErrorsSample = keys
	if dur > 0 {
		res.BytesPerSec = float64(res.BytesRecv) / dur.Seconds()
	}

	// Пиковые/конечные значения по сэмплам ядра.
	var maxRSSBytes, maxHeap uint64
	var maxGor int
	var maxFlows int64
	var maxFD int
	for i, s := range coreSamples {
		if s.RSSBytes > maxRSSBytes {
			maxRSSBytes = s.RSSBytes
		}
		if s.HeapAllocBytes > maxHeap {
			maxHeap = s.HeapAllocBytes
		}
		if s.Goroutines > maxGor {
			maxGor = s.Goroutines
		}
		if a := s.ActiveTCP + s.ActiveUDP; a > maxFlows {
			maxFlows = a
		}
		if s.Handles > maxFD {
			maxFD = s.Handles
		}
		if i == len(coreSamples)-1 {
			res.RSSEndBytes = s.RSSBytes
			res.GoroutinesEnd = s.Goroutines
			res.HeapSysBytes = s.HeapSysBytes
			res.SysBytes = s.SysBytes
		}
	}
	res.RSSPeakBytes = maxRSSBytes
	res.HeapAllocPeakBytes = maxHeap
	res.GoroutinesPeak = maxGor
	res.MaxActiveFlows = maxFlows
	res.Switches = 0

	// Останов: srv.Close, Retire, cleanup, движок, echo.
	activeAfterClose, udpAfterClose, flowsAfterClose := srv.Active(), srv.ActiveUDP(), len(srv.Flows())
	stopT0 := time.Now()
	_ = srv.Close()
	srv = nil
	sess.Retire()
	sess = nil
	if cleanup != nil {
		cleanup()
		cleanup = nil
	}
	engine.stop()
	echo.stop()
	echo = nil
	stopMs := time.Since(stopT0).Milliseconds()

	f.FlowsAfterClose = flowsAfterClose
	f.FDsPeak = maxFD
	var gAfter, fdAfter int
	released := false
	releaseNote := ""
	deadline := time.Now().Add(10 * time.Second)
	for {
		runtime.GC()
		gAfter = runtime.NumGoroutine()
		fdAfter = processFDs()
		released, releaseNote = computeReleased(runtime.GOOS, activeAfterClose, udpAfterClose, flowsAfterClose, baseG, gAfter, baseFD, fdAfter)
		if released || !time.Now().Before(deadline) {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	f.Released, f.ReleaseNote = released, releaseNote
	f.GoroutinesBase, f.GoroutinesAfterClose = baseG, gAfter
	f.FDsBase, f.FDsAfterClose, f.FDsPeak = baseFD, fdAfter, maxFD
	f.GenErrors = genErrors

	// ---- окна начала и конца ----
	cBefore := coreWindow(coreSamples, f.WindowBeforeStartMs, f.WindowBeforeEndMs)
	cAfter := coreWindow(coreSamples, f.WindowAfterStartMs, f.WindowAfterEndMs)
	hBefore := roleWindow(helperSamples, f.WindowBeforeStartMs, f.WindowBeforeEndMs)
	hAfter := roleWindow(helperSamples, f.WindowAfterStartMs, f.WindowAfterEndMs)
	eBefore := roleWindow(engineSamples, f.WindowBeforeStartMs, f.WindowBeforeEndMs)
	eAfter := roleWindow(engineSamples, f.WindowAfterStartMs, f.WindowAfterEndMs)

	var growth []Growth
	addGrowth := func(role, metric string, a, b []float64, floor float64) {
		g := growthOf(role, metric, medianOfSamples(a), medianOfSamples(b), floor)
		growth = append(growth, g)
		f.addCheck(fmt.Sprintf("Рост %s/%s между окнами покоя: ≤ +10%% или Δ ≤ пола (%.0f)", role, metric, floor),
			"≤ +10% (или Δ ≤ пола)",
			fmt.Sprintf("начало %.2f → конец %.2f; Δ %+.2f (%+.1f%%)", g.First, g.Last, g.AbsDelta, g.Pct),
			g.Pass == "да")
	}
	// ядро: без сэмплов хотя бы в одном окне рост не считается — FAIL, а не
	// «0→0, да».
	if !windowsUsable(cBefore, cAfter) {
		for _, m := range []string{"RSS МиБ", "handles", "threads", "goroutines"} {
			growth = append(growth, Growth{Role: "ядро", Metric: m, Pass: "нет"})
		}
		f.addCheck("Рост ядра между окнами покоя: окна непусты", "сэмплы в обоих окнах > 0",
			fmt.Sprintf("сэмплов: начало=%d конец=%d (сэмпл=%d мс, окно=%d мс, длительность=%d мс, окна [%d..%d] и [%d..%d])",
				len(cBefore), len(cAfter), interval.Milliseconds(), restEff.Milliseconds(), dur.Milliseconds(),
				f.WindowBeforeStartMs, f.WindowBeforeEndMs, f.WindowAfterStartMs, f.WindowAfterEndMs), false)
	} else {
		addGrowth("ядро", "RSS МиБ", divMB(coreMetric(cBefore, func(s CoreSample) float64 { return float64(s.RSSBytes) })), divMB(coreMetric(cAfter, func(s CoreSample) float64 { return float64(s.RSSBytes) })), 1.0)
		addGrowth("ядро", "handles", coreMetric(cBefore, func(s CoreSample) float64 { return float64(s.Handles) }), coreMetric(cAfter, func(s CoreSample) float64 { return float64(s.Handles) }), 8)
		addGrowth("ядро", "threads", coreMetric(cBefore, func(s CoreSample) float64 { return float64(s.Threads) }), coreMetric(cAfter, func(s CoreSample) float64 { return float64(s.Threads) }), 2)
		addGrowth("ядро", "goroutines", coreMetric(cBefore, func(s CoreSample) float64 { return float64(s.Goroutines) }), coreMetric(cAfter, func(s CoreSample) float64 { return float64(s.Goroutines) }), 2)
	}
	// helper
	if len(hBefore) > 0 && len(hAfter) > 0 {
		addGrowth("helper", "RSS МиБ", divMB(roleMetric(hBefore, func(s RoleSample) float64 { return float64(s.RSSBytes) })), divMB(roleMetric(hAfter, func(s RoleSample) float64 { return float64(s.RSSBytes) })), 1.0)
		addGrowth("helper", "handles", roleMetric(hBefore, func(s RoleSample) float64 { return float64(s.Handles) }), roleMetric(hAfter, func(s RoleSample) float64 { return float64(s.Handles) }), 8)
		addGrowth("helper", "threads", roleMetric(hBefore, func(s RoleSample) float64 { return float64(s.Threads) }), roleMetric(hAfter, func(s RoleSample) float64 { return float64(s.Threads) }), 2)
	} else {
		f.addCheck("Рост helper между окнами покоя", "нет данных helper", fmt.Sprintf("helper-сэмплов до=%d после=%d, ошибка=%q", len(hBefore), len(hAfter), helperErr), false)
	}
	// движок
	if len(eBefore) > 0 && len(eAfter) > 0 {
		addGrowth("движок", "RSS МиБ", divMB(roleMetric(eBefore, func(s RoleSample) float64 { return float64(s.RSSBytes) })), divMB(roleMetric(eAfter, func(s RoleSample) float64 { return float64(s.RSSBytes) })), 1.0)
		addGrowth("движок", "handles", roleMetric(eBefore, func(s RoleSample) float64 { return float64(s.Handles) }), roleMetric(eAfter, func(s RoleSample) float64 { return float64(s.Handles) }), 8)
		addGrowth("движок", "threads", roleMetric(eBefore, func(s RoleSample) float64 { return float64(s.Threads) }), roleMetric(eAfter, func(s RoleSample) float64 { return float64(s.Threads) }), 2)
	} else {
		f.addCheck("Рост движка между окнами покоя", "нет данных движка", fmt.Sprintf("engine-сэмплов до=%d после=%d, ошибка=%q", len(eBefore), len(eAfter), engineErr), false)
	}
	f.Growth = growth

	// ---- проверки ----
	engineOK := f.EnginePID > 0 && (sc == "idle" || (res.BytesRecv > 0 && res.ConnsOK > 0))
	f.addCheck("Реальный движок запущен и передал трафик", "xray/sing-box, SOCKS loopback, есть обмен (кроме idle)",
		fmt.Sprintf("engine=%s version=%q pid=%d socks=%s получено=%d байт, соединений ok=%d", f.Engine, f.EngineVersion, f.EnginePID, f.EngineSocksAddr, res.BytesRecv, res.ConnsOK), engineOK)
	errsTotal := exchangeErrors(res, genErrors)
	f.addCheck("Ошибок обмена нет", "0", fmt.Sprintf("connErrors=%d verifyErrors=%d packetsLost=%d genErrors=%d", res.ConnErrors, res.VerifyErrors, res.PacketsLost, genErrors), errsTotal == 0)
	f.addCheck("Генератор отработал без ошибок запуска (все порции)", "genErrors=0",
		fmt.Sprintf("genErrors=%d (ошибка запуска/завершения порции mixed/long — FAIL)", genErrors), genErrors == 0)
	// Окружение дочернего процесса независимо не читается: это проверка
	// конструкции запуска (filterProxyEnv применён в runGenProc перед exec).
	f.addCheck("Окружение генератора: proxy-переменные вырезаны filterProxyEnv перед exec (по построению, не независимая проверка)", "0 proxy-переменных в cmd.Env",
		fmt.Sprintf("в родительском окружении было=%d; в cmd.Env после фильтра=%d; подключение только к явному SOCKS %s", f.GenProxyEnvStripped, f.GenProxyEnvLeft, socksAddr), f.GenProxyEnvLeft == 0)

	if sc == "idle" {
		f.addCheck("PlanFlow/Decide для idle не вызывался (нет трафика)", "decisions=0", fmt.Sprintf("decisions=%d", f.Decisions), f.Decisions == 0)
	} else {
		proxyDec := f.ByPrimary["proxy"]
		f.addCheck("PlanFlow реально вызывался, потоки идут через proxy (движок)", "decisions>0, primary=proxy для всех",
			fmt.Sprintf("decisions=%d (TCP=%d, UDP=%d); primary=%s; reasons=%s", f.Decisions, f.DecisionsTCP, f.DecisionsUDP, mdMapInt(f.ByPrimary), mdMapInt(f.ByReason)),
			f.Decisions > 0 && proxyDec == f.Decisions)
	}
	dl := f.DecisionLatency
	f.addCheck("Задержка решения PlanFlow p50/p95/p99 (мс)", "бюджет не задан — измерено",
		fmt.Sprintf("N=%d p50=%.4f p95=%.4f p99=%.4f max=%.4f мс", dl.N, dl.P50Ms, dl.P95Ms, dl.P99Ms, dl.MaxMs), dl.N > 0 || sc == "idle")

	// Зависшая аренда/потоки в покое: в окне «конец» и после Close — нули.
	var flowsAfterMax, activeAfterMax, udpAfterMax int64
	for _, s := range cAfter {
		if int64(s.Flows) > flowsAfterMax {
			flowsAfterMax = int64(s.Flows)
		}
		if s.ActiveTCP > activeAfterMax {
			activeAfterMax = s.ActiveTCP
		}
		if s.ActiveUDP > udpAfterMax {
			udpAfterMax = s.ActiveUDP
		}
	}
	f.addCheck("Нет зависших потоков/аренды в покое", "flows=0, active TCP/UDP=0 в окне «конец»",
		fmt.Sprintf("окно «конец»: flows max=%d, activeTCP max=%d, activeUDP max=%d; после Close: active=%d udp=%d flows=%d",
			flowsAfterMax, activeAfterMax, udpAfterMax, activeAfterClose, udpAfterClose, flowsAfterClose),
		len(cAfter) > 0 && flowsAfterMax == 0 && activeAfterMax == 0 && udpAfterMax == 0 && flowsAfterClose == 0 && activeAfterClose == 0 && udpAfterClose == 0)

	// Таблицы: размеры в начале и конце + граница.
	keysBefore := coreMetric(cBefore, func(s CoreSample) float64 { return float64(s.TrackerKeys) })
	keysAfter := coreMetric(cAfter, func(s CoreSample) float64 { return float64(s.TrackerKeys) })
	kb, ka := medianOfSamples(keysBefore), medianOfSamples(keysAfter)
	keysPeak := 0.0
	for _, s := range coreSamples {
		if float64(s.TrackerKeys) > keysPeak {
			keysPeak = float64(s.TrackerKeys)
		}
	}
	f.addCheck("Таблицы ограничены: tracker keys ≤ 1024, flows в покое = 0", "keys ≤ 1024; flows=0",
		fmt.Sprintf("keys: начало %.0f → конец %.0f (пик %.0f); flows в покое: начало max=%.0f, конец max=%d", kb, ka, keysPeak, maxInt64(coreMetric(cBefore, func(s CoreSample) float64 { return float64(s.Flows) })), flowsAfterMax),
		keysPeak <= 1024 && flowsAfterMax == 0)

	// Пробы и служебные байты — из счётчиков сессии (дельта за замер).
	probeBytes := f.Counters.TCPBytes + f.Counters.UDPBytes
	budgetOK := probeBytes <= f.BudgetLimit
	if variant == "G" {
		budgetOK = probeBytes == 0 && f.Counters.Attempts == 0 && f.Counters.QualityRequests == 0 && f.Counters.ScheduledProbes == 0
	}
	f.addCheck("Активные пробы и служебные байты в рамках бюджета", "manual: 0 проб/байт; auto: байты ≤ budget",
		fmt.Sprintf("budget=%d Б; probes: scheduled=%d attempts=%d qualityRequests=%d qualityRuns=%d; bytes TCP=%d UDP=%d",
			f.BudgetLimit, f.Counters.ScheduledProbes, f.Counters.Attempts, f.Counters.QualityRequests, f.Counters.QualityRuns, f.Counters.TCPBytes, f.Counters.UDPBytes),
		budgetOK)

	if sc == "idle" {
		f.addCheck("0 служебных проб за простой", "scheduled=0, attempts=0, qualityRequests=0",
			fmt.Sprintf("scheduled=%d, attempts=%d, qualityRequests=%d, skipped=%d", f.Counters.ScheduledProbes, f.Counters.Attempts, f.Counters.QualityRequests, f.Counters.Skipped),
			f.Counters.ScheduledProbes == 0 && f.Counters.Attempts == 0 && f.Counters.QualityRequests == 0)
		f.addCheck("CPU ядра в простое ≤ 0,1 п.п. (бюджет GO-PLAN, ориентир)", "≤ 0,1 п.п.",
			fmt.Sprintf("за весь простой %.4f п.п. (%d с), медиана сэмплов %.4f, пик %.4f п.п.", res.CPUPct, int64(wall.Seconds()), medianOfSamples(coreMetric(coreSamples[1:], func(s CoreSample) float64 { return s.CPUPct })), maxOf(coreMetric(coreSamples, func(s CoreSample) float64 { return s.CPUPct }))),
			res.CPUPct <= 0.1)
		var rssWin []float64
		if len(cAfter) > 0 {
			rssWin = divMB(coreMetric(cAfter, func(s CoreSample) float64 { return float64(s.RSSBytes) }))
		} else {
			rssWin = divMB(coreMetric(coreSamples, func(s CoreSample) float64 { return float64(s.RSSBytes) }))
		}
		rssMed := medianOfSamples(rssWin)
		f.addCheck("RSS ядра в простое ≤ 15 МиБ (ориентир GO-PLAN для daemon, гипотеза)", "≤ 15 МиБ",
			fmt.Sprintf("медиана окна %.2f МиБ, пик %.2f МиБ (процесс стенда flowproxy+сессия)", rssMed, float64(maxRSSBytes)/1048576),
			rssMed <= 15.0)
	}
	f.addCheck("Освобождение ресурсов после Stop (F/G)", "Released=да; горутины ≤ base+2; handles ≤ base+допуск",
		fmt.Sprintf("released=%v (%s); goroutines %d→%d; handles %d→peak %d→after %d; stop %d мс", f.Released, f.ReleaseNote, f.GoroutinesBase, f.GoroutinesAfterClose, f.FDsBase, f.FDsPeak, f.FDsAfterClose, stopMs),
		f.Released)

	res.F = f
	return res, nil
}

func maxOf(v []float64) float64 {
	m := 0.0
	for i, x := range v {
		if i == 0 || x > m {
			m = x
		}
	}
	return m
}

func divMB(v []float64) []float64 {
	out := make([]float64, len(v))
	for i, x := range v {
		out[i] = x / 1048576
	}
	return out
}
