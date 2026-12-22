//go:build lab

package main

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/netip"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/component/flowproxy"
)

// genPhaseResult — итог одной фазы потокового сценария (throttle).
type genPhaseResult struct {
	DurationMs int64          `json:"durationMs"`
	BytesSent  int64          `json:"bytesSent"`
	BytesRecv  int64          `json:"bytesRecv"`
	Latency    latencySummary `json:"latency"`
}

type genResult struct {
	Scenario     string           `json:"scenario"`
	Variant      string           `json:"variant"`
	DurationMs   int64            `json:"durationMs"`
	WallMs       int64            `json:"wallMs"`
	BytesSent    int64            `json:"bytesSent"`
	BytesRecv    int64            `json:"bytesRecv"`
	Conns        int64            `json:"conns"`
	ConnsOK      int64            `json:"connsOk"`
	Errors       int64            `json:"errors"`
	VerifyErrors int64            `json:"verifyErrors,omitempty"`
	ErrorsSample []string         `json:"errorsSample,omitempty"`
	PacketsSent  int64            `json:"packetsSent,omitempty"`
	PacketsRecv  int64            `json:"packetsRecv,omitempty"`
	PacketsLost  int64            `json:"packetsLost,omitempty"`
	Latency      latencySummary   `json:"latency"`
	LatencyUnit  string           `json:"latencyUnit"`
	Phases       []genPhaseResult `json:"phases,omitempty"`
	MaxInFlight  int64            `json:"maxInFlight"`
	Fatal        string           `json:"fatal,omitempty"`
}

func appendErr(sample []string, s string) []string {
	if len(sample) < 5 {
		return append(sample, s)
	}
	return sample
}

func runGenHelper(b64 string) int {
	var cfg genConfig
	if err := decodeCfg(b64, &cfg); err != nil {
		fmt.Fprintln(os.Stderr, "gen:", err)
		return 2
	}
	res := executeGen(cfg)
	out, _ := json.Marshal(res)
	fmt.Println(string(out))
	return 0
}

func executeGen(cfg genConfig) (res genResult) {
	res = genResult{Scenario: cfg.Scenario, Variant: cfg.Variant, DurationMs: cfg.DurationMs}
	defer func() {
		if r := recover(); r != nil {
			res.Fatal = fmt.Sprintf("panic: %v", r)
		}
	}()
	d := &genDialer{cfg: cfg}
	var err error
	switch cfg.Scenario {
	case "idle":
		time.Sleep(time.Duration(cfg.DurationMs) * time.Millisecond)
		res.WallMs = cfg.DurationMs
		return res
	case "browser", "massConnect", "failover":
		res.LatencyUnit = "connection"
		err = genConnBurst(&cfg, d, &res)
	case "game":
		res.LatencyUnit = "datagram-rtt"
		err = genGame(&cfg, d, &res)
	case "bulk":
		res.LatencyUnit = "chunk-rtt"
		err = genBulk(&cfg, d, &res)
	case "video":
		res.LatencyUnit = "chunk-rtt"
		err = genVideo(&cfg, d, &res)
	case "throttle":
		res.LatencyUnit = "chunk-rtt"
		err = genThrottle(&cfg, d, &res)
	case "mixed":
		res.LatencyUnit = "connection+datagram-rtt"
		err = genMixed(&cfg, d, &res)
	default:
		err = fmt.Errorf("неизвестный сценарий %q", cfg.Scenario)
	}
	if err != nil {
		res.Fatal = err.Error()
	}
	return res
}

// ---------- путь: напрямую (A) или через SOCKS5 flowproxy (B/C) ----------

type genDialer struct {
	cfg genConfig
}

func socksClientHandshake(conn net.Conn, user, pass string) error {
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	// Приветствие: только user/pass.
	if _, err := conn.Write([]byte{5, 1, 2}); err != nil {
		return err
	}
	var g [2]byte
	if _, err := io.ReadFull(conn, g[:]); err != nil {
		return err
	}
	if g[0] != 5 || g[1] != 2 {
		return fmt.Errorf("socks greeting rejected: %v", g)
	}
	ub := make([]byte, 0, 3+len(user)+len(pass))
	ub = append(ub, 1, byte(len(user)))
	ub = append(ub, user...)
	ub = append(ub, byte(len(pass)))
	ub = append(ub, pass...)
	if _, err := conn.Write(ub); err != nil {
		return err
	}
	var a [2]byte
	if _, err := io.ReadFull(conn, a[:]); err != nil {
		return err
	}
	if a[0] != 1 || a[1] != 0 {
		return fmt.Errorf("socks auth rejected: %v", a)
	}
	return nil
}

func (d *genDialer) dialTCP(target string) (net.Conn, error) {
	if d.cfg.Variant == "A" {
		return net.DialTimeout("tcp", target, 5*time.Second)
	}
	conn, err := net.DialTimeout("tcp", d.cfg.SocksAddr, 5*time.Second)
	if err != nil {
		return nil, err
	}
	if err := socksClientHandshake(conn, d.cfg.SocksUser, d.cfg.SocksPass); err != nil {
		conn.Close()
		return nil, err
	}
	ap, err := netip.ParseAddrPort(target)
	if err != nil {
		conn.Close()
		return nil, err
	}
	if _, err := conn.Write(flowproxy.WriteRequestBytes(1, ap)); err != nil {
		conn.Close()
		return nil, err
	}
	rep, _, err := flowproxy.ReadResponse(conn)
	if err != nil {
		conn.Close()
		return nil, err
	}
	if rep != 0 {
		conn.Close()
		return nil, fmt.Errorf("socks connect rep=%d", rep)
	}
	_ = conn.SetDeadline(time.Time{})
	return conn, nil
}

type udpPath struct {
	data    *net.UDPConn
	control net.Conn
	header  []byte
}

func (p *udpPath) close() {
	_ = p.data.Close()
	if p.control != nil {
		_ = p.control.Close()
	}
}

func buildSocksUDPHeader(ap netip.AddrPort) []byte {
	a4 := ap.Addr().As4()
	h := make([]byte, 10)
	h[3] = 0x01
	copy(h[4:8], a4[:])
	binary.BigEndian.PutUint16(h[8:10], ap.Port())
	return h
}

// socksUDPPayload вырезает полезную нагрузку из SOCKS5 UDP-датаграммы.
func socksUDPPayload(b []byte) ([]byte, bool) {
	if len(b) < 4 || b[0] != 0 || b[1] != 0 || b[2] != 0 {
		return nil, false
	}
	switch b[3] {
	case 0x01:
		if len(b) < 10 {
			return nil, false
		}
		return b[10:], true
	case 0x04:
		if len(b) < 22 {
			return nil, false
		}
		return b[22:], true
	}
	return nil, false
}

func (d *genDialer) openUDP(target string) (*udpPath, error) {
	if d.cfg.Variant == "A" {
		ap, err := netip.ParseAddrPort(target)
		if err != nil {
			return nil, err
		}
		c, err := net.DialUDP("udp", nil, net.UDPAddrFromAddrPort(ap))
		if err != nil {
			return nil, err
		}
		return &udpPath{data: c}, nil
	}
	conn, err := net.DialTimeout("tcp", d.cfg.SocksAddr, 5*time.Second)
	if err != nil {
		return nil, err
	}
	if err := socksClientHandshake(conn, d.cfg.SocksUser, d.cfg.SocksPass); err != nil {
		conn.Close()
		return nil, err
	}
	if _, err := conn.Write(flowproxy.WriteRequestBytes(3, netip.MustParseAddrPort("0.0.0.0:0"))); err != nil {
		conn.Close()
		return nil, err
	}
	rep, bound, err := flowproxy.ReadResponse(conn)
	if err != nil || rep != 0 || bound.Port() == 0 {
		conn.Close()
		if err != nil {
			return nil, err
		}
		return nil, fmt.Errorf("socks udp associate rep=%d", rep)
	}
	_ = conn.SetDeadline(time.Time{})
	c, err := net.DialUDP("udp", nil, net.UDPAddrFromAddrPort(bound))
	if err != nil {
		conn.Close()
		return nil, err
	}
	ap, err := netip.ParseAddrPort(target)
	if err != nil {
		c.Close()
		conn.Close()
		return nil, err
	}
	return &udpPath{data: c, control: conn, header: buildSocksUDPHeader(ap)}, nil
}

// ---------- общие мелочи ----------

func sleepUntil(t time.Time) {
	if d := time.Until(t); d > 0 {
		time.Sleep(d)
	}
}

func fillPattern(b []byte, seed int64) {
	rng := rand.New(rand.NewPCG(uint64(seed), 0x9e3779b97f4a7c15))
	for i := range b {
		b[i] = byte(rng.Uint32())
	}
}

// ---------- browser / massConnect: новые TCP-соединения с темпом Rate/с ----------

func genConnBurst(cfg *genConfig, d *genDialer, res *genResult) error {
	start := time.Now()
	n := int(int64(cfg.Rate) * cfg.DurationMs / 1000)
	if n < 1 {
		n = 1
	}
	if cfg.MaxInFlight <= 0 {
		cfg.MaxInFlight = 64
	}
	interval := time.Second / time.Duration(cfg.Rate)
	sem := make(chan struct{}, cfg.MaxInFlight)
	var wg sync.WaitGroup
	lat := cfg.lat
	if lat == nil {
		lat = newLatRec(200000, uint64(cfg.Seed)^0x1234)
	}
	pattern := make([]byte, cfg.Size)
	fillPattern(pattern[8:], cfg.Seed)
	var okCount, bytesSent, bytesRecv, errCount, verifyErr atomic.Int64
	var inFlight, maxInFlight atomic.Int64
	var errMu sync.Mutex
	addErr := func(s string) {
		errCount.Add(1)
		errMu.Lock()
		res.ErrorsSample = appendErr(res.ErrorsSample, s)
		errMu.Unlock()
	}
	for i := 0; i < n; i++ {
		sleepUntil(start.Add(time.Duration(i) * interval))
		sem <- struct{}{}
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			defer func() { <-sem }()
			cur := inFlight.Add(1)
			defer inFlight.Add(-1)
			for {
				m := maxInFlight.Load()
				if cur <= m || maxInFlight.CompareAndSwap(m, cur) {
					break
				}
			}
			target := cfg.EchoTCP[i%len(cfg.EchoTCP)]
			buf := make([]byte, cfg.Size)
			copy(buf, pattern)
			binary.BigEndian.PutUint64(buf[:8], uint64(i))
			t0 := nowNanos()
			conn, err := d.dialTCP(target)
			if err != nil {
				addErr("dial: " + err.Error())
				return
			}
			_ = conn.SetDeadline(time.Now().Add(30 * time.Second))
			if err := writeAll(conn, buf); err != nil {
				conn.Close()
				addErr("write: " + err.Error())
				return
			}
			rx := make([]byte, cfg.Size)
			if _, err := io.ReadFull(conn, rx); err != nil {
				conn.Close()
				addErr("read: " + err.Error())
				return
			}
			conn.Close()
			if !bytes.Equal(buf, rx) {
				verifyErr.Add(1)
				addErr("payload mismatch")
				return
			}
			bytesSent.Add(int64(cfg.Size))
			bytesRecv.Add(int64(cfg.Size))
			okCount.Add(1)
			lat.add(float64(nowNanos()-t0) / 1e6)
		}(i)
	}
	wg.Wait()
	res.Conns = int64(n)
	res.ConnsOK = okCount.Load()
	res.Errors = errCount.Load()
	res.VerifyErrors = verifyErr.Load()
	res.BytesSent = bytesSent.Load()
	res.BytesRecv = bytesRecv.Load()
	res.MaxInFlight = maxInFlight.Load()
	res.Latency = lat.summary()
	res.WallMs = time.Since(start).Milliseconds()
	return nil
}

// ---------- game: UDP 120 датаграмм/с, RTT и потери по номеру в полезной нагрузке ----------

func genGame(cfg *genConfig, d *genDialer, res *genResult) error {
	path, err := d.openUDP(cfg.EchoUDP)
	if err != nil {
		return fmt.Errorf("udp open: %w", err)
	}
	defer path.close()
	start := time.Now()
	n := int(int64(cfg.Rate) * cfg.DurationMs / 1000)
	if n < 1 {
		n = 1
	}
	times := make([]atomic.Int64, n)
	got := make([]atomic.Bool, n)
	var recv, sent, errs atomic.Int64
	lat := cfg.lat
	if lat == nil {
		lat = newLatRec(200000, uint64(cfg.Seed)^0x55)
	}
	stopRead := make(chan struct{})
	var readerWG sync.WaitGroup
	readerWG.Add(1)
	go func() {
		defer readerWG.Done()
		rb := make([]byte, 4096)
		for {
			select {
			case <-stopRead:
				return
			default:
			}
			_ = path.data.SetReadDeadline(time.Now().Add(100 * time.Millisecond))
			k, rerr := path.data.Read(rb)
			if rerr != nil {
				if ne, ok := rerr.(net.Error); ok && ne.Timeout() {
					select {
					case <-stopRead:
						return
					default:
						continue
					}
				}
				return
			}
			payload := rb[:k]
			if len(path.header) > 0 {
				p, ok := socksUDPPayload(rb[:k])
				if !ok {
					continue
				}
				payload = p
			}
			if len(payload) < 8 {
				continue
			}
			seq := binary.BigEndian.Uint64(payload[:8])
			if seq >= uint64(n) {
				continue
			}
			sentAt := times[seq].Load()
			if sentAt == 0 {
				continue
			}
			if got[seq].CompareAndSwap(false, true) {
				recv.Add(1)
				lat.add(float64(nowNanos()-sentAt) / 1e6)
			}
		}
	}()

	interval := time.Second / time.Duration(cfg.Rate)
	buf := make([]byte, len(path.header)+cfg.Size)
	if len(path.header) > 0 {
		copy(buf, path.header)
	}
	fillPattern(buf[len(path.header)+8:], cfg.Seed)
	for i := 0; i < n; i++ {
		sleepUntil(start.Add(time.Duration(i) * interval))
		binary.BigEndian.PutUint64(buf[len(path.header):], uint64(i))
		times[i].Store(nowNanos())
		if _, werr := path.data.Write(buf); werr != nil {
			errs.Add(1)
			select {
			case <-stopRead:
			default:
				if errs.Load() <= 3 {
					res.ErrorsSample = appendErr(res.ErrorsSample, "udp write: "+werr.Error())
				}
			}
			continue
		}
		sent.Add(1)
	}
	time.Sleep(gameGrace)
	close(stopRead)
	path.close()
	readerWG.Wait()

	res.PacketsSent = sent.Load()
	res.PacketsRecv = recv.Load()
	res.PacketsLost = res.PacketsSent - res.PacketsRecv
	res.BytesSent = res.PacketsSent * int64(cfg.Size)
	res.BytesRecv = res.PacketsRecv * int64(cfg.Size)
	res.Errors = errs.Load()
	res.Latency = lat.summary()
	res.WallMs = time.Since(start).Milliseconds()
	return nil
}

// ---------- mixed (§6): смешанный TCP/UDP поток одновременно ----------

// genMixed запускает два потока одного генератора: TCP-соединения с bursts
// (как browser) и UDP-датаграммы (как game) через тот же путь (SOCKS или
// напрямую для A). Задержки обоих потоков собираются в общий резервуар.
func genMixed(cfg *genConfig, _ *genDialer, res *genResult) error {
	shared := cfg.lat
	if shared == nil {
		shared = newLatRec(200000, uint64(cfg.Seed)^0x99)
	}
	tcpCfg := *cfg
	tcpCfg.Scenario = "browser"
	tcpCfg.Rate, tcpCfg.Size, tcpCfg.MaxInFlight = mixedTCPRate, mixedTCPSize, mixedTCPMaxInFlight
	tcpCfg.lat = shared
	udpCfg := *cfg
	udpCfg.Scenario = "game"
	udpCfg.Rate, udpCfg.Size = mixedUDPRate, mixedUDPSize
	udpCfg.lat = shared

	var wg sync.WaitGroup
	var tcpRes, udpRes genResult
	wg.Add(2)
	go func() { defer wg.Done(); tcpRes = executeGen(tcpCfg) }()
	go func() { defer wg.Done(); udpRes = executeGen(udpCfg) }()
	wg.Wait()
	if tcpRes.Fatal != "" {
		return fmt.Errorf("tcp: %s", tcpRes.Fatal)
	}
	if udpRes.Fatal != "" {
		return fmt.Errorf("udp: %s", udpRes.Fatal)
	}
	res.Conns = tcpRes.Conns
	res.ConnsOK = tcpRes.ConnsOK
	res.Errors = tcpRes.Errors + udpRes.Errors
	res.VerifyErrors = tcpRes.VerifyErrors + udpRes.VerifyErrors
	res.BytesSent = tcpRes.BytesSent + udpRes.BytesSent
	res.BytesRecv = tcpRes.BytesRecv + udpRes.BytesRecv
	res.PacketsSent = udpRes.PacketsSent
	res.PacketsRecv = udpRes.PacketsRecv
	res.PacketsLost = udpRes.PacketsLost
	res.ErrorsSample = append(tcpRes.ErrorsSample, udpRes.ErrorsSample...)
	res.MaxInFlight = tcpRes.MaxInFlight
	res.Latency = shared.summary()
	res.WallMs = tcpRes.WallMs
	if udpRes.WallMs > res.WallMs {
		res.WallMs = udpRes.WallMs
	}
	return nil
}

// ---------- потоковый читатель порций (эхо в том же порядке, TCP упорядочен) ----------

type chunkReader struct {
	conn       net.Conn
	chunk      int
	maxChunks  int
	sentAt     []atomic.Int64
	slots      chan struct{}
	done       chan struct{}
	stop       atomic.Bool
	recvBytes  atomic.Int64
	recvChunks atomic.Int64
	mismatches atomic.Int64
	errStr     atomic.Value
	onChunk    func(idx int, rttMs float64, now time.Time)
	wg         sync.WaitGroup
}

// sentAt хранит метку отправки nowNanos(): стенное время time.Now() на
// Windows бывает округлено до ~0,5 мс и для долей миллисекунды не годится.
func startChunkReader(conn net.Conn, chunk, maxChunks, window int, sentAt []atomic.Int64, onChunk func(idx int, rttMs float64, now time.Time)) *chunkReader {
	r := &chunkReader{conn: conn, chunk: chunk, maxChunks: maxChunks, sentAt: sentAt, slots: make(chan struct{}, window), done: make(chan struct{}), onChunk: onChunk}
	r.wg.Add(1)
	go func() {
		defer r.wg.Done()
		defer close(r.done)
		buf := make([]byte, chunk)
		for idx := 0; idx < maxChunks; idx++ {
			if _, err := io.ReadFull(conn, buf); err != nil {
				if !r.stop.Load() {
					r.errStr.Store(err.Error())
				}
				return
			}
			now := time.Now()
			if chunk >= 8 {
				if seq := binary.BigEndian.Uint64(buf[:8]); seq != uint64(idx) {
					r.mismatches.Add(1)
				}
			}
			r.recvBytes.Add(int64(chunk))
			r.recvChunks.Add(1)
			<-r.slots
			if r.onChunk != nil {
				r.onChunk(idx, float64(nowNanos()-r.sentAt[idx].Load())/1e6, now)
			}
		}
	}()
	return r
}

func (r *chunkReader) acquireSlot() bool {
	select {
	case r.slots <- struct{}{}:
		return true
	case <-r.done:
		return false
	}
}

// acquireSlotUntil ждёт слот окна, но не дольше deadline: иначе генератор
// на медленном канале «висит» в ожидании слота после конца замера.
func (r *chunkReader) acquireSlotUntil(deadline time.Time) bool {
	select {
	case r.slots <- struct{}{}:
		return true
	case <-r.done:
		return false
	default:
	}
	d := time.Until(deadline)
	if d <= 0 {
		return false
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case r.slots <- struct{}{}:
		return true
	case <-r.done:
		return false
	case <-timer.C:
		return false
	}
}

func (r *chunkReader) errString() string {
	if v := r.errStr.Load(); v != nil {
		if s, ok := v.(string); ok {
			return s
		}
	}
	return ""
}

func (r *chunkReader) got() int64 { return r.recvChunks.Load() }

// ---------- bulk: 100 Мбит/с ровным темпом, окно порций в полёте ----------

func genBulk(cfg *genConfig, d *genDialer, res *genResult) error {
	conn, err := d.dialTCP(cfg.EchoTCP[0])
	if err != nil {
		return fmt.Errorf("dial: %w", err)
	}
	defer conn.Close()
	start := time.Now()
	chunk := cfg.ChunkSize
	totalChunks := int(float64(cfg.RateBps) * float64(cfg.DurationMs) / 1000 / float64(chunk))
	if totalChunks < 1 {
		totalChunks = 1
	}
	if cfg.MaxChunks > 0 && totalChunks > cfg.MaxChunks {
		totalChunks = cfg.MaxChunks
	}
	sentAt := make([]atomic.Int64, totalChunks)
	lat := newLatRec(200000, uint64(cfg.Seed)^0x77)
	r := startChunkReader(conn, chunk, totalChunks, cfg.Window, sentAt, func(idx int, rtt float64, now time.Time) { lat.add(rtt) })
	buf := make([]byte, chunk)
	fillPattern(buf[8:], cfg.Seed)
	var sent atomic.Int64
	var errs int64
	stopped := false
	for i := 0; i < totalChunks; i++ {
		at := start.Add(time.Duration(float64(int64(i)*int64(chunk)) / float64(cfg.RateBps) * 1e9))
		sleepUntil(at)
		if !r.acquireSlot() {
			stopped = true
			break
		}
		binary.BigEndian.PutUint64(buf[:8], uint64(i))
		sentAt[i].Store(nowNanos())
		if werr := writeAll(conn, buf); werr != nil {
			errs++
			res.ErrorsSample = appendErr(res.ErrorsSample, "write: "+werr.Error())
			break
		}
		sent.Add(int64(chunk))
	}
	// Хвост: ждём подтверждения эхом всех отправленных порций (до 2 с).
	dl := time.Now().Add(2 * time.Second)
	for !stopped && r.got() < sent.Load()/int64(chunk) && time.Now().Before(dl) {
		time.Sleep(time.Millisecond)
	}
	r.stop.Store(true)
	_ = conn.Close()
	r.wg.Wait()

	res.Conns, res.ConnsOK = 1, 1
	res.BytesSent = sent.Load()
	res.BytesRecv = r.recvBytes.Load()
	res.VerifyErrors = r.mismatches.Load()
	res.Errors = int64(errs)
	if es := r.errString(); es != "" {
		res.Errors++
		res.ErrorsSample = appendErr(res.ErrorsSample, "read: "+es)
	}
	res.Latency = lat.summary()
	res.WallMs = time.Since(start).Milliseconds()
	return nil
}

// ---------- video: порции 8 с с паузой 2.5 с; пауза = нет записи, соединение живо ----------

func genVideo(cfg *genConfig, d *genDialer, res *genResult) error {
	conn, err := d.dialTCP(cfg.EchoTCP[0])
	if err != nil {
		return fmt.Errorf("dial: %w", err)
	}
	defer conn.Close()
	start := time.Now()
	end := start.Add(time.Duration(cfg.DurationMs) * time.Millisecond)
	chunk := cfg.ChunkSize
	maxChunks := cfg.MaxChunks
	if maxChunks <= 0 {
		maxChunks = 1 << 20
	}
	sentAt := make([]atomic.Int64, maxChunks)
	lat := newLatRec(200000, uint64(cfg.Seed)^0x88)
	r := startChunkReader(conn, chunk, maxChunks, cfg.Window, sentAt, func(idx int, rtt float64, now time.Time) { lat.add(rtt) })
	buf := make([]byte, chunk)
	fillPattern(buf[8:], cfg.Seed)
	burst := time.Duration(cfg.BurstMs) * time.Millisecond
	pause := time.Duration(cfg.PauseMs) * time.Millisecond
	if burst <= 0 {
		burst = time.Second
	}
	drain := func(n int64) {
		dl := time.Now().Add(400 * time.Millisecond)
		for r.got() < n && time.Now().Before(dl) {
			time.Sleep(time.Millisecond)
		}
	}
	idx := 0
	var sent atomic.Int64
	var errs int64
	stopped := false
loop:
	for {
		now := time.Now()
		if !now.Before(end) {
			break
		}
		burstStart := now
		burstEnd := burstStart.Add(burst)
		if burstEnd.After(end) {
			burstEnd = end
		}
		bi := 0
		for {
			at := burstStart.Add(time.Duration(float64(int64(bi)*int64(chunk)) / float64(cfg.RateBps) * 1e9))
			if !at.Before(burstEnd) {
				break
			}
			sleepUntil(at)
			if !time.Now().Before(end) {
				break
			}
			if idx >= maxChunks || !r.acquireSlot() {
				stopped = true
				break loop
			}
			binary.BigEndian.PutUint64(buf[:8], uint64(idx))
			sentAt[idx].Store(nowNanos())
			if werr := writeAll(conn, buf); werr != nil {
				errs++
				res.ErrorsSample = appendErr(res.ErrorsSample, "write: "+werr.Error())
				stopped = true
				break loop
			}
			sent.Add(int64(chunk))
			idx++
			bi++
		}
		drain(int64(idx))
		if burstEnd.Before(end) {
			pauseEnd := burstEnd.Add(pause)
			if pauseEnd.After(end) {
				pauseEnd = end
			}
			sleepUntil(pauseEnd)
		}
	}
	if !stopped {
		drain(int64(idx))
	}
	r.stop.Store(true)
	_ = conn.Close()
	r.wg.Wait()

	res.Conns, res.ConnsOK = 1, 1
	res.BytesSent = sent.Load()
	res.BytesRecv = r.recvBytes.Load()
	res.VerifyErrors = r.mismatches.Load()
	res.Errors = int64(errs)
	res.Latency = lat.summary()
	res.WallMs = time.Since(start).Milliseconds()
	return nil
}

// ---------- throttle: генератор пишет максимально быстро, темп задаёт лимитер эха ----------

func genThrottle(cfg *genConfig, d *genDialer, res *genResult) error {
	conn, err := d.dialTCP(cfg.EchoTCP[0])
	if err != nil {
		return fmt.Errorf("dial: %w", err)
	}
	defer conn.Close()
	start := time.Now()
	p1 := time.Duration(cfg.Phase1Ms) * time.Millisecond
	p2 := time.Duration(cfg.Phase2Ms) * time.Millisecond
	end := start.Add(p1 + p2)
	chunk := cfg.ChunkSize
	maxChunks := cfg.MaxChunks
	if maxChunks <= 0 {
		maxChunks = 1 << 20
	}
	sentAt := make([]atomic.Int64, maxChunks)
	lat0 := newLatRec(100000, uint64(cfg.Seed)^0xa1)
	lat1 := newLatRec(100000, uint64(cfg.Seed)^0xa2)
	var recv0, recv1 atomic.Int64
	r := startChunkReader(conn, chunk, maxChunks, cfg.Window, sentAt, func(idx int, rtt float64, now time.Time) {
		if now.Sub(start) < p1 {
			lat0.add(rtt)
			recv0.Add(int64(chunk))
		} else {
			lat1.add(rtt)
			recv1.Add(int64(chunk))
		}
	})
	buf := make([]byte, chunk)
	fillPattern(buf[8:], cfg.Seed)
	var sent0, sent1 atomic.Int64
	var errs int64
	idx := 0
	for idx < maxChunks {
		if !time.Now().Before(end) {
			break
		}
		if !r.acquireSlotUntil(end) {
			break
		}
		binary.BigEndian.PutUint64(buf[:8], uint64(idx))
		sentAt[idx].Store(nowNanos())
		if werr := writeAll(conn, buf); werr != nil {
			errs++
			res.ErrorsSample = appendErr(res.ErrorsSample, "write: "+werr.Error())
			break
		}
		if time.Since(start) < p1 {
			sent0.Add(int64(chunk))
		} else {
			sent1.Add(int64(chunk))
		}
		idx++
	}
	r.stop.Store(true)
	_ = conn.Close()
	r.wg.Wait()

	res.Conns, res.ConnsOK = 1, 1
	res.Errors = int64(errs)
	res.VerifyErrors = r.mismatches.Load()
	res.BytesSent = sent0.Load() + sent1.Load()
	res.BytesRecv = r.recvBytes.Load()
	res.Phases = []genPhaseResult{
		{DurationMs: cfg.Phase1Ms, BytesSent: sent0.Load(), BytesRecv: recv0.Load(), Latency: lat0.summary()},
		{DurationMs: cfg.Phase2Ms, BytesSent: sent1.Load(), BytesRecv: recv1.Load(), Latency: lat1.summary()},
	}
	res.Latency = res.Phases[0].Latency
	res.WallMs = time.Since(start).Milliseconds()
	return nil
}
