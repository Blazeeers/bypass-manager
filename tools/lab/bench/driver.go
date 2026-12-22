//go:build lab

package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/component/flowproxy"
)

// ---------- типы результата ----------

type PhaseStats struct {
	DurationMs  int64          `json:"durationMs"`
	BytesSent   int64          `json:"bytesSent"`
	BytesRecv   int64          `json:"bytesRecv"`
	RecvRateBps float64        `json:"recvRateBps"`
	EchoBytes   int64          `json:"echoBytes,omitempty"`
	EchoRateBps float64        `json:"echoRateBps,omitempty"`
	Latency     latencySummary `json:"latency"`
}

// Result — один замер (сценарий × путь × повтор). Все числа — измеренные.
type Result struct {
	Scenario           string          `json:"scenario"`
	Variant            string          `json:"variant"`
	Repeat             int             `json:"repeat"`
	Order              int             `json:"order"`
	DurationMs         int64           `json:"durationMs"`
	WarmupMs           int64           `json:"warmupMs"`
	WallMs             int64           `json:"wallMs"`
	CPUMs              float64         `json:"cpuMs"`
	CPUPct             float64         `json:"cpuPct"`
	RSSPeakBytes       uint64          `json:"rssPeakBytes"`
	RSSEndBytes        uint64          `json:"rssEndBytes"`
	HeapAllocPeakBytes uint64          `json:"heapAllocPeakBytes"`
	HeapSysBytes       uint64          `json:"heapSysBytes"`
	SysBytes           uint64          `json:"sysBytes"`
	GoroutinesPeak     int             `json:"goroutinesPeak"`
	GoroutinesEnd      int             `json:"goroutinesEnd"`
	GCCount            uint32          `json:"gcCount"`
	MaxActiveFlows     int64           `json:"maxActiveFlows"`
	Switches           int             `json:"switches"`
	BytesSent          int64           `json:"bytesSent"`
	BytesRecv          int64           `json:"bytesRecv"`
	BytesPerSec        float64         `json:"bytesPerSec"`
	Conns              int64           `json:"conns"`
	ConnsOK            int64           `json:"connsOk"`
	ConnErrors         int64           `json:"errors"`
	VerifyErrors       int64           `json:"verifyErrors,omitempty"`
	PacketsSent        int64           `json:"packetsSent,omitempty"`
	PacketsRecv        int64           `json:"packetsRecv,omitempty"`
	PacketsLost        int64           `json:"packetsLost,omitempty"`
	LatencyN           int             `json:"latencyN"`
	P50Ms              float64         `json:"p50Ms"`
	P95Ms              float64         `json:"p95Ms"`
	P99Ms              float64         `json:"p99Ms"`
	LatencyUnit        string          `json:"latencyUnit"`
	Phases             []PhaseStats    `json:"phases,omitempty"`
	Analytics          *AnalyticsStats `json:"analytics,omitempty"`
	D                  *DStats         `json:"d,omitempty"`
	E                  *EStats         `json:"e,omitempty"`
	F                  *FStats         `json:"f,omitempty"`
	Restarts           int             `json:"restarts,omitempty"`
	RSSSeriesMB        []float64       `json:"rssSeriesMB,omitempty"`
	ErrorsSample       []string        `json:"errorsSample,omitempty"`
	Note               string          `json:"note,omitempty"`
}

type Stat struct {
	Median float64 `json:"median"`
	Min    float64 `json:"min"`
	Max    float64 `json:"max"`
	Mean   float64 `json:"mean"`
	N      int     `json:"n"`
}

func statOf(vals []float64) Stat {
	if len(vals) == 0 {
		return Stat{}
	}
	s := append([]float64(nil), vals...)
	sort.Float64s(s)
	med := s[len(s)/2]
	if len(s)%2 == 0 {
		med = (s[len(s)/2-1] + s[len(s)/2]) / 2
	}
	sum := 0.0
	for _, v := range s {
		sum += v
	}
	return Stat{Median: med, Min: s[0], Max: s[len(s)-1], Mean: sum / float64(len(s)), N: len(s)}
}

type VariantAgg struct {
	CPUPct         Stat `json:"cpuPct"`
	RSSPeakMB      Stat `json:"rssPeakMB"`
	GoroutinesPeak Stat `json:"goroutinesPeak"`
	BytesPerSec    Stat `json:"bytesPerSec"`
	P50Ms          Stat `json:"p50Ms"`
	P95Ms          Stat `json:"p95Ms"`
	P99Ms          Stat `json:"p99Ms"`
	Errors         Stat `json:"errors"`
	LatencyN       Stat `json:"latencyN"`
	FDsPeak        Stat `json:"fdsPeak"`
	Probes         Stat `json:"probes"`
	ProbeBytes     Stat `json:"probeBytes"`
}

type Verdict struct {
	Check    string `json:"check"`
	Target   string `json:"target"`
	Measured string `json:"measured"`
	Pass     string `json:"pass"` // "да" | "нет" | "н/п"
}

type ScenarioAgg struct {
	Scenario         string                `json:"scenario"`
	Variants         map[string]VariantAgg `json:"variants"`
	DeltaCPU_CminusB Stat                  `json:"deltaCpuCminusB"`
	DeltaCPU_CminusA Stat                  `json:"deltaCpuCminusA"`
	DeltaP50_CminusB Stat                  `json:"deltaP50CminusB"`
	DeltaP95_CminusB Stat                  `json:"deltaP95CminusB"`
	DeltaP99_CminusB Stat                  `json:"deltaP99CminusB"`
	DeltaRSS_CminusB Stat                  `json:"deltaRssMB_CminusB"`
	Verdicts         []Verdict             `json:"verdicts"`
	// Классификатор C по всем повторам сценария (сумма событий по видам).
	ClassifierEvents map[string]int `json:"classifierEventsC,omitempty"`
}

type BenchReport struct {
	Version      int                `json:"version"`
	GeneratedAt  string             `json:"generatedAt"`
	Command      string             `json:"command"`
	GoVersion    string             `json:"goVersion"`
	OS           string             `json:"os"`
	NumCPU       int                `json:"numCPU"`
	Seed         int64              `json:"seed"`
	Scale        float64            `json:"scale"`
	Repeats      int                `json:"repeats"`
	WarmupMs     int64              `json:"warmupMs"`
	Long         bool               `json:"long"`
	Scenarios    []string           `json:"scenarios"`
	Plan         map[string]string  `json:"plan"`
	PlannedSec   map[string]float64 `json:"plannedSec"`
	EffectiveSec map[string]float64 `json:"effectiveSec"`
	Results      []Result           `json:"results"`
	Aggregate    []ScenarioAgg      `json:"aggregate"`
	Variants     map[string]string  `json:"variants"`
	VariantsRun  []string           `json:"variantsRun"`
	Notes        []string           `json:"notes"`
}

type runConfig struct {
	Scale     float64
	Repeats   int
	Warmup    time.Duration
	Seed      int64
	Long      bool
	Variants  []string
	Scenarios []string
	Out, MD   string
	Command   string
	GoVersion string
	OS        string
	NumCPU    int
	StartedAt time.Time
	// §6: длительности/окна и реальный движок для вариантов F/G.
	Steady    bool
	LongDur   time.Duration
	Rest      time.Duration
	Sample    time.Duration
	Engine    string
	EngineBin string
}

// ---------- helper-процессы ----------

func startEchoProc(cfg echoConfig) (*echoProc, error) {
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	cmd := exec.Command(exe, "echo", encodeCfg(cfg))
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	p := &echoProc{cmd: cmd, stdin: stdin, stderr: &bytes.Buffer{}}
	cmd.Stderr = p.stderr
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	p.out = bufio.NewReaderSize(stdout, 64*1024)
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
		var r echoReady
		if jerr := json.Unmarshal([]byte(strings.TrimSpace(l)), &r); jerr != nil || !r.Ready {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
			return nil, fmt.Errorf("echo ready: %q (%s)", strings.TrimSpace(l), p.stderr.String())
		}
		p.ready = r
		return p, nil
	case rerr := <-errCh:
		_ = cmd.Wait()
		return nil, fmt.Errorf("echo ready: %v (%s)", rerr, p.stderr.String())
	case <-time.After(10 * time.Second):
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return nil, errors.New("echo: таймаут готовности")
	}
}

type echoProc struct {
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	out    *bufio.Reader
	stderr *bytes.Buffer
	ready  echoReady
}

// stop закрывает stdin (сигнал остановки), читает итоговую строку статистики.
func (e *echoProc) stop() echoStats {
	_ = e.stdin.Close()
	lineCh := make(chan string, 1)
	errCh := make(chan error, 1)
	go func() {
		l, rerr := e.out.ReadString('\n')
		if rerr != nil {
			errCh <- rerr
			return
		}
		lineCh <- l
	}()
	var st echoStats
	select {
	case l := <-lineCh:
		var wrap struct {
			Stats echoStats `json:"stats"`
		}
		if err := json.Unmarshal([]byte(strings.TrimSpace(l)), &wrap); err == nil {
			st = wrap.Stats
		}
	case <-errCh:
	case <-time.After(20 * time.Second):
		_ = e.cmd.Process.Kill()
	}
	done := make(chan struct{})
	go func() { _ = e.cmd.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		_ = e.cmd.Process.Kill()
		<-done
	}
	return st
}

func startUpstreamProc(cfg upstreamConfig) (*upstreamProc, error) {
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	cmd := exec.Command(exe, "upstream", encodeCfg(cfg))
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	up := &upstreamProc{cmd: cmd, stdin: stdin, stderr: &bytes.Buffer{}}
	cmd.Stderr = up.stderr
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	br := bufio.NewReader(stdout)
	type res struct {
		line string
		err  error
	}
	ch := make(chan res, 1)
	go func() {
		l, rerr := br.ReadString('\n')
		ch <- res{l, rerr}
	}()
	select {
	case r := <-ch:
		if r.err != nil {
			_ = cmd.Wait()
			return nil, fmt.Errorf("upstream ready: %v (%s)", r.err, up.stderr.String())
		}
		var rd upstreamReady
		if err := json.Unmarshal([]byte(strings.TrimSpace(r.line)), &rd); err != nil || !rd.Ready {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
			return nil, fmt.Errorf("upstream ready: %q", strings.TrimSpace(r.line))
		}
		up.addr = rd.Addr
		return up, nil
	case <-time.After(10 * time.Second):
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return nil, errors.New("upstream: таймаут готовности")
	}
}

type upstreamProc struct {
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	addr   string
	stderr *bytes.Buffer
}

func (u *upstreamProc) stop() {
	_ = u.stdin.Close()
	done := make(chan struct{})
	go func() { _ = u.cmd.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		_ = u.cmd.Process.Kill()
		<-done
	}
}

func runGenProc(cfg genConfig, hardTimeout time.Duration) (genResult, error) {
	exe, err := os.Executable()
	if err != nil {
		return genResult{}, err
	}
	cmd := exec.Command(exe, "gen", encodeCfg(cfg))
	// Клиент без proxy-переменных: генератор ходит только на явный SOCKS-адрес.
	cmd.Env = filterProxyEnv(os.Environ())
	var out, ebuf bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &ebuf
	if err := cmd.Start(); err != nil {
		return genResult{}, err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case werr := <-done:
		if werr != nil && out.Len() == 0 {
			return genResult{}, fmt.Errorf("генератор: %v (stderr=%s)", werr, ebuf.String())
		}
	case <-time.After(hardTimeout):
		_ = cmd.Process.Kill()
		<-done
		return genResult{}, fmt.Errorf("генератор не завершился за %s (stderr=%s)", hardTimeout, ebuf.String())
	}
	var res genResult
	if err := json.Unmarshal(bytes.TrimSpace(out.Bytes()), &res); err != nil {
		return genResult{}, fmt.Errorf("разбор вывода генератора: %v (stderr=%s, stdout=%q)", err, ebuf.String(), out.String())
	}
	if res.Fatal != "" {
		return res, fmt.Errorf("генератор: %s", res.Fatal)
	}
	return res, nil
}

// ---------- измеряемый процесс: сервер flowproxy ----------

func startLabServer(upAddr string, an *analytics) (*flowproxy.Server, string, error) {
	opts := flowproxy.ServerOptions{
		Epoch:            func() uint64 { return 1 },
		ListenAddr:       "127.0.0.1:0",
		Username:         socksUser,
		Password:         socksPass,
		Upstreams:        map[string]flowproxy.UpstreamConfig{"direct": {Tag: "direct", Addr: upAddr, Username: upUser, Password: upPass}},
		MaxTCP:           512,
		HandshakeTimeout: 5 * time.Second,
		UDPIdleSeconds:   120,
		// Фиксированное решение: один разрешённый выход, без аналитики и проб.
		Decide: func(req flowproxy.Request) flowproxy.RouteDecision {
			return flowproxy.RouteDecision{
				Primary:        "direct",
				Allowed:        []string{"direct"},
				Reason:         "lab-fixed",
				Confidence:     1,
				PolicyRevision: "lab-1",
				Scope:          "lab",
				Generation:     1,
			}
		},
	}
	if an != nil {
		opts.OnEvent = an.onEvent
	}
	srv, err := flowproxy.NewServer(opts)
	if err != nil {
		return nil, "", err
	}
	addr, err := srv.Listen()
	if err != nil {
		_ = srv.Close()
		return nil, "", err
	}
	return srv, addr, nil
}

// ---------- сэмплер ресурсов измеряемого процесса ----------

type samplerSnap struct {
	peakRSS, endRSS        uint64
	peakHeapAlloc          uint64
	heapSys, sys           uint64
	peakGoroutines, endGor int
	gcStart, gcEnd         uint32
	maxActiveFlows         int64
	peakFDs, endFDs        int
}

type sampler struct {
	mu             sync.Mutex
	stop, done     chan struct{}
	server         *flowproxy.Server
	peakRSS        uint64
	endRSS         uint64
	peakHeapAlloc  uint64
	endHeapAlloc   uint64
	heapSys        uint64
	sys            uint64
	peakGoroutines int
	endGoroutines  int
	gcStart        uint32
	gcEnd          uint32
	maxActiveFlows int64
	peakFDs        int
	endFDs         int
}

func (s *sampler) begin(srv *flowproxy.Server) {
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	rss := processRSS()
	g := runtime.NumGoroutine()
	fd := processFDs()
	s.mu.Lock()
	s.server = srv
	s.stop = make(chan struct{})
	s.done = make(chan struct{})
	s.peakRSS, s.endRSS = rss, rss
	s.peakHeapAlloc, s.endHeapAlloc = ms.HeapAlloc, ms.HeapAlloc
	s.heapSys, s.sys = ms.HeapSys, ms.Sys
	s.peakGoroutines, s.endGoroutines = g, g
	s.gcStart, s.gcEnd = ms.NumGC, ms.NumGC
	s.maxActiveFlows = 0
	s.peakFDs, s.endFDs = fd, fd
	s.mu.Unlock()
	go s.loop()
}

func (s *sampler) loop() {
	defer close(s.done)
	t := time.NewTicker(100 * time.Millisecond)
	defer t.Stop()
	var ms runtime.MemStats
	for {
		select {
		case <-s.stop:
			runtime.ReadMemStats(&ms)
			rss := processRSS()
			g := runtime.NumGoroutine()
			fd := processFDs()
			s.mu.Lock()
			s.endRSS, s.endHeapAlloc, s.endGoroutines, s.gcEnd = rss, ms.HeapAlloc, g, ms.NumGC
			s.endFDs = fd
			if rss > s.peakRSS {
				s.peakRSS = rss
			}
			if ms.HeapAlloc > s.peakHeapAlloc {
				s.peakHeapAlloc = ms.HeapAlloc
			}
			if fd >= 0 && (s.peakFDs < 0 || fd > s.peakFDs) {
				s.peakFDs = fd
			}
			s.mu.Unlock()
			return
		case <-t.C:
			runtime.ReadMemStats(&ms)
			rss := processRSS()
			g := runtime.NumGoroutine()
			fd := processFDs()
			s.mu.Lock()
			srv := s.server
			s.mu.Unlock()
			var act int64
			if srv != nil {
				act = srv.Active() + srv.ActiveUDP()
			}
			s.mu.Lock()
			if rss > s.peakRSS {
				s.peakRSS = rss
			}
			if ms.HeapAlloc > s.peakHeapAlloc {
				s.peakHeapAlloc = ms.HeapAlloc
			}
			if ms.HeapSys > s.heapSys {
				s.heapSys = ms.HeapSys
			}
			if ms.Sys > s.sys {
				s.sys = ms.Sys
			}
			if g > s.peakGoroutines {
				s.peakGoroutines = g
			}
			if act > s.maxActiveFlows {
				s.maxActiveFlows = act
			}
			if fd >= 0 && (s.peakFDs < 0 || fd > s.peakFDs) {
				s.peakFDs = fd
			}
			s.mu.Unlock()
		}
	}
}

func (s *sampler) end() samplerSnap {
	close(s.stop)
	<-s.done
	s.mu.Lock()
	defer s.mu.Unlock()
	return samplerSnap{
		peakRSS: s.peakRSS, endRSS: s.endRSS,
		peakHeapAlloc: s.peakHeapAlloc, heapSys: s.heapSys, sys: s.sys,
		peakGoroutines: s.peakGoroutines, endGor: s.endGoroutines,
		gcStart: s.gcStart, gcEnd: s.gcEnd, maxActiveFlows: s.maxActiveFlows,
		peakFDs: s.peakFDs, endFDs: s.endFDs,
	}
}

func (s *sampler) currentRSS() uint64 {
	s.mu.Lock()
	v := s.peakRSS
	s.mu.Unlock()
	return v
}

// ---------- измерение ----------

func throttlePhaseMs(scale float64) (int64, int64) {
	p1 := int64(float64(throttlePhase1Ms) * scale)
	if p1 < 100 {
		p1 = 100
	}
	p2 := int64(float64(throttlePhase2Ms) * scale)
	if p2 < 100 {
		p2 = 100
	}
	return p1, p2
}

func measure(rc runConfig, spec scenarioSpec, variant string, repeat, order int, logf func(string)) (Result, error) {
	if variant == "D" {
		return measureD(rc, spec, repeat, order, logf)
	}
	if variant == "E" {
		return measureE(rc, spec, repeat, order, logf)
	}
	if variant == "F" || variant == "G" {
		return measureF(rc, spec, variant, repeat, order, logf)
	}
	sc := spec.Name
	dur := rc.duration(spec)
	warmup := rc.Warmup
	res := Result{Scenario: sc, Variant: variant, Repeat: repeat, Order: order, DurationMs: dur.Milliseconds(), WarmupMs: warmup.Milliseconds()}

	newEcho := func() (*echoProc, error) {
		ec := echoConfig{TCPListeners: 4}
		if sc == "throttle" {
			ec.Throttle = true
			ec.Phase1Ms, ec.Phase2Ms = throttlePhaseMs(rc.Scale)
			ec.Rate1Bps, ec.Rate2Bps = throttleRate1, throttleRate2
		}
		return startEchoProc(ec)
	}
	echo, err := newEcho()
	if err != nil {
		return res, err
	}
	defer func() {
		if echo != nil {
			echo.stop()
		}
	}()

	var up *upstreamProc
	if variant != "A" {
		up, err = startUpstreamProc(upstreamConfig{User: upUser, Pass: upPass})
		if err != nil {
			return res, err
		}
		defer up.stop()
	}
	if sc == "long" {
		return measureLong(rc, spec, variant, repeat, order, echo, up, res)
	}

	var srv *flowproxy.Server
	var an *analytics
	socksAddr := ""
	if variant != "A" {
		if variant == "C" {
			an = newAnalytics(nil, sc)
		}
		srv, socksAddr, err = startLabServer(up.addr, an)
		if err != nil {
			return res, err
		}
		if an != nil {
			an.srv = srv
			an.startTicker()
		}
		defer func() {
			if an != nil {
				an.stopTicker()
			}
			if srv != nil {
				_ = srv.Close()
			}
		}()
	}

	buildGen := func(d time.Duration, measured bool) genConfig {
		gc := genConfig{Scenario: sc, Variant: variant, DurationMs: d.Milliseconds(), Seed: rc.Seed, EchoTCP: echo.ready.TCP, EchoUDP: echo.ready.UDP}
		if variant != "A" {
			gc.SocksAddr, gc.SocksUser, gc.SocksPass = socksAddr, socksUser, socksPass
		}
		switch sc {
		case "browser":
			gc.Rate, gc.Size, gc.MaxInFlight = browserRate, browserSize, browserMaxInFlight
		case "massConnect":
			gc.Rate, gc.Size, gc.MaxInFlight = massRate, massSize, massMaxInFlight
		case "game":
			gc.Rate, gc.Size = gameRate, gameSize
		case "video":
			gc.RateBps, gc.ChunkSize, gc.Window = videoRateBps, videoChunk, videoWindow
			gc.BurstMs, gc.PauseMs = videoBurstMs, videoPauseMs
			gc.MaxChunks = int(float64(videoRateBps)*float64(d.Milliseconds())/1000/float64(videoChunk)) + 4096
		case "bulk":
			gc.RateBps, gc.ChunkSize, gc.Window = bulkBps, bulkChunk, bulkWindow
			gc.MaxChunks = int(float64(bulkBps)*float64(d.Milliseconds())/1000/float64(bulkChunk)) + 16
		case "throttle":
			gc.ChunkSize, gc.Window = throttleChunk, throttleWindow
			if measured {
				gc.Phase1Ms, gc.Phase2Ms = throttlePhaseMs(rc.Scale)
			} else {
				gc.Phase1Ms = d.Milliseconds() / 2
				gc.Phase2Ms = d.Milliseconds() - gc.Phase1Ms
			}
			gc.MaxChunks = 1 << 20
		}
		return gc
	}

	// Прогрев: те же параметры генератора, отдельный запуск; результаты отбрасываются.
	if sc == "idle" {
		if warmup > 0 {
			time.Sleep(warmup)
		}
	} else if warmup > 0 {
		if _, werr := runGenProc(buildGen(warmup, false), warmup+30*time.Second); werr != nil {
			logf(fmt.Sprintf("  прогрев %s/%s: %v", sc, variant, werr))
		}
	}
	if srv != nil {
		dl := time.Now().Add(3 * time.Second)
		for time.Now().Before(dl) && (srv.Active() > 0 || len(srv.Flows()) > 0) {
			time.Sleep(5 * time.Millisecond)
		}
	}
	if an != nil {
		an.reset()
	}
	if sc == "throttle" {
		// Свежий лимитер: расписание фаз начинается с первого байта измерения.
		echo.stop()
		echo, err = newEcho()
		if err != nil {
			return res, err
		}
	}

	var genRes genResult
	smp := &sampler{}
	smp.begin(srv)
	cpu0 := processCPU()
	wall0 := time.Now()
	if sc == "idle" {
		time.Sleep(dur)
	} else {
		genRes, err = runGenProc(buildGen(dur, true), dur+30*time.Second)
		if err != nil {
			logf(fmt.Sprintf("  генератор %s/%s: %v", sc, variant, err))
			res.Note = err.Error()
		}
	}
	wall1 := time.Now()
	cpu1 := processCPU()
	snap := smp.end()
	if an != nil {
		// Дать серверу доставить хвостовые события закрытия потоков (FlowClose).
		time.Sleep(30 * time.Millisecond)
		an.enabled.Store(false)
		res.Analytics = an.summary(time.Now(), 30*time.Second)
	}

	// Останов внешних helper-процессов; статистика эха нужна для throttle.
	st := echo.stop()
	echo = nil

	wall := wall1.Sub(wall0)
	res.WallMs = wall.Milliseconds()
	res.CPUMs = float64(cpu1-cpu0) / float64(time.Millisecond)
	if wall > 0 {
		res.CPUPct = float64(cpu1-cpu0) / float64(wall) * 100
	}
	res.RSSPeakBytes, res.RSSEndBytes = snap.peakRSS, snap.endRSS
	res.HeapAllocPeakBytes, res.HeapSysBytes, res.SysBytes = snap.peakHeapAlloc, snap.heapSys, snap.sys
	res.GoroutinesPeak, res.GoroutinesEnd = snap.peakGoroutines, snap.endGor
	res.GCCount = snap.gcEnd - snap.gcStart
	res.MaxActiveFlows = snap.maxActiveFlows
	// Решение фиксировано (один разрешённый выход): переключений пути нет.
	res.Switches = 0

	res.BytesSent, res.BytesRecv = genRes.BytesSent, genRes.BytesRecv
	res.Conns, res.ConnsOK, res.ConnErrors = genRes.Conns, genRes.ConnsOK, genRes.Errors
	res.VerifyErrors = genRes.VerifyErrors
	res.PacketsSent, res.PacketsRecv, res.PacketsLost = genRes.PacketsSent, genRes.PacketsRecv, genRes.PacketsLost
	res.LatencyN = genRes.Latency.N
	res.P50Ms, res.P95Ms, res.P99Ms = genRes.Latency.P50Ms, genRes.Latency.P95Ms, genRes.Latency.P99Ms
	res.LatencyUnit = genRes.LatencyUnit
	res.ErrorsSample = genRes.ErrorsSample
	if dur > 0 {
		res.BytesPerSec = float64(res.BytesRecv) / dur.Seconds()
	}
	if sc == "throttle" {
		p1, p2 := throttlePhaseMs(rc.Scale)
		phases := make([]PhaseStats, 2)
		durs := []int64{p1, p2}
		for i := 0; i < 2; i++ {
			phases[i].DurationMs = durs[i]
			phases[i].EchoBytes = st.PhaseBytes[i]
			phases[i].EchoRateBps = float64(st.PhaseBytes[i]) / (float64(durs[i]) / 1000)
			if i < len(genRes.Phases) {
				gp := genRes.Phases[i]
				phases[i].BytesSent, phases[i].BytesRecv = gp.BytesSent, gp.BytesRecv
				phases[i].Latency = gp.Latency
				if gp.DurationMs > 0 {
					phases[i].RecvRateBps = float64(gp.BytesRecv) / (float64(gp.DurationMs) / 1000)
				}
			}
		}
		res.Phases = phases
		res.Note = appendNote(res.Note, "latency-поля записи — фаза 1; по фазам см. phases")
	}
	return res, nil
}

func appendNote(note, s string) string {
	if note == "" {
		return s
	}
	return note + "; " + s
}

// measureLong — циклы Start/Stop: сервер B/C создаётся и закрывается в каждом
// цикле, наблюдения C очищаются; RSS после каждого Stop пишется в ряд.
func measureLong(rc runConfig, spec scenarioSpec, variant string, repeat, order int, echo *echoProc, up *upstreamProc, res Result) (Result, error) {
	dur := rc.duration(spec)
	activeMs := int64(float64(longActiveMs) * rc.Scale)
	if activeMs < 200 {
		activeMs = 200
	}
	pauseMs := int64(float64(longPauseMs) * rc.Scale)
	if pauseMs < 50 {
		pauseMs = 50
	}
	cycle := time.Duration(activeMs+pauseMs) * time.Millisecond
	cycles := int(dur / cycle)
	if cycles < 1 {
		cycles = 1
	}

	smp := &sampler{}
	smp.begin(nil)
	wall0 := time.Now()
	cpu0 := processCPU()

	var an *analytics
	var srv *flowproxy.Server
	var socksAddr string
	var totalSent, totalRecv int64
	var p50s, p95s, p99s []float64
	var rssSeries []float64
	var restarts int
	var lastErr error
	var err error

	for c := 0; c < cycles; c++ {
		// Start
		if variant != "A" {
			if an == nil && variant == "C" {
				an = newAnalytics(nil, "long")
				an.startTicker()
				defer an.stopTicker()
			}
			srv, socksAddr, err = startLabServer(up.addr, an)
			if err != nil {
				lastErr = err
				break
			}
			if an != nil {
				an.srv = srv
				an.reset()
			}
		}
		restarts++
		gc := genConfig{Scenario: "browser", Variant: variant, DurationMs: activeMs, Seed: rc.Seed + int64(c), EchoTCP: echo.ready.TCP, EchoUDP: echo.ready.UDP, Rate: longRate, Size: longSize, MaxInFlight: 32}
		if variant != "A" {
			gc.SocksAddr, gc.SocksUser, gc.SocksPass = socksAddr, socksUser, socksPass
		}
		gr, gerr := runGenProc(gc, time.Duration(activeMs)*time.Millisecond+30*time.Second)
		if gerr != nil {
			lastErr = gerr
		} else {
			totalSent += gr.BytesSent
			totalRecv += gr.BytesRecv
			if gr.Latency.N > 0 {
				p50s = append(p50s, gr.Latency.P50Ms)
				p95s = append(p95s, gr.Latency.P95Ms)
				p99s = append(p99s, gr.Latency.P99Ms)
			}
		}
		res.Conns += gr.Conns
		res.ConnsOK += gr.ConnsOK
		res.ConnErrors += gr.Errors
		res.VerifyErrors += gr.VerifyErrors
		// Stop и очистка
		if variant != "A" && srv != nil {
			if an != nil {
				an.enabled.Store(false)
			}
			_ = srv.Close()
			srv = nil
		}
		time.Sleep(time.Duration(pauseMs) * time.Millisecond)
		rssSeries = append(rssSeries, float64(processRSS())/1048576)
	}
	if srv != nil {
		_ = srv.Close()
	}
	wall1 := time.Now()
	cpu1 := processCPU()
	snap := smp.end()

	wall := wall1.Sub(wall0)
	res.WallMs = wall.Milliseconds()
	res.CPUMs = float64(cpu1-cpu0) / float64(time.Millisecond)
	if wall > 0 {
		res.CPUPct = float64(cpu1-cpu0) / float64(wall) * 100
	}
	res.RSSPeakBytes, res.RSSEndBytes = snap.peakRSS, snap.endRSS
	res.HeapAllocPeakBytes, res.HeapSysBytes, res.SysBytes = snap.peakHeapAlloc, snap.heapSys, snap.sys
	res.GoroutinesPeak, res.GoroutinesEnd = snap.peakGoroutines, snap.endGor
	res.GCCount = snap.gcEnd - snap.gcStart
	res.BytesSent, res.BytesRecv = totalSent, totalRecv
	if dur > 0 {
		res.BytesPerSec = float64(totalRecv) / dur.Seconds()
	}
	res.Restarts = restarts
	res.RSSSeriesMB = rssSeries
	res.LatencyN = len(p50s)
	if len(p50s) > 0 {
		res.P50Ms, res.P95Ms, res.P99Ms = meanOf(p50s), meanOf(p95s), meanOf(p99s)
	}
	res.LatencyUnit = "connection (среднее по циклам)"
	if an != nil {
		res.Analytics = an.summary(time.Now(), 30*time.Second)
	}
	if lastErr != nil {
		res.ErrorsSample = appendErr(res.ErrorsSample, lastErr.Error())
	}
	return res, nil
}

func meanOf(v []float64) float64 {
	if len(v) == 0 {
		return 0
	}
	s := 0.0
	for _, x := range v {
		s += x
	}
	return s / float64(len(v))
}

// ---------- прогон всех сценариев ----------

func rotate(base []string, k int) []string {
	k %= len(base)
	out := append([]string(nil), base[k:]...)
	return append(out, base[:k]...)
}

func runAll(rc runConfig, logf func(string)) (*BenchReport, error) {
	rep := &BenchReport{
		Version: 1, GeneratedAt: time.Now().Format(time.RFC3339), Command: rc.Command,
		GoVersion: rc.GoVersion, OS: rc.OS, NumCPU: rc.NumCPU, Seed: rc.Seed,
		Scale: rc.Scale, Repeats: rc.Repeats, WarmupMs: rc.Warmup.Milliseconds(), Long: rc.Long,
		Plan: map[string]string{}, PlannedSec: map[string]float64{}, EffectiveSec: map[string]float64{},
		Variants: map[string]string{
			"A": "нативный прямой путь (TCP/UDP эхо), измеряемый процесс простаивает",
			"B": "flowproxy.Server с фиксированным Decide (один разрешённый выход), без аналитики и проб",
			"C": "B + пассивная аналитика: OnEvent, снимки Flows() по таймеру, quality.Tracker.OnBytesOnce/OnDemand/Tick, Classifier.Evaluate; активных проб нет",
			"D": "реальная AdaptiveSession (PlanFlow) + flowproxy, два независимых приёмника echoA/echoB, замедление выхода A и резерв alt-b, активные HTTPS-пробы, счётчики проб/пропусков и освобождение ресурсов",
			"E": "§4 lowrate: реальная AdaptiveSession (PlanFlow, StarterClassifierConfig) + flowproxy, выход A (малый RTT, серверный лимитер 1МиБ/с→1024 Б/с→восстановление), выход B (RTT +60 мс, нормальная скорость), ручной режим, простой/малый поток и управляемые UDP-последовательности нумерованных пакетов",
			"F": "§6 existing_proxy, автоматический режим: flowproxy + реальная AdaptiveSession (PlanFlow, automation automatic) + реальный движок xray/sing-box как локальный SOCKS-выход на 127.0.0.1; клиенты без proxy-переменных; сэмплинг каждые 5 с (ядро/helper/движок), сравнение начала и конца после равных периодов покоя",
			"G": "§6 existing_proxy, ручной режим: то же, что F, но automation manual (маршрут proxy зафиксирован, активные пробы запрещены); сравнение с F при одинаковых seed/нагрузке/движке",
		},
		VariantsRun: rc.Variants,
	}
	if len(rep.VariantsRun) == 0 {
		rep.VariantsRun = []string{"A", "B", "C"}
	}
	for _, name := range rc.Scenarios {
		spec, _ := specByName(name)
		rep.Scenarios = append(rep.Scenarios, name)
		rep.Plan[name] = spec.Load
		rep.PlannedSec[name] = spec.PlanSec
		rep.EffectiveSec[name] = rc.duration(spec).Seconds()
	}
	base := rep.VariantsRun
	var cooldownNotes []string
	for _, name := range rc.Scenarios {
		spec, _ := specByName(name)
		scBase := base
		if spec.DOnly {
			scBase = []string{"D"}
		}
		if spec.EOnly {
			scBase = []string{"E"}
		}
		for repIdx := 0; repIdx < rc.Repeats; repIdx++ {
			order := rotate(scBase, repIdx)
			for oi, v := range order {
				if name == "massConnect" {
					// Остывание перед КАЖДЫМ замером (включая первый повтор
					// и каждый вариант): за один замер копится до ~24 тыс.
					// портов TIME_WAIT, и многовариантный повтор иначе
					// исчерпывает эфемерные порты Windows (WSAEADDRINUSE).
					// Ожидание идёт вне замера.
					waitTimeWaitBelow(massConnectTimeWaitLimit, 3*time.Minute, 0, func(msg string) {
						line := fmt.Sprintf("massConnect: остывание перед замером (вариант %s, повтор %d): %s", v, repIdx+1, msg)
						logf(line)
						cooldownNotes = append(cooldownNotes, line)
					})
				}
				logf(fmt.Sprintf("измерение scenario=%s variant=%s repeat=%d/%d порядок=%d длительность=%s", name, v, repIdx+1, rc.Repeats, oi+1, rc.duration(spec)))
				res, err := measure(rc, spec, v, repIdx+1, oi+1, logf)
				if err != nil {
					logf(fmt.Sprintf("  ОШИБКА %s/%s: %v", name, v, err))
					res.Scenario, res.Variant, res.Repeat, res.Order = name, v, repIdx+1, oi+1
					res.DurationMs = rc.duration(spec).Milliseconds()
					res.Note = appendNote(res.Note, "ошибка измерения: "+err.Error())
				}
				rep.Results = append(rep.Results, res)
				logf(fmt.Sprintf("  -> cpu=%.3f п.п. rssPeak=%.1fМБ goroutinesPeak=%d bytes/s=%.0f p50=%.3fмс p95=%.3fмс p99=%.3fмс wall=%dмс",
					res.CPUPct, float64(res.RSSPeakBytes)/1048576, res.GoroutinesPeak, res.BytesPerSec, res.P50Ms, res.P95Ms, res.P99Ms, res.WallMs))
			}
		}
	}
	rep.Aggregate = aggregateResults(rep)
	rep.Notes = append(defaultNotes(rc), cooldownNotes...)
	return rep, nil
}

func defaultNotes(rc runConfig) []string {
	notes := []string{
		"Все числа в отчёте — измеренные значения; целевые цифры плана в результаты не подставляются.",
		"CPU = процессорное время измеряемого процесса (user+kernel, GetProcessTimes на Windows / getrusage на Linux) / время стены × 100% на одно логическое ядро. Для A измеряемый процесс — сам стенд без relay (нативный прямой путь), поэтому его CPU ≈ фон процесса.",
		"Генератор, echo-приёмник и локальная заглушка служебного SOCKS5-входа работают в отдельных процессах и в CPU/RSS измеряемого процесса не входят.",
		"RSS — рабочий набор процесса (GetProcessMemoryInfo на Windows, /proc/self/statm на Linux); heap — runtime.MemStats (HeapAlloc пик, HeapSys, Sys), goroutines — runtime.NumGoroutine (пик по выборке 100 мс).",
		"p50/p95/p99 — линейная интерполяция по резервуарной выборке (до 200 000 значений на поток; для throttle — отдельные выборки на фазу).",
	}
	dRun := false
	fRun := false
	for _, v := range rc.Variants {
		if v == "D" {
			dRun = true
		}
		if v == "F" || v == "G" {
			fRun = true
		}
	}
	if len(rc.Variants) == 1 && rc.Variants[0] == "E" {
		notes = append(notes, "Вариант E (сценарий lowrate, §4): loopback-стенд с двумя выходами. Выход A (прямой путь) — малый RTT и серверный лимитер echo на 1 МиБ/с, затем 1024 Б/с (фаза восстановления возвращает 1 МиБ/с); выход B (proxy) — задержка CONNECT +60 мс и нормальная скорость. Классификатор — реальный quality.Classifier с единой конфигурацией StarterClassifierConfig (окна 5 с, 3 плохих окна, min 30 с между переключениями, 3 хороших окна восстановления), PlanFlow — реальный AdaptiveSession. Проверяются авто-режим, ручной режим, простой/малый поток, восстановление и управляемые UDP-последовательности (udpresponder с известными номерами).")
		notes = append(notes, "Вариант E: это не реальные VPN-движки и не полевая сеть РФ; RTT выхода B и ограничение скорости выхода A эмулируются на серверных заглушках loopback.")
	} else if fRun && !dRun {
		notes = append(notes, "Варианты F/G (§6, existing_proxy): measured process = стенд (flowproxy + реальная AdaptiveSession.PlanFlow); выход proxy — отдельный процесс реального движка xray или sing-box, запущенный стендом на свободном loopback-порту (SOCKS5 с логином/паролем). Генератор, echo-приёмник и движок — отдельные процессы: в CPU/RSS ядра они не входят и измеряются отдельно (helper = echo-приёмник стенда; произвольного product-helper в existing_proxy нет; продукт-helper и TUN относятся к split/full — BLOCKED локально, WILL RUN на одноразовой VM).")
		notes = append(notes, "Варианты F/G: F — автоматический режим (automation automatic, unknown_destinations=default_path, default_path=proxy; PlanFlow вызывается на каждый поток), G — ручной (automation manual, default_path=proxy, активные пробы запрещены). Клиент-генератор запускается без proxy-переменных окружения и подключается только к явному локальному SOCKS-адресу. Сэмплинг ресурсов — раз в Sample (по умолчанию 5 с): core (процесс стенда: CPU в долях ядра по дельтам процессного времени, RSS, heap runtime.MemStats, goroutines, handles, threads, таблицы flowproxy/tracker, пробы и служебные байты), helper (echo) и engine (движок) по PID. Сравнение — медианы первого и последнего окна покоя одинаковой длины Rest (по умолчанию 60 с); рост >10% при значимой абсолютной дельте — FAIL (повод для анализа и повтора), зависшие потоки/аренда в покое — FAIL.")
		notes = append(notes, "Варианты F/G: движки loopback-only (локальный SOCKS-выход на 127.0.0.1, цели — echo-приёмники на 127.0.0.1); внешние сайты и полевая сеть не проверяются. Бюджеты: CPU ядра в простое ≤0,1 п.п. и RSS в простое ≤15 МиБ — ориентиры GO-PLAN.md (гипотезы, для daemon; здесь применены к процессу стенда и подписаны), лимит диагностических загрузок — automation.Budget (balanced = 10 МиБ за скользящий час); для manual-режима активные пробы и служебные байты = 0.")
	} else if !dRun && !fRun {
		notes = append(notes, "Переключений пути (switches) в стенде нет: Decide фиксирован и возвращает один разрешённый выход. Для C счётчики probes=0 и cacheWrites=0 — активных проб и кеша в стенде нет по построению.")
	} else {
		notes = append(notes, "A/B/C: Decide фиксирован, переключений пути нет (для C probes=0 и cacheWrites=0 — активных проб и кеша нет по построению).")
		notes = append(notes, "Вариант D: Decide — обёртка production-фильтра Avoid/Strict вокруг реального AdaptiveSession.PlanFlow; выход A (proxy) ведёт на echoA, кандидат alt-b — на независимый echoB (переписывание адресов в заглушке входа). В сценарии failover у выхода A фазовый лимитер target→client (1 МиБ/с, затем 8 КиБ/с); пассивный классификатор фиксирует деградацию, legacy-сравнение HTTPS-проб переключает новые потоки на alt-b. В простое (idle) автоматика manual с passive=false: планировщик проб не создаётся, пробы и пропуски не начисляются.")
		notes = append(notes, "Вариант D: Released = ActiveAfter==0 && UDPAfter==0 && FlowsAfterClose==0 && GoroutinesAfterClose<=GoroutinesBase+2 && FDsAfterClose<=FDsBase+допуск (Windows: GetProcessHandleCount включает handles потоков runtime, допуск 128; Linux: +2). Goroutines/FD снимаются после runtime.GC() с ожиданием до 10 с (Retire ждёт завершения compare-пробы до 6 с).")
	}
	if rc.Scale != 1 {
		notes = append(notes, fmt.Sprintf("Прогон выполнен в масштабе scale=%g: длительности сценариев и прогрев сокращены относительно плана, окна классификатора (5 с) и 60 с фаз throttle в таком прогоне могут не успевать сформироваться — это отражено в вердиктах (н/п).", rc.Scale))
	}
	if rc.Steady {
		notes = append(notes, "Включён пресет -steady (§6): idle 600 с, mixed 900 с (смешанный TCP/UDP), long 3600 с для вариантов F/G; фактические длительности — в колонке «Факт. длительность замера».")
	}
	if rc.LongDur > 0 {
		notes = append(notes, fmt.Sprintf("Длительность сценария long переопределена флагом -long-dur: %s.", rc.LongDur))
	}
	if rc.Warmup != 10*time.Second {
		notes = append(notes, fmt.Sprintf("Прогрев в этом прогоне %s (по умолчанию 10 с).", rc.Warmup))
	}
	if runtime.GOOS == "windows" {
		minSec := 0.0
		for _, sc := range rc.Scenarios {
			spec, _ := specByName(sc)
			if sc == "idle" || sc == "long" {
				continue
			}
			d := rc.duration(spec).Seconds()
			if minSec == 0 || d < minSec {
				minSec = d
			}
		}
		if minSec > 0 {
			notes = append(notes, fmt.Sprintf("Точность процессорного времени: на Windows учёт идёт квантами ≈15,6 мс, поэтому на самом коротком замере этого прогона (%.2f с) один квант = %.2f п.п., и разница C−B на масштабированных коротких замерах шумная (видно по разбросу min..max в сырых повторах). На полных длительностях 30–120 с квант = 0,013–0,052 п.п.; для достоверной цены аналитики нужен полный прогон.", minSec, 15.625/(minSec*1000)*100))
		}
		notes = append(notes, "Измерение задержек генератором использует QueryPerformanceCounter (монотонное время): time.Now() на этой машине имеет шаг ≈0,5 мс и для RTT долей миллисекунды не годится.")
	}
	return notes
}

// ---------- агрегат и вердикты ----------

func aggregateResults(rep *BenchReport) []ScenarioAgg {
	var out []ScenarioAgg
	for _, sc := range rep.Scenarios {
		sa := ScenarioAgg{Scenario: sc, Variants: map[string]VariantAgg{}, ClassifierEvents: map[string]int{}}
		byVar := map[string][]Result{}
		index := map[string]map[int]Result{}
		for _, r := range rep.Results {
			if r.Scenario != sc {
				continue
			}
			byVar[r.Variant] = append(byVar[r.Variant], r)
			if index[r.Variant] == nil {
				index[r.Variant] = map[int]Result{}
			}
			index[r.Variant][r.Repeat] = r
			if r.Variant == "C" && r.Analytics != nil {
				for k, n := range r.Analytics.Events {
					sa.ClassifierEvents[k] += n
				}
			}
		}
		for _, v := range reportVariants(rep) {
			rs := byVar[v]
			if len(rs) == 0 {
				continue
			}
			var cpu, rss, gor, bps, p50, p95, p99, errs, latN, fds, probes, probeBytes []float64
			for _, r := range rs {
				cpu = append(cpu, r.CPUPct)
				rss = append(rss, float64(r.RSSPeakBytes)/1048576)
				gor = append(gor, float64(r.GoroutinesPeak))
				bps = append(bps, r.BytesPerSec)
				p50 = append(p50, r.P50Ms)
				p95 = append(p95, r.P95Ms)
				p99 = append(p99, r.P99Ms)
				errs = append(errs, float64(r.ConnErrors+r.PacketsLost))
				latN = append(latN, float64(r.LatencyN))
				if r.D != nil {
					fds = append(fds, float64(r.D.FDsPeak))
					probes = append(probes, float64(r.D.Counters.Attempts))
					probeBytes = append(probeBytes, float64(r.D.Counters.TCPBytes+r.D.Counters.UDPBytes))
				}
				if r.F != nil {
					fds = append(fds, float64(r.F.FDsPeak))
					probes = append(probes, float64(r.F.Counters.Attempts))
					probeBytes = append(probeBytes, float64(r.F.Counters.TCPBytes+r.F.Counters.UDPBytes))
				}
			}
			sa.Variants[v] = VariantAgg{
				CPUPct: statOf(cpu), RSSPeakMB: statOf(rss), GoroutinesPeak: statOf(gor),
				BytesPerSec: statOf(bps), P50Ms: statOf(p50), P95Ms: statOf(p95), P99Ms: statOf(p99),
				Errors: statOf(errs), LatencyN: statOf(latN),
				FDsPeak: statOf(fds), Probes: statOf(probes), ProbeBytes: statOf(probeBytes),
			}
		}
		var dCB, dCA, dp50, dp95, dp99, drss []float64
		for repIdx := 1; repIdx <= rep.Repeats; repIdx++ {
			c, okc := index["C"][repIdx]
			if !okc {
				continue
			}
			if b, ok := index["B"][repIdx]; ok {
				dCB = append(dCB, c.CPUPct-b.CPUPct)
				dp50 = append(dp50, c.P50Ms-b.P50Ms)
				dp95 = append(dp95, c.P95Ms-b.P95Ms)
				dp99 = append(dp99, c.P99Ms-b.P99Ms)
				drss = append(drss, (float64(c.RSSPeakBytes)-float64(b.RSSPeakBytes))/1048576)
			}
			if a, ok := index["A"][repIdx]; ok {
				dCA = append(dCA, c.CPUPct-a.CPUPct)
			}
		}
		sa.DeltaCPU_CminusB = statOf(dCB)
		sa.DeltaCPU_CminusA = statOf(dCA)
		sa.DeltaP50_CminusB = statOf(dp50)
		sa.DeltaP95_CminusB = statOf(dp95)
		sa.DeltaP99_CminusB = statOf(dp99)
		sa.DeltaRSS_CminusB = statOf(drss)
		sa.Verdicts = buildVerdicts(sc, rep, &sa)
		out = append(out, sa)
	}
	return out
}

func passIf(ok bool) string {
	if ok {
		return "да"
	}
	return "нет"
}

func reportVariants(rep *BenchReport) []string {
	if len(rep.VariantsRun) > 0 {
		return rep.VariantsRun
	}
	return []string{"A", "B", "C"}
}

func buildVerdicts(sc string, rep *BenchReport, sa *ScenarioAgg) []Verdict {
	var abcResults, cResults, dResults, eResults, fResults []Result
	for _, r := range rep.Results {
		if r.Scenario != sc {
			continue
		}
		if r.Variant == "D" {
			dResults = append(dResults, r)
			continue
		}
		if r.Variant == "E" {
			eResults = append(eResults, r)
			continue
		}
		if r.Variant == "F" || r.Variant == "G" {
			fResults = append(fResults, r)
			continue
		}
		abcResults = append(abcResults, r)
		if r.Variant == "C" {
			cResults = append(cResults, r)
		}
	}
	var v []Verdict
	if len(abcResults) > 0 {
		v = append(v, buildABCVerdicts(sc, rep, sa, abcResults, cResults)...)
	}
	if len(dResults) > 0 {
		v = append(v, buildDVerdicts(sc, rep, sa, dResults)...)
	}
	if len(eResults) > 0 {
		v = append(v, buildEVerdicts(sc, eResults)...)
	}
	if len(fResults) > 0 {
		v = append(v, buildFVerdicts(fResults)...)
	}
	return v
}

func buildABCVerdicts(sc string, rep *BenchReport, sa *ScenarioAgg, allResults, cResults []Result) []Verdict {
	var v []Verdict
	va := sa.Variants
	cpuC := va["C"].CPUPct
	cpuB := va["B"].CPUPct
	dCB := sa.DeltaCPU_CminusB
	_, hasB := va["B"]
	_, hasC := va["C"]
	if len(allResults) == 0 {
		return v
	}
	effSec := rep.EffectiveSec[sc]

	totalErrors := func(rs []Result) int64 {
		var n int64
		for _, r := range rs {
			n += r.ConnErrors + r.VerifyErrors + r.PacketsLost
		}
		return n
	}
	analyticsSum := func(f func(*AnalyticsStats) int64) int64 {
		var n int64
		for _, r := range cResults {
			if r.Analytics != nil {
				n += f(r.Analytics)
			}
		}
		return n
	}

	switch sc {
	case "idle":
		if hasC {
			probes := analyticsSum(func(a *AnalyticsStats) int64 { return a.Probes })
			keys := analyticsSum(func(a *AnalyticsStats) int64 { return int64(a.Keys) })
			cacheW := analyticsSum(func(a *AnalyticsStats) int64 { return a.CacheWrites })
			v = append(v, Verdict{"0 проверок скорости (активных проб)", "0", fmt.Sprintf("probes=%d (C)", probes), passIf(probes == 0)})
			v = append(v, Verdict{"0 записей состояния трекера/чистого кеша за простой", "0", fmt.Sprintf("tracker keys=%d, cacheWrites=%d (C)", keys, cacheW), passIf(keys == 0 && cacheW == 0)})
			note := ""
			if cpuC.N > 0 && cpuC.Max > 0.1 && effSec < 120 {
				note = fmt.Sprintf("; один квант учёта CPU Windows 15,6 мс на замере %.1f с = %.2f п.п.", effSec, 15.625/(effSec*1000)*100)
			}
			v = append(v, Verdict{"CPU C ≤ 0,1 п.п. (медиана повторов; max указан)", "≤ 0,1", fmt.Sprintf("медиана %.4f [%.4f..%.4f] п.п.%s", cpuC.Median, cpuC.Min, cpuC.Max, note), passIf(cpuC.N > 0 && cpuC.Median <= 0.1)})
		}
		if hasB && cpuB.N > 0 {
			v = append(v, Verdict{"CPU B ≤ 0,1 п.п. (медиана повторов)", "≤ 0,1", fmt.Sprintf("медиана %.4f [%.4f..%.4f] п.п.", cpuB.Median, cpuB.Min, cpuB.Max), passIf(cpuB.Median <= 0.1)})
		}
	case "browser":
		if hasB && hasC {
			v = append(v, Verdict{"Аналитика C−B ≤ 0,5 п.п.", "≤ 0,5", fmt.Sprintf("медиана %.4f [%.4f..%.4f] п.п.", dCB.Median, dCB.Min, dCB.Max), passIf(dCB.N > 0 && dCB.Median <= 0.5)})
		}
		e := totalErrors(allResults)
		v = append(v, Verdict{"Ошибок нет", "0", fmt.Sprintf("%d", e), passIf(e == 0)})
		sw := 0
		for _, r := range allResults {
			sw += r.Switches
		}
		v = append(v, Verdict{"Переключений пути нет", "0", fmt.Sprintf("%d", sw), passIf(sw == 0)})
	case "game":
		minSent := int64(-1)
		var lost int64
		measured := true
		for _, r := range allResults {
			if r.PacketsSent <= 0 || r.LatencyN <= 0 {
				measured = false
			}
			if minSent < 0 || r.PacketsSent < minSent {
				minSent = r.PacketsSent
			}
			lost += r.PacketsLost
		}
		v = append(v, Verdict{"Задержка и потери измерены", "N>0", fmt.Sprintf("датаграмм отправлено ≥%d за замер, потерь всего %d", minSent, lost), passIf(measured)})
		if hasB && hasC {
			v = append(v, Verdict{"Аналитика C−B ≤ 0,5 п.п.", "≤ 0,5", fmt.Sprintf("медиана %.4f [%.4f..%.4f] п.п.", dCB.Median, dCB.Min, dCB.Max), passIf(dCB.N > 0 && dCB.Median <= 0.5)})
		}
		v = append(v, Verdict{"Потерь датаграмм нет", "0", fmt.Sprintf("%d", lost), passIf(lost == 0)})
	case "video":
		deg := sa.ClassifierEvents["degraded"]
		if hasC {
			v = append(v, Verdict{"Пауза не даёт degraded (событий degraded в C)", "0", fmt.Sprintf("%d", deg), passIf(deg == 0)})
		}
		if hasB && hasC {
			v = append(v, Verdict{"Аналитика C−B ≤ 0,5 п.п.", "≤ 0,5", fmt.Sprintf("медиана %.4f [%.4f..%.4f] п.п.", dCB.Median, dCB.Min, dCB.Max), passIf(dCB.N > 0 && dCB.Median <= 0.5)})
		}
		if effSec < 10.5 {
			v = append(v, Verdict{"Пауза реально присутствовала в замере", "длительность ≥ 10,5 с", fmt.Sprintf("длительность %.2f с — пауза 2,5 с не попала в окно", effSec), "н/п"})
		}
	case "bulk":
		v = append(v, Verdict{"Числовой ориентир не задан — сравнение goodput/CPU/хвостов A/B/C", "—", fmt.Sprintf("медиана goodput A=%.0f B=%.0f C=%.0f Б/с; C−B=%.4f п.п.", va["A"].BytesPerSec.Median, va["B"].BytesPerSec.Median, va["C"].BytesPerSec.Median, dCB.Median), "н/п"})
	case "massConnect":
		if hasB && hasC {
			v = append(v, Verdict{"Диагностика C−B ≤ 2 п.п.", "≤ 2", fmt.Sprintf("медиана %.4f [%.4f..%.4f] п.п.", dCB.Median, dCB.Min, dCB.Max), passIf(dCB.N > 0 && dCB.Median <= 2.0)})
		}
		e := totalErrors(allResults)
		v = append(v, Verdict{"Ошибок соединений нет", "0", fmt.Sprintf("%d", e), passIf(e == 0)})
		var maxFlows int64
		for _, r := range allResults {
			if r.Variant != "A" && r.MaxActiveFlows > maxFlows {
				maxFlows = r.MaxActiveFlows
			}
		}
		v = append(v, Verdict{"Очереди ограничены: активных потоков не больше MaxTCP", "≤ 512", fmt.Sprintf("пик %d", maxFlows), passIf(maxFlows <= 512)})
		gorC := va["C"].GoroutinesPeak
		v = append(v, Verdict{"Память/горутины ограничены (пик горутин C)", "≤ 4096", fmt.Sprintf("пик медиана %.0f [%.0f..%.0f]", gorC.Median, gorC.Min, gorC.Max), passIf(gorC.N > 0 && gorC.Max <= 4096)})
	case "throttle":
		phaseMed := func(variant string, idx int) float64 {
			var xs []float64
			for _, r := range rep.Results {
				if r.Scenario == sc && r.Variant == variant && idx < len(r.Phases) {
					xs = append(xs, r.Phases[idx].EchoRateBps)
				}
			}
			return statOf(xs).Median
		}
		b1, b2 := phaseMed("B", 0), phaseMed("B", 1)
		a1, a2 := phaseMed("A", 0), phaseMed("A", 1)
		v = append(v, Verdict{"Лимитер приёмника: фаза 2 (1024 Б/с) медленнее фазы 1 (8 МиБ/с) — эхо-байты/с", "падение > 10×", fmt.Sprintf("A: %.0f → %.0f Б/с; B: %.0f → %.0f Б/с", a1, a2, b1, b2), passIf(b1 > 0 && b2 > 0 && b1/b2 > 10)})
		deg := sa.ClassifierEvents["degraded"]
		p2s := float64(throttlePhase2Ms) * rep.Scale / 1000
		if p2s < 15 {
			v = append(v, Verdict{"C: классификатор зафиксировал degraded", "≥ 1 событие", fmt.Sprintf("фаза 2 длится %.1f с < 15 с (нужно 3 окна по 5 с после базы); событий degraded=%d", p2s, deg), "н/п"})
		} else {
			v = append(v, Verdict{"C: классификатор зафиксировал degraded", "≥ 1 событие", fmt.Sprintf("degraded=%d, suspect=%d", deg, sa.ClassifierEvents["suspect"]), passIf(deg >= 1)})
		}
		v = append(v, Verdict{"B держит стабильный путь при падении A (смена пути)", "смена пути", "н/п: Decide фиксирован (один разрешённый выход), альтернативного пути в стенде нет; измерено только падение пропускной способности", "н/п"})
	case "long":
		// Рост RSS в C: последняя четверть ряда циклов против первой.
		var first, last []float64
		for _, r := range cResults {
			n := len(r.RSSSeriesMB)
			if n >= 4 {
				q := n / 4
				first = append(first, statOf(r.RSSSeriesMB[:q]).Max)
				last = append(last, statOf(r.RSSSeriesMB[n-q:]).Max)
			}
		}
		if len(first) > 0 {
			fm, lm := statOf(first).Median, statOf(last).Median
			v = append(v, Verdict{"RSS после Stop/очистки не растёт (C): последняя четверть циклов", "≤ +30% к первой", fmt.Sprintf("первая %.2f МБ, последняя %.2f МБ (+%.1f%%)", fm, lm, (lm-fm)/fm*100), passIf(lm <= fm*1.3)})
		}
	}
	return v
}

func intSeriesToFloat(in []int) []float64 {
	out := make([]float64, len(in))
	for i, v := range in {
		out[i] = float64(v)
	}
	return out
}

// buildDVerdicts — вердикты варианта D: освобождение ресурсов, счётчики
// ActiveSession.PlanFlow/проб, TTFB через резерв и отсутствие трафика/проб в
// простое.
func buildDVerdicts(sc string, rep *BenchReport, _ *ScenarioAgg, dResults []Result) []Verdict {
	var v []Verdict
	var decisions, decTCP, decUDP, switches, reserveFlows int
	var qualityReqs, qualityRuns, schedProbes, attempts, okN, failedN, skipped int64
	var packetsSent, packetsLost, probeBytes int64
	var switchAt, maxStop int64
	var ttfbN int
	var ttfbP50, ttfbP95, ttfbP99 []float64
	var maxGBase, maxGAfter, maxFDBase, maxFDAfter, maxFDPeak int
	var maxActiveBefore, activeAfter, maxUDPBefore, udpAfter int64
	var maxFlowsAfter int
	var phaseEcho [2][]float64
	allReleased := true
	haveD := false
	for _, r := range dResults {
		if r.D == nil {
			allReleased = false
			continue
		}
		haveD = true
		d := r.D
		decisions += d.Decisions
		decTCP += d.DecisionsTCP
		decUDP += d.DecisionsUDP
		switches += d.Switches
		if d.SwitchAtMs > 0 && (switchAt == 0 || d.SwitchAtMs < switchAt) {
			switchAt = d.SwitchAtMs
		}
		reserveFlows += d.ReserveFlows
		ttfbN += d.ReserveTTFB.N
		if d.ReserveTTFB.N > 0 {
			ttfbP50 = append(ttfbP50, d.ReserveTTFB.P50Ms)
			ttfbP95 = append(ttfbP95, d.ReserveTTFB.P95Ms)
			ttfbP99 = append(ttfbP99, d.ReserveTTFB.P99Ms)
		}
		qualityReqs += d.Counters.QualityRequests
		qualityRuns += d.Counters.QualityRuns
		schedProbes += d.Counters.ScheduledProbes
		attempts += d.Counters.Attempts
		okN += d.Counters.OK
		failedN += d.Counters.Failed
		skipped += d.Counters.Skipped
		probeBytes += d.Counters.TCPBytes + d.Counters.UDPBytes
		packetsSent += r.PacketsSent
		packetsLost += r.PacketsLost
		if !d.Released || d.ActiveAfter != 0 || d.UDPAfter != 0 || d.FlowsAfterClose != 0 {
			allReleased = false
		}
		if d.GoroutinesBase > maxGBase {
			maxGBase = d.GoroutinesBase
		}
		if d.GoroutinesAfterClose > maxGAfter {
			maxGAfter = d.GoroutinesAfterClose
		}
		if d.FDsBase > maxFDBase {
			maxFDBase = d.FDsBase
		}
		if d.FDsAfterClose > maxFDAfter {
			maxFDAfter = d.FDsAfterClose
		}
		if d.FDsPeak > maxFDPeak {
			maxFDPeak = d.FDsPeak
		}
		if d.ActiveBefore > maxActiveBefore {
			maxActiveBefore = d.ActiveBefore
		}
		if d.ActiveAfter > activeAfter {
			activeAfter = d.ActiveAfter
		}
		if d.UDPBefore > maxUDPBefore {
			maxUDPBefore = d.UDPBefore
		}
		if d.UDPAfter > udpAfter {
			udpAfter = d.UDPAfter
		}
		if d.FlowsAfterClose > maxFlowsAfter {
			maxFlowsAfter = d.FlowsAfterClose
		}
		if d.StopMs > maxStop {
			maxStop = d.StopMs
		}
		if len(r.Phases) >= 2 {
			phaseEcho[0] = append(phaseEcho[0], r.Phases[0].EchoRateBps)
			phaseEcho[1] = append(phaseEcho[1], r.Phases[1].EchoRateBps)
		}
	}
	if !haveD {
		return v
	}
	v = append(v, Verdict{
		"Освобождение ресурсов после Stop (D)",
		"Released=true; Active/UDP/Flows=0; горутины ≤ base+2; FD ≤ base+допуск",
		fmt.Sprintf("released=%v; active %d→%d, udp %d→%d, flowsAfterClose=%d; goroutines %d→%d; FD %d→peak %d→after %d; stop %d мс",
			allReleased, maxActiveBefore, activeAfter, maxUDPBefore, udpAfter, maxFlowsAfter, maxGBase, maxGAfter, maxFDBase, maxFDPeak, maxFDAfter, maxStop),
		passIf(allReleased),
	})
	if sc != "idle" {
		v = append(v, Verdict{
			"PlanFlow вызывался (D)", "Decisions>0",
			fmt.Sprintf("решений=%d (TCP=%d, UDP=%d); qualityRequests=%d, qualityRuns=%d", decisions, decTCP, decUDP, qualityReqs, qualityRuns),
			passIf(decisions > 0),
		})
	}
	switch sc {
	case "idle":
		zero := len(dResults) > 0 && schedProbes == 0 && attempts == 0 && qualityReqs == 0 && skipped == 0
		v = append(v, Verdict{
			"0 служебных проб за простой (D)",
			"ScheduledProbes=0, Attempts=0, QualityRequests=0",
			fmt.Sprintf("scheduled=%d, attempts=%d, qualityRequests=%d, skipped=%d", schedProbes, attempts, qualityReqs, skipped),
			passIf(zero),
		})
	case "game":
		v = append(v, Verdict{"PlanFlow для UDP вызывался (D)", "DecisionsUDP>0", fmt.Sprintf("решений UDP=%d (всего %d)", decUDP, decisions), passIf(decUDP > 0)})
		v = append(v, Verdict{"Потерь датаграмм нет (D)", "0", fmt.Sprintf("отправлено %d, потерь %d", packetsSent, packetsLost), passIf(packetsSent > 0 && packetsLost == 0)})
	case "failover":
		med := func(xs []float64) float64 { return statOf(xs).Median }
		if rep.Scale < 1 {
			v = append(v, Verdict{"Смена пути на резерв (D)", "Switches≥1, reserveFlows>0", fmt.Sprintf("scale=%g: switches=%d, switchAtMs=%d, reserveFlows=%d, TTFB N=%d", rep.Scale, switches, switchAt, reserveFlows, ttfbN), "н/п"})
			v = append(v, Verdict{"TTFB через резерв измерен (D)", "N>0", fmt.Sprintf("scale=%g: N=%d", rep.Scale, ttfbN), "н/п"})
		} else {
			v = append(v, Verdict{"Смена пути на резерв (D)", "Switches≥1, reserveFlows>0", fmt.Sprintf("switches=%d, switchAtMs=%d, reserveFlows=%d", switches, switchAt, reserveFlows), passIf(switches >= 1 && reserveFlows > 0)})
			v = append(v, Verdict{"TTFB через резерв измерен (D)", "N>0", fmt.Sprintf("N=%d, p50=%.2f, p95=%.2f, p99=%.2f мс", ttfbN, med(ttfbP50), med(ttfbP95), med(ttfbP99)), passIf(ttfbN > 0)})
		}
	case "throttle":
		if len(phaseEcho[0]) > 0 && len(phaseEcho[1]) > 0 {
			e1, e2 := statOf(phaseEcho[0]).Median, statOf(phaseEcho[1]).Median
			v = append(v, Verdict{"D: лимитер приёмника — фаза 2 медленнее фазы 1, эхо-байты/с", "падение > 10×", fmt.Sprintf("%.0f → %.0f Б/с", e1, e2), passIf(e1 > 0 && e2 > 0 && e1/e2 > 10)})
		}
	case "long":
		var fg, lg, ffd, lfd []float64
		for _, r := range dResults {
			if r.D == nil {
				continue
			}
			if n := len(r.D.GoroutinesSeries); n >= 4 {
				q := n / 4
				fg = append(fg, statOf(intSeriesToFloat(r.D.GoroutinesSeries[:q])).Max)
				lg = append(lg, statOf(intSeriesToFloat(r.D.GoroutinesSeries[n-q:])).Max)
			}
			if n := len(r.D.FDSeries); n >= 4 {
				q := n / 4
				ffd = append(ffd, statOf(intSeriesToFloat(r.D.FDSeries[:q])).Max)
				lfd = append(lfd, statOf(intSeriesToFloat(r.D.FDSeries[n-q:])).Max)
			}
		}
		if len(fg) > 0 && len(ffd) > 0 {
			fgm, lgm := statOf(fg).Median, statOf(lg).Median
			ffdm, lfdm := statOf(ffd).Median, statOf(lfd).Median
			ok := lgm <= fgm*1.2+4 && lfdm <= ffdm*1.2+16
			v = append(v, Verdict{"D: горутины/FD после Close не растут (long)", "тренд: последняя четверть ≤ первой (допуск +20%/+4 горутины, +16 FD)", fmt.Sprintf("горутины %.0f→%.0f; FD %.0f→%.0f (медианы max по четвертям)", fgm, lgm, ffdm, lfdm), passIf(ok)})
		}
	}
	return v
}
