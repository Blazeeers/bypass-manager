//go:build lab

package main

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"net/netip"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/component/flowproxy"
	"github.com/Blazeeers/bypass-manager/internal/daemon"
	"github.com/Blazeeers/bypass-manager/internal/domain/automation"
)

const reserveTag = "alt-b"

// DStats — метрики варианта D: решения PlanFlow, переключение на резерв,
// TTFB через резерв, счётчики проб/пропусков и освобождение ресурсов.
type DStats struct {
	Decisions    int            `json:"decisions"`
	DecisionsTCP int            `json:"decisionsTcp"`
	DecisionsUDP int            `json:"decisionsUdp"`
	Switches     int            `json:"switches"`
	SwitchAtMs   int64          `json:"switchAtMs"`
	ReserveFlows int            `json:"reserveFlows"`
	ReserveTTFB  latencySummary `json:"reserveTtfb"`
	ProxyTTFB    latencySummary `json:"proxyTtfb"`
	// DecisionLatency — длительность вызова Decide (PlanFlow + фильтр), мс.
	DecisionLatency latencySummary `json:"decisionLatency"`

	Counters daemon.LabCounters `json:"counters"`

	GoroutinesBase       int    `json:"goroutinesBase"`
	GoroutinesAfterClose int    `json:"goroutinesAfterClose"`
	FDsBase              int    `json:"fdsBase"`
	FDsAfterClose        int    `json:"fdsAfterClose"`
	FDsPeak              int    `json:"fdsPeak"`
	ActiveBefore         int64  `json:"activeBefore"`
	ActiveAfter          int64  `json:"activeAfter"`
	UDPBefore            int64  `json:"udpBefore"`
	UDPAfter             int64  `json:"udpAfter"`
	FlowsAfterClose      int    `json:"flowsAfterClose"`
	StopMs               int64  `json:"stopMs"`
	Released             bool   `json:"released"`
	ReleaseNote          string `json:"releaseNote,omitempty"`

	// Ряды после Close по циклам сценария long.
	GoroutinesSeries []int `json:"goroutinesSeries,omitempty"`
	FDSeries         []int `json:"fdsSeries,omitempty"`
}

type dDecision struct {
	at      int64
	primary string
	allowed []string
	udp     bool
	reason  string
}

// DCollector — обёртка production-фильтра Avoid/Strict вокруг реального
// AdaptiveSession.PlanFlow + OnEvent как в cmd/bypass-manager/adaptive.go,
// плюс учёт переключений на резерв и TTFB через резерв.
type DCollector struct {
	a    *daemon.AdaptiveSession
	mu   sync.Mutex
	seed uint64

	start        time.Time
	lastReserve  bool
	decisions    map[uint64]dDecision
	decCount     int
	decTCP       int
	decUDP       int
	switches     int
	switchAtMs   int64
	reserveFlows int
	reserveTTFB  *reservoir
	proxyTTFB    *reservoir
	decLat       *reservoir
	byPrimary    map[string]int
	byReason     map[string]int
}

func newDCollector(a *daemon.AdaptiveSession, seed uint64) *DCollector {
	c := &DCollector{a: a, seed: seed}
	c.reset(time.Now())
	return c
}

func (c *DCollector) reset(start time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.start = start
	c.lastReserve = false
	c.decisions = map[uint64]dDecision{}
	c.decCount, c.decTCP, c.decUDP = 0, 0, 0
	c.switches, c.switchAtMs, c.reserveFlows = 0, 0, 0
	c.reserveTTFB = newReservoir(200000, c.seed^0x51)
	c.proxyTTFB = newReservoir(200000, c.seed^0x52)
	c.decLat = newReservoir(200000, c.seed^0x53)
	c.byPrimary = map[string]int{}
	c.byReason = map[string]int{}
}

// decisionCounts — счётчики решений PlanFlow по primary и по причине
// (для проверок «следующая попытка через B» и причин выбора/отказа).
func (c *DCollector) decisionCounts() (byPrimary, byReason map[string]int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	byPrimary, byReason = map[string]int{}, map[string]int{}
	for k, v := range c.byPrimary {
		byPrimary[k] = v
	}
	for k, v := range c.byReason {
		byReason[k] = v
	}
	return byPrimary, byReason
}

func (c *DCollector) policyRevision() string {
	if c.a == nil {
		return ""
	}
	return c.a.PolicyRevision()
}

func (c *DCollector) epoch() uint64 {
	if c.a == nil {
		return 0
	}
	return c.a.Epoch()
}

// Decide — копия production-фильтра (cmd/bypass-manager/adaptive.go:134-160)
// поверх реального PlanFlow.
func (c *DCollector) Decide(req flowproxy.Request) flowproxy.RouteDecision {
	t0 := nowNanos()
	primary, allowed, reason := c.a.PlanFlow(req.FlowID, req.Target(), req.IsUDP())
	if req.Avoid != "" {
		filtered := make([]string, 0, len(allowed))
		for _, t := range allowed {
			if t != req.Avoid {
				filtered = append(filtered, t)
			}
		}
		if primary == req.Avoid {
			primary = ""
			if len(filtered) > 0 {
				primary = filtered[0]
			}
		}
		allowed = filtered
		if len(allowed) == 0 {
			if reason == "" || reason == "confirmed_goodput" {
				reason = "avoided_upstream_unavailable"
			}
		}
	}
	strict := reason == "blocked" || reason == "direct_forbidden" || reason == "proxy_forbidden"
	c.recordDecision(req.FlowID, req.IsUDP(), primary, allowed, reason)
	latMs := float64(nowNanos()-t0) / 1e6
	c.mu.Lock()
	if c.decLat != nil {
		c.decLat.add(latMs)
	}
	c.mu.Unlock()
	return flowproxy.RouteDecision{
		Primary: primary, Allowed: allowed, Reason: reason, Strict: strict,
		PolicyRevision: c.policyRevision(), Generation: c.epoch(), Scope: "adaptive",
	}
}

func (c *DCollector) recordDecision(flowID uint64, udp bool, primary string, allowed []string, reason ...string) {
	now := time.Now()
	at := now.UnixNano()
	isReserve := primary == reserveTag || slices.Contains(allowed, reserveTag)
	rs := ""
	if len(reason) > 0 {
		rs = reason[0]
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.byPrimary == nil {
		c.byPrimary = map[string]int{}
	}
	if c.byReason == nil {
		c.byReason = map[string]int{}
	}
	c.byPrimary[primary]++
	c.byReason[rs]++
	c.decisions[flowID] = dDecision{at: at, primary: primary, allowed: append([]string(nil), allowed...), udp: udp, reason: rs}
	c.decCount++
	if udp {
		c.decUDP++
	} else {
		c.decTCP++
	}
	if isReserve && !c.lastReserve {
		c.switches++
		if c.switches == 1 {
			c.switchAtMs = now.Sub(c.start).Milliseconds()
		}
	}
	c.lastReserve = isReserve
}

// OnEvent — OnEvent production-обвязки (ReleaseFlow/ObserveCloseFlow на
// FlowClose, ReleaseFlow на окончательной ConnectError без входа, ObserveAt на
// FirstReply/ConnectError с Upstream) плюс счётчики резерва и TTFB.
func (c *DCollector) OnEvent(e flowproxy.Event) {
	if c.a != nil {
		if e.Type == flowproxy.EventFlowClose {
			c.a.ReleaseFlow(e.FlowID)
			c.a.ObserveCloseFlow(e.FlowID, e.Epoch, e.Target, e.Upstream, e.UDP, e.RX, e.TX)
		}
		if e.Type == flowproxy.EventConnectError && e.FlowID != 0 && e.Upstream == "" {
			c.a.ReleaseFlow(e.FlowID)
		}
		if e.Type == flowproxy.EventFirstReply || e.Type == flowproxy.EventConnectError && e.Upstream != "" {
			c.a.ObserveAt(e.Epoch, e.Target, e.Upstream, e.UDP, e.Type == flowproxy.EventFirstReply)
		}
	}
	switch e.Type {
	case flowproxy.EventConnectOK:
		if e.Upstream == reserveTag {
			c.mu.Lock()
			c.reserveFlows++
			c.mu.Unlock()
		}
	case flowproxy.EventFirstReply:
		c.mu.Lock()
		if dec, ok := c.decisions[e.FlowID]; ok && e.FirstReplyAt > 0 && e.FirstReplyAt >= dec.at {
			ms := float64(e.FirstReplyAt-dec.at) / 1e6
			switch e.Upstream {
			case reserveTag:
				c.reserveTTFB.add(ms)
			case "proxy":
				c.proxyTTFB.add(ms)
			}
		}
		c.mu.Unlock()
	case flowproxy.EventFlowClose:
		c.mu.Lock()
		delete(c.decisions, e.FlowID)
		c.mu.Unlock()
	case flowproxy.EventConnectError:
		if e.Upstream == "" && e.FlowID != 0 {
			c.mu.Lock()
			delete(c.decisions, e.FlowID)
			c.mu.Unlock()
		}
	}
}

func (c *DCollector) snapshot() (decisions, decTCP, decUDP, switches, reserveFlows int, switchAt int64, reserveTTFB, proxyTTFB latencySummary) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.decCount, c.decTCP, c.decUDP, c.switches, c.reserveFlows, c.switchAtMs, c.reserveTTFB.summary(), c.proxyTTFB.summary()
}

// decisionLatency — p50/p95/p99 задержки решения Decide (PlanFlow), мс.
func (c *DCollector) decisionLatency() latencySummary {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.decLat == nil {
		return latencySummary{}
	}
	return c.decLat.summary()
}

// snapshotRaw — снимок плюс сырые значения резервуаров TTFB (под тем же
// mutex): нужны для объединения выборок по циклам сценария long.
func (c *DCollector) snapshotRaw() (decisions, decTCP, decUDP, switches, reserveFlows int, switchAt int64, reserveTTFB, proxyTTFB latencySummary, reserveRaw, proxyRaw []float64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.decCount, c.decTCP, c.decUDP, c.switches, c.reserveFlows, c.switchAtMs,
		c.reserveTTFB.summary(), c.proxyTTFB.summary(), c.reserveTTFB.raw(), c.proxyTTFB.raw()
}

// ---------- probe HTTPS-сервер (цель активных проб сравнения выходов) ----------

type probeServer struct {
	srv       *http.Server
	ln        net.Listener
	addr      string
	url       string
	clientTLS *tls.Config
	once      sync.Once
}

func startProbeServer() (*probeServer, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "127.0.0.1"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
		DNSNames:     []string{"localhost"},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return nil, err
	}
	cert := tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
	parsed, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, err
	}
	pool := x509.NewCertPool()
	pool.AddCert(parsed)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	tlsLn := tls.NewListener(ln, &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12})
	payload := bytes.Repeat([]byte{0x5a}, 512<<10)
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
		w.WriteHeader(http.StatusOK)
		for off := 0; off < len(payload); off += 32 << 10 {
			end := off + 32<<10
			if end > len(payload) {
				end = len(payload)
			}
			if _, werr := w.Write(payload[off:end]); werr != nil {
				return
			}
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
		}
	})
	srv := &http.Server{Handler: handler, ReadHeaderTimeout: 5 * time.Second, WriteTimeout: 15 * time.Second}
	go func() { _ = srv.Serve(tlsLn) }()
	return &probeServer{
		srv: srv, ln: tlsLn,
		addr:      ln.Addr().String(),
		url:       "https://" + ln.Addr().String() + "/probe.bin",
		clientTLS: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12},
	}, nil
}

func (p *probeServer) close() {
	if p == nil {
		return
	}
	p.once.Do(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = p.srv.Shutdown(ctx)
		_ = p.srv.Close()
		_ = p.ln.Close()
	})
}

// ---------- вспомогательные функции D ----------

func dAutomation(sc string) (automation.Settings, error) {
	auto := automation.Defaults()
	if sc == "idle" {
		auto.Preset = automation.PresetManual
		return auto.ApplyPatch(map[string]any{"overrides": map[string]any{"passive": false}})
	}
	// Текущий выход PlanFlow — тег "proxy", кандидат — только alt-b из
	// ConfigureExitsWithUDP. Явное правило профиля path=proxy не используется:
	// policy_forced не сравнивается scheduleCompare.
	auto.DefaultPath = automation.PathProxy
	return auto.ApplyPatch(map[string]any{"overrides": map[string]any{
		"unknown_destinations": automation.UnknownDefaultPath,
		"ask_before_switch":    false,
	}})
}

func startDProxy(upstreams map[string]flowproxy.UpstreamConfig, col *DCollector, a *daemon.AdaptiveSession) (*flowproxy.Server, string, error) {
	opts := flowproxy.ServerOptions{
		Epoch: func() uint64 {
			if a != nil {
				return a.Epoch()
			}
			return 0
		},
		ListenAddr:       "127.0.0.1:0",
		Username:         socksUser,
		Password:         socksPass,
		Upstreams:        upstreams,
		MaxTCP:           512,
		HandshakeTimeout: 5 * time.Second,
		UDPIdleSeconds:   120,
		Decide:           col.Decide,
		OnEvent:          col.OnEvent,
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

func wireSessionFlows(a *daemon.AdaptiveSession, srv *flowproxy.Server) {
	a.Flows = func() []daemon.ConnectionInfo {
		infos := srv.Flows()
		out := make([]daemon.ConnectionInfo, 0, len(infos))
		for _, f := range infos {
			out = append(out, daemon.ConnectionInfo{
				FlowID: f.FlowID, Epoch: f.Epoch, UDP: f.UDP, Target: f.Target, Upstream: f.Upstream,
				RX: f.RX, TX: f.TX, UDPRX: f.UDPRX, UDPTX: f.UDPTX,
				FirstReplyAt: f.FirstByteAt, LastActivity: f.LastActivity, StartedAt: f.StartedAt,
				RXRate: f.RXRate, TXRate: f.TXRate,
			})
		}
		return out
	}
	a.Counts = func() (int64, int64) { return srv.Active(), srv.ActiveUDP() }
}

func dExitDials(upstreams map[string]flowproxy.UpstreamConfig) (func(context.Context, string, string) (net.Conn, error), func(context.Context, string, string) (net.Conn, error)) {
	dialTCP := func(ctx context.Context, tag, addr string) (net.Conn, error) {
		up, ok := upstreams[tag]
		if !ok {
			return nil, fmt.Errorf("unknown upstream: %s", tag)
		}
		target, err := netip.ParseAddrPort(addr)
		if err != nil {
			return nil, err
		}
		return flowproxy.DialUpstreamEstablished(ctx, nil, up, target, "")
	}
	dialUDP := func(ctx context.Context, tag, addr string) (net.Conn, error) {
		up, ok := upstreams[tag]
		if !ok {
			return nil, fmt.Errorf("unknown upstream: %s", tag)
		}
		target, err := netip.ParseAddrPort(addr)
		if err != nil {
			return nil, err
		}
		return flowproxy.DialUpstreamUDP(ctx, nil, up, target)
	}
	return dialTCP, dialUDP
}

func dExits() []daemon.AlternateExit {
	return []daemon.AlternateExit{{ID: "B", Alias: "receiver-b", Tag: reserveTag, Protocols: []string{"tcp", "udp"}}}
}

func computeReleased(goos string, activeAfter, udpAfter int64, flowsAfter, gBase, gAfter, fdBase, fdAfter int) (bool, string) {
	var reasons []string
	if activeAfter != 0 {
		reasons = append(reasons, fmt.Sprintf("active=%d", activeAfter))
	}
	if udpAfter != 0 {
		reasons = append(reasons, fmt.Sprintf("udp=%d", udpAfter))
	}
	if flowsAfter != 0 {
		reasons = append(reasons, fmt.Sprintf("flows=%d", flowsAfter))
	}
	if gAfter > gBase+2 {
		reasons = append(reasons, fmt.Sprintf("goroutines %d > base %d + 2", gAfter, gBase))
	}
	if fdBase >= 0 && fdAfter >= 0 {
		tol := 2
		if goos == "windows" {
			// GetProcessHandleCount включает handles потоков runtime (под
			// нагрузкой Go держит десятки потоков, которые не закрываются
			// мгновенно после завершения горутин).
			tol = 128
		}
		if fdAfter > fdBase+tol {
			reasons = append(reasons, fmt.Sprintf("FD %d > base %d + %d", fdAfter, fdBase, tol))
		}
	}
	if len(reasons) == 0 {
		return true, ""
	}
	return false, strings.Join(reasons, "; ")
}

// ---------- измерение варианта D ----------

func dEchoConfig(sc string, rc runConfig) echoConfig {
	ec := echoConfig{TCPListeners: 4}
	if sc == "throttle" {
		ec.Throttle = true
		ec.Phase1Ms, ec.Phase2Ms = throttlePhaseMs(rc.Scale)
		ec.Rate1Bps, ec.Rate2Bps = throttleRate1, throttleRate2
	}
	return ec
}

func dUpstreamConfigs(sc string, rc runConfig, warmup time.Duration, echoA, echoB *echoProc, probeAddr string) (upstreamConfig, upstreamConfig) {
	cfgA := upstreamConfig{User: upUser, Pass: upPass}
	if sc == "failover" {
		cfgA.Throttle = true
		cfgA.Rate1Bps = failoverRate1Bps
		cfgA.Rate2Bps = failoverRate2Bps
		cfgA.Phase1Ms = int64(float64(failoverPhase1Ms)*rc.Scale) + warmup.Milliseconds()
		if cfgA.Phase1Ms < 100 {
			cfgA.Phase1Ms = 100
		}
		cfgA.Phase2Ms = int64(float64(failoverPhase2Ms) * rc.Scale)
		if cfgA.Phase2Ms < 100 {
			cfgA.Phase2Ms = 100
		}
		if probeAddr != "" {
			cfgA.ProbeTCP = []string{probeAddr}
		}
	}
	rwTCP := map[string]string{}
	for i := 0; i < len(echoA.ready.TCP) && i < len(echoB.ready.TCP); i++ {
		rwTCP[echoA.ready.TCP[i]] = echoB.ready.TCP[i]
	}
	cfgB := upstreamConfig{
		User: upUser, Pass: upPass,
		RewriteTCP: rwTCP,
		RewriteUDP: map[string]string{echoA.ready.UDP: echoB.ready.UDP},
	}
	return cfgA, cfgB
}

func dBuildGen(sc string, variant string, rc runConfig, d time.Duration, measured bool, echoA *echoProc, socksAddr string) genConfig {
	gc := genConfig{Scenario: sc, Variant: variant, DurationMs: d.Milliseconds(), Seed: rc.Seed, EchoTCP: echoA.ready.TCP, EchoUDP: echoA.ready.UDP}
	gc.SocksAddr, gc.SocksUser, gc.SocksPass = socksAddr, socksUser, socksPass
	switch sc {
	case "failover":
		gc.EchoTCP = []string{echoA.ready.TCP[0]}
		gc.Rate, gc.Size, gc.MaxInFlight = failoverRate, failoverSize, failoverMaxInFlight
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

func measureD(rc runConfig, spec scenarioSpec, repeat, order int, logf func(string)) (Result, error) {
	sc := spec.Name
	if sc == "long" {
		return measureDLong(rc, spec, repeat, order, logf)
	}
	// rc.duration учитывает -long-dur/-steady так же, как EffectiveSec отчёта.
	dur := rc.duration(spec)
	warmup := rc.Warmup
	res := Result{Scenario: sc, Variant: "D", Repeat: repeat, Order: order, DurationMs: dur.Milliseconds(), WarmupMs: warmup.Milliseconds()}

	echoCfg := dEchoConfig(sc, rc)
	echoA, err := startEchoProc(echoCfg)
	if err != nil {
		return res, fmt.Errorf("echoA: %w", err)
	}
	echoB, err := startEchoProc(echoCfg)
	if err != nil {
		echoA.stop()
		return res, fmt.Errorf("echoB: %w", err)
	}
	var probe *probeServer
	var targets []string
	var tlsCfg *tls.Config
	if sc != "idle" {
		probe, err = startProbeServer()
		if err != nil {
			echoA.stop()
			echoB.stop()
			return res, fmt.Errorf("probe-server: %w", err)
		}
		targets = []string{probe.url}
		tlsCfg = probe.clientTLS
	}
	probeAddr := ""
	if probe != nil {
		probeAddr = probe.addr
	}
	exitACfg, exitBCfg := dUpstreamConfigs(sc, rc, warmup, echoA, echoB, probeAddr)
	exitA, err := startUpstreamProc(exitACfg)
	if err != nil {
		probe.close()
		echoA.stop()
		echoB.stop()
		return res, fmt.Errorf("exitA: %w", err)
	}
	exitB, err := startUpstreamProc(exitBCfg)
	if err != nil {
		probe.close()
		exitA.stop()
		echoA.stop()
		echoB.stop()
		return res, fmt.Errorf("exitB: %w", err)
	}

	var cleanup func()
	var srv *flowproxy.Server
	var sess *daemon.AdaptiveSession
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
		if probe != nil {
			probe.close()
		}
		if echoA != nil {
			echoA.stop()
		}
		if echoB != nil {
			echoB.stop()
		}
		if exitA != nil {
			exitA.stop()
		}
		if exitB != nil {
			exitB.stop()
		}
	}()

	auto, err := dAutomation(sc)
	if err != nil {
		return res, fmt.Errorf("automation: %w", err)
	}
	reach := map[string]any{"mode": "profiles", "active_checks": "off", "persist": false}
	if sc == "idle" {
		reach = map[string]any{"mode": "all_captured", "active_checks": "off", "persist": false}
	}
	a, cleanupFn, err := daemon.NewLabSession(daemon.LabOptions{
		Automation: auto, Reachability: reach, QualityTestTargets: targets,
		AllowLoopback: true, TLSConfig: tlsCfg,
	})
	if err != nil {
		return res, err
	}
	cleanup, sess = cleanupFn, a
	upstreams := map[string]flowproxy.UpstreamConfig{
		"proxy":    {Tag: "proxy", Addr: exitA.addr, Username: upUser, Password: upPass},
		reserveTag: {Tag: reserveTag, Addr: exitB.addr, Username: upUser, Password: upPass},
	}
	dialTCP, dialUDP := dExitDials(upstreams)
	a.ConfigureExitsWithUDP(dExits(), dialTCP, dialUDP)
	col := newDCollector(a, uint64(rc.Seed)^0x77)
	proxySrv, socksAddr, err := startDProxy(upstreams, col, a)
	if err != nil {
		return res, err
	}
	srv = proxySrv
	wireSessionFlows(a, proxySrv)
	a.Ready()

	buildGen := func(d time.Duration, measured bool) genConfig {
		return dBuildGen(sc, "D", rc, d, measured, echoA, socksAddr)
	}
	if sc == "idle" {
		if warmup > 0 {
			time.Sleep(warmup)
		}
	} else if warmup > 0 {
		if _, werr := runGenProc(buildGen(warmup, false), warmup+30*time.Second); werr != nil {
			logf(fmt.Sprintf("  прогрев %s/D: %v", sc, werr))
		}
	}
	drainDeadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(drainDeadline) && (srv.Active() > 0 || srv.ActiveUDP() > 0 || len(srv.Flows()) > 0) {
		time.Sleep(10 * time.Millisecond)
	}
	if sc == "throttle" {
		// Свежий лимитер: расписание фаз начинается с первого байта измерения.
		echoA.stop()
		echoB.stop()
		echoA, err = startEchoProc(echoCfg)
		if err != nil {
			return res, err
		}
		echoB, err = startEchoProc(echoCfg)
		if err != nil {
			return res, err
		}
	}

	runtime.GC()
	baseG := runtime.NumGoroutine()
	baseFD := processFDs()

	var genRes genResult
	smp := &sampler{}
	smp.begin(srv)
	cpu0 := processCPU()
	wall0 := time.Now()
	col.reset(wall0)
	if sc == "idle" {
		time.Sleep(dur)
	} else {
		genRes, err = runGenProc(buildGen(dur, true), dur+90*time.Second)
		if err != nil {
			logf(fmt.Sprintf("  генератор %s/D: %v", sc, err))
			res.Note = err.Error()
		}
	}
	wall1 := time.Now()
	cpu1 := processCPU()
	snap := smp.end()
	counters := a.LabCounters()
	decisions, decTCP, decUDP, switches, reserveFlows, switchAt, rTTFB, pTTFB := col.snapshot()

	// Ждать освобождения активных потоков после генератора (до 3 с).
	waitDeadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(waitDeadline) && (srv.Active() > 0 || srv.ActiveUDP() > 0 || len(srv.Flows()) > 0) {
		time.Sleep(10 * time.Millisecond)
	}
	activeBefore, udpBefore := srv.Active(), srv.ActiveUDP()

	// Stop: srv.Close, Retire, cleanup (внутри s.Stop), probe, helpers.
	stopT0 := time.Now()
	_ = srv.Close()
	a.Retire()
	sess = nil
	if cleanup != nil {
		cleanup()
		cleanup = nil
	}
	if probe != nil {
		probe.close()
		probe = nil
	}
	stA := echoA.stop()
	echoA = nil
	_ = echoB.stop()
	echoB = nil
	exitA.stop()
	exitA = nil
	exitB.stop()
	exitB = nil
	stopMs := time.Since(stopT0).Milliseconds()

	var gAfter, fdAfter int
	released := false
	releaseNote := ""
	deadline := time.Now().Add(10 * time.Second)
	for {
		runtime.GC()
		gAfter = runtime.NumGoroutine()
		fdAfter = processFDs()
		released, releaseNote = computeReleased(runtime.GOOS, srv.Active(), srv.ActiveUDP(), len(srv.Flows()), baseG, gAfter, baseFD, fdAfter)
		if released || !time.Now().Before(deadline) {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	activeAfter, udpAfter, flowsAfter := srv.Active(), srv.ActiveUDP(), len(srv.Flows())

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
	res.Switches = switches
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
			phases[i].EchoBytes = stA.PhaseBytes[i]
			phases[i].EchoRateBps = float64(stA.PhaseBytes[i]) / (float64(durs[i]) / 1000)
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
	res.D = &DStats{
		Decisions: decisions, DecisionsTCP: decTCP, DecisionsUDP: decUDP,
		Switches: switches, SwitchAtMs: switchAt, ReserveFlows: reserveFlows,
		ReserveTTFB: rTTFB, ProxyTTFB: pTTFB,
		DecisionLatency: col.decisionLatency(),
		Counters:        counters,
		GoroutinesBase:  baseG, GoroutinesAfterClose: gAfter,
		FDsBase: baseFD, FDsAfterClose: fdAfter, FDsPeak: snap.peakFDs,
		ActiveBefore: activeBefore, ActiveAfter: activeAfter,
		UDPBefore: udpBefore, UDPAfter: udpAfter,
		FlowsAfterClose: flowsAfter, StopMs: stopMs,
		Released: released, ReleaseNote: releaseNote,
	}
	return res, nil
}

// measureDLong — циклы Start/Stop для D: каждый цикл создаёт и закрывает
// NewLabSession + flowproxy; пишет RSS, горутины и FD после Close.
// dCycleStats — D-метрики одного цикла long (сессия уже закрыта).
type dCycleStats struct {
	decisions, decisionsTCP, decisionsUDP, switches, reserveFlows int
	reserveTTFB, proxyTTFB                                        latencySummary
	reserveRaw, proxyRaw                                          []float64
	activeBefore, activeAfter, udpBefore, udpAfter                int64
	flowsAfterClose                                               int
	releaseNote                                                   string
}

// longDStatsAgg объединяет per-cycle метрики long: счётчики и решения
// суммируются, TTFB считается по объединённой выборке (общий резервуар,
// N — сумма наблюдений по циклам), Active/UDP/Flows — худшее по циклам,
// ReleaseNote — первая причина с номером цикла. SwitchAtMs сюда не входит:
// время смены относительно начала своего цикла несопоставимо между циклами.
type longDStatsAgg struct {
	cycles                                                        int
	decisions, decisionsTCP, decisionsUDP, switches, reserveFlows int
	reserveTTFB, proxyTTFB                                        *reservoir
	reserveSeen, proxySeen                                        int64
	activeBefore, activeAfter, udpBefore, udpAfter                int64
	flowsAfterClose                                               int
	releaseNote                                                   string
}

func newLongDStatsAgg(seed uint64) *longDStatsAgg {
	return &longDStatsAgg{
		reserveTTFB: newReservoir(200000, seed^0x91),
		proxyTTFB:   newReservoir(200000, seed^0x92),
	}
}

func (g *longDStatsAgg) add(c dCycleStats) {
	g.cycles++
	g.decisions += c.decisions
	g.decisionsTCP += c.decisionsTCP
	g.decisionsUDP += c.decisionsUDP
	g.switches += c.switches
	g.reserveFlows += c.reserveFlows
	g.reserveSeen += int64(c.reserveTTFB.N)
	g.proxySeen += int64(c.proxyTTFB.N)
	for _, v := range c.reserveRaw {
		g.reserveTTFB.add(v)
	}
	for _, v := range c.proxyRaw {
		g.proxyTTFB.add(v)
	}
	if c.activeBefore > g.activeBefore {
		g.activeBefore = c.activeBefore
	}
	if c.activeAfter > g.activeAfter {
		g.activeAfter = c.activeAfter
	}
	if c.udpBefore > g.udpBefore {
		g.udpBefore = c.udpBefore
	}
	if c.udpAfter > g.udpAfter {
		g.udpAfter = c.udpAfter
	}
	if c.flowsAfterClose > g.flowsAfterClose {
		g.flowsAfterClose = c.flowsAfterClose
	}
	if g.releaseNote == "" && c.releaseNote != "" {
		g.releaseNote = fmt.Sprintf("цикл %d: %s", g.cycles, c.releaseNote)
	}
}

// summaries — квантили объединённых выборок TTFB; N — точная сумма
// наблюдений по циклам (резервуар может сэмплировать только при >200000).
func (g *longDStatsAgg) summaries() (reserve, proxy latencySummary) {
	reserve = g.reserveTTFB.summary()
	proxy = g.proxyTTFB.summary()
	if g.reserveSeen == 0 {
		reserve = latencySummary{}
	} else {
		reserve.N = int(g.reserveSeen)
	}
	if g.proxySeen == 0 {
		proxy = latencySummary{}
	} else {
		proxy.N = int(g.proxySeen)
	}
	return reserve, proxy
}

func measureDLong(rc runConfig, spec scenarioSpec, repeat, order int, logf func(string)) (Result, error) {
	// rc.duration учитывает -long-dur/-steady так же, как EffectiveSec отчёта.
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
	res := Result{Scenario: "long", Variant: "D", Repeat: repeat, Order: order, DurationMs: dur.Milliseconds(), WarmupMs: 0}

	echoCfg := echoConfig{TCPListeners: 4}
	echoA, err := startEchoProc(echoCfg)
	if err != nil {
		return res, err
	}
	echoB, err := startEchoProc(echoCfg)
	if err != nil {
		echoA.stop()
		return res, err
	}
	exitACfg, exitBCfg := dUpstreamConfigs("long", rc, 0, echoA, echoB, "")
	exitA, err := startUpstreamProc(exitACfg)
	if err != nil {
		echoA.stop()
		echoB.stop()
		return res, err
	}
	exitB, err := startUpstreamProc(exitBCfg)
	if err != nil {
		exitA.stop()
		echoA.stop()
		echoB.stop()
		return res, err
	}
	probe, err := startProbeServer()
	if err != nil {
		exitB.stop()
		exitA.stop()
		echoA.stop()
		echoB.stop()
		return res, err
	}
	defer func() {
		if probe != nil {
			probe.close()
		}
		if echoA != nil {
			echoA.stop()
		}
		if echoB != nil {
			echoB.stop()
		}
		if exitA != nil {
			exitA.stop()
		}
		if exitB != nil {
			exitB.stop()
		}
	}()
	upstreams := map[string]flowproxy.UpstreamConfig{
		"proxy":    {Tag: "proxy", Addr: exitA.addr, Username: upUser, Password: upPass},
		reserveTag: {Tag: reserveTag, Addr: exitB.addr, Username: upUser, Password: upPass},
	}
	reach := map[string]any{"mode": "profiles", "active_checks": "off", "persist": false}

	smp := &sampler{}
	smp.begin(nil)
	wall0 := time.Now()
	cpu0 := processCPU()
	var totalSent, totalRecv int64
	var p50s, p95s, p99s, rssSeries []float64
	var gSeries, fdSeries []int
	var restarts int
	var lastErr error
	var allReleased = true
	var releasedNote string
	var gBaseFirst, fdBaseFirst, gAfterLast, fdAfterLast, fdPeak int
	var maxStop int64
	var sumCounters daemon.LabCounters
	agg := newLongDStatsAgg(uint64(rc.Seed) ^ 0x99)
	var activeBefore, activeAfter, udpBefore, udpAfter int64
	var flowsAfter int
	releasedSet := false

	for c := 0; c < cycles; c++ {
		auto, aerr := dAutomation("browser")
		if aerr != nil {
			lastErr = aerr
			break
		}
		a, cleanupFn, serr := daemon.NewLabSession(daemon.LabOptions{
			Automation: auto, Reachability: reach, QualityTestTargets: []string{probe.url},
			AllowLoopback: true, TLSConfig: probe.clientTLS,
		})
		if serr != nil {
			lastErr = serr
			break
		}
		dialTCP, dialUDP := dExitDials(upstreams)
		a.ConfigureExitsWithUDP(dExits(), dialTCP, dialUDP)
		col := newDCollector(a, uint64(rc.Seed+int64(c))^0x77)
		proxySrv, socksAddr, perr := startDProxy(upstreams, col, a)
		if perr != nil {
			cleanupFn()
			lastErr = perr
			break
		}
		wireSessionFlows(a, proxySrv)
		a.Ready()
		restarts++
		runtime.GC()
		bg := runtime.NumGoroutine()
		bfd := processFDs()
		if !releasedSet {
			gBaseFirst, fdBaseFirst = bg, bfd
			releasedSet = true
		}
		gc := genConfig{
			Scenario: "browser", Variant: "D", DurationMs: activeMs, Seed: rc.Seed + int64(c),
			EchoTCP: echoA.ready.TCP, EchoUDP: echoA.ready.UDP,
			Rate: longRate, Size: longSize, MaxInFlight: 32,
			SocksAddr: socksAddr, SocksUser: socksUser, SocksPass: socksPass,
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
		cnt := a.LabCounters()
		sumCounters.ScheduledProbes += cnt.ScheduledProbes
		sumCounters.ScheduledDropped += cnt.ScheduledDropped
		sumCounters.QualityRequests += cnt.QualityRequests
		sumCounters.QualityRuns += cnt.QualityRuns
		sumCounters.Attempts += cnt.Attempts
		sumCounters.OK += cnt.OK
		sumCounters.Failed += cnt.Failed
		sumCounters.Skipped += cnt.Skipped
		sumCounters.TCPBytes += cnt.TCPBytes
		sumCounters.UDPBytes += cnt.UDPBytes
		sumCounters.UDPPackets += cnt.UDPPackets
		if len(cnt.SkipReasons) > 0 {
			if sumCounters.SkipReasons == nil {
				sumCounters.SkipReasons = map[string]int64{}
			}
			for k, n := range cnt.SkipReasons {
				sumCounters.SkipReasons[k] += n
			}
		}
		waitDeadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(waitDeadline) && (proxySrv.Active() > 0 || proxySrv.ActiveUDP() > 0 || len(proxySrv.Flows()) > 0) {
			time.Sleep(10 * time.Millisecond)
		}
		activeBefore, udpBefore = proxySrv.Active(), proxySrv.ActiveUDP()
		stopCycle := time.Now()
		_ = proxySrv.Close()
		a.Retire()
		cleanupFn()
		var cg, cfd int
		ok := false
		deadline := time.Now().Add(10 * time.Second)
		for {
			runtime.GC()
			cg = runtime.NumGoroutine()
			cfd = processFDs()
			ok, releasedNote = computeReleased(runtime.GOOS, proxySrv.Active(), proxySrv.ActiveUDP(), len(proxySrv.Flows()), bg, cg, bfd, cfd)
			if ok || !time.Now().Before(deadline) {
				break
			}
			time.Sleep(50 * time.Millisecond)
		}
		activeAfter, udpAfter, flowsAfter = proxySrv.Active(), proxySrv.ActiveUDP(), len(proxySrv.Flows())
		if !ok {
			allReleased = false
		}
		gAfterLast, fdAfterLast = cg, cfd
		if cfd > fdPeak {
			fdPeak = cfd
		}
		if ms := time.Since(stopCycle).Milliseconds(); ms > maxStop {
			maxStop = ms
		}
		gSeries = append(gSeries, cg)
		fdSeries = append(fdSeries, cfd)
		cDec, cTCP, cUDP, cSw, cReserve, _, cRTTFB, cPTTFB, cRraw, cPraw := col.snapshotRaw()
		agg.add(dCycleStats{
			decisions: cDec, decisionsTCP: cTCP, decisionsUDP: cUDP,
			switches: cSw, reserveFlows: cReserve,
			reserveTTFB: cRTTFB, proxyTTFB: cPTTFB, reserveRaw: cRraw, proxyRaw: cPraw,
			activeBefore: activeBefore, activeAfter: activeAfter,
			udpBefore: udpBefore, udpAfter: udpAfter,
			flowsAfterClose: flowsAfter, releaseNote: releasedNote,
		})
		time.Sleep(time.Duration(pauseMs) * time.Millisecond)
		rssSeries = append(rssSeries, float64(processRSS())/1048576)
	}
	wall1 := time.Now()
	cpu1 := processCPU()
	snap := smp.end()

	if snap.peakFDs > fdPeak {
		fdPeak = snap.peakFDs
	}
	rTTFB, pTTFB := agg.summaries()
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
	res.Switches = agg.switches
	res.LatencyN = len(p50s)
	if len(p50s) > 0 {
		res.P50Ms, res.P95Ms, res.P99Ms = meanOf(p50s), meanOf(p95s), meanOf(p99s)
	}
	res.LatencyUnit = "connection (среднее по циклам)"
	res.D = &DStats{
		Decisions: agg.decisions, DecisionsTCP: agg.decisionsTCP, DecisionsUDP: agg.decisionsUDP,
		// SwitchAtMs для long не заполняется: у каждого цикла своя сессия и
		// своё время до смены; вердикты long его не используют.
		Switches: agg.switches, SwitchAtMs: 0, ReserveFlows: agg.reserveFlows,
		ReserveTTFB: rTTFB, ProxyTTFB: pTTFB,
		Counters:       sumCounters,
		GoroutinesBase: gBaseFirst, GoroutinesAfterClose: gAfterLast,
		FDsBase: fdBaseFirst, FDsAfterClose: fdAfterLast, FDsPeak: fdPeak,
		ActiveBefore: agg.activeBefore, ActiveAfter: agg.activeAfter,
		UDPBefore: agg.udpBefore, UDPAfter: agg.udpAfter,
		FlowsAfterClose: agg.flowsAfterClose, StopMs: maxStop,
		Released: allReleased && restarts > 0, ReleaseNote: agg.releaseNote,
		GoroutinesSeries: gSeries, FDSeries: fdSeries,
	}
	if lastErr != nil {
		res.ErrorsSample = appendErr(res.ErrorsSample, lastErr.Error())
	}
	return res, nil
}
