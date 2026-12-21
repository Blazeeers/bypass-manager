package udpresponder

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"math"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/domain/quality"
)

// windowSlack — запас сверх окна переупорядочивания на доставку последних
// ответов и планировщик.
const windowSlack = 25 * time.Millisecond

// ErrBudgetExceeded — проба превысила байтовый лимит ClientConfig.MaxBytes
// (сумма фактически отправленных и принятых байт).
var ErrBudgetExceeded = errors.New("udpresponder: byte budget exceeded")

// ClientConfig — параметры активной UDP-пробы (план §3 п.4–5). Нулевые поля
// заменяются значениями DefaultClientConfig.
type ClientConfig struct {
	Packets       int           // пронумерованных запросов 1..Packets (30)
	MinPairs      int           // минимум пар для RTT и jitter (5)
	MinPackets    int           // минимум отправленных номеров для потерь (30)
	Interval      time.Duration // интервал между запросами (20 мс)
	ReorderWindow time.Duration // ожидание после последнего запроса (100 мс)
	Freshness     time.Duration // срок свежести метрик (120 с)
	Alpha         float64       // коэффициент EWMA jitter (1/16)
	PayloadBytes  int           // размер payload запроса (32)
	MaxBytes      int           // лимит tx+rx байт (64 КиБ)
}

// DefaultClientConfig — значения по плану §3 п.5.
func DefaultClientConfig() ClientConfig {
	return ClientConfig{
		Packets:       30,
		MinPairs:      5,
		MinPackets:    30,
		Interval:      20 * time.Millisecond,
		ReorderWindow: 100 * time.Millisecond,
		Freshness:     120 * time.Second,
		Alpha:         quality.JitterAlpha,
		PayloadBytes:  32,
		MaxBytes:      64 << 10,
	}
}

func (c ClientConfig) normalize() ClientConfig {
	d := DefaultClientConfig()
	if c.Packets <= 0 {
		c.Packets = d.Packets
	}
	if c.MinPairs <= 0 {
		c.MinPairs = d.MinPairs
	}
	if c.MinPackets <= 0 {
		c.MinPackets = d.MinPackets
	}
	if c.Interval <= 0 {
		c.Interval = d.Interval
	}
	if c.ReorderWindow <= 0 {
		c.ReorderWindow = d.ReorderWindow
	}
	if c.Freshness <= 0 {
		c.Freshness = d.Freshness
	}
	if math.IsNaN(c.Alpha) || math.IsInf(c.Alpha, 0) || c.Alpha <= 0 || c.Alpha > 1 {
		c.Alpha = d.Alpha
	}
	if c.PayloadBytes <= 0 {
		c.PayloadBytes = d.PayloadBytes
	}
	if c.PayloadBytes > MaxPayload {
		c.PayloadBytes = MaxPayload
	}
	if c.MaxBytes <= 0 {
		c.MaxBytes = d.MaxBytes
	}
	return c
}

// Observation — результат одной пробы. RTTMS/JitterMS/Loss невалидны при Err
// или недостатке данных (Pairs < MinPairs, Sent < MinPackets). Received —
// число уникальных полученных номеров (переставленные входят, дубли нет).
type Observation struct {
	RTTMS      quality.Metric
	JitterMS   quality.Metric
	Loss       quality.Metric
	Sent       int
	Received   int
	Reordered  int
	Duplicated int
	Pairs      int
	BytesTx    int
	BytesRx    int
	Session    uint64
	At         time.Time
	Err        string
}

// jitterEWMA — EWMA абсолютной разницы последовательных RTT (в порядке
// прихода): первая разница инициализирует значение, далее
// j += alpha * (|rtt[i]-rtt[i-1]| - j).
type jitterEWMA struct {
	alpha   float64
	prev    float64
	haveRTT bool
	have    bool
	value   float64
}

func (j *jitterEWMA) add(rtt float64) {
	if !j.haveRTT {
		j.prev = rtt
		j.haveRTT = true
		return
	}
	d := math.Abs(rtt - j.prev)
	j.prev = rtt
	if !j.have {
		j.value = d
		j.have = true
		return
	}
	j.value += j.alpha * (d - j.value)
}

func newSession() uint64 {
	var b [8]byte
	if _, err := rand.Read(b[:]); err == nil {
		if s := binary.BigEndian.Uint64(b[:]); s != 0 {
			return s
		}
	}
	return uint64(time.Now().UnixNano())
}

type readResult struct {
	received   int
	reordered  int
	duplicated int
	pairs      int
	bytesRx    int
	jitter     jitterEWMA
	rtts       []float64
	err        error
}

func readLoop(conn net.Conn, session uint64, cfg ClientConfig, bytesTx *atomic.Int64, mu *sync.Mutex, sentAt []time.Time) readResult {
	var res readResult
	res.jitter.alpha = cfg.Alpha
	buf := make([]byte, HeaderSize+MaxPayload+1)
	seen := make([]bool, cfg.Packets+1)
	maxSeq := uint32(0)
	for {
		n, err := conn.Read(buf)
		if err != nil {
			res.err = err
			return res
		}
		res.bytesRx += n
		if int64(res.bytesRx)+bytesTx.Load() > int64(cfg.MaxBytes) {
			res.err = ErrBudgetExceeded
			_ = conn.Close()
			return res
		}
		s, seq, _, derr := DecodeResponse(buf[:n])
		if derr != nil || s != session || seq == 0 || int(seq) > cfg.Packets {
			continue
		}
		mu.Lock()
		at := sentAt[seq]
		mu.Unlock()
		if at.IsZero() {
			continue
		}
		if seen[seq] {
			res.duplicated++
			continue
		}
		seen[seq] = true
		res.received++
		arrival := time.Now()
		if seq < maxSeq {
			res.reordered++
		} else {
			maxSeq = seq
		}
		rtt := float64(arrival.Sub(at)) / float64(time.Millisecond)
		if rtt < 0 {
			rtt = 0
		}
		res.pairs++
		res.rtts = append(res.rtts, rtt)
		res.jitter.add(rtt)
	}
}

// Probe выполняет одну серию из cfg.Packets нумерованных UDP-запросов к
// addr через один сокет dial(ctx, "udp", addr) и возвращает Observation.
//
// RTT считается только по совпавшей паре seq → монотонное время отправки;
// jitter — EWMA |Δ| последовательных RTT в порядке прихода (первая пара
// инициализирует); потери — доля номеров 1..Sent, не найденных после окна
// переупорядочивания (ReorderWindow + запас от последней отправки, не дольше
// ctx); дубли не увеличивают Received; перестановка — номер, пришедший после
// большего. Ошибка dial, отмена ctx или превышение MaxBytes → Observation с
// Err и невалидными метриками.
func Probe(ctx context.Context, dial func(ctx context.Context, network, addr string) (net.Conn, error), addr string, cfg ClientConfig) Observation {
	cfg = cfg.normalize()
	session := newSession()
	obs := Observation{Session: session, At: time.Now()}
	if err := ctx.Err(); err != nil {
		obs.Err = err.Error()
		return obs
	}
	conn, err := dial(ctx, "udp", addr)
	if err != nil {
		obs.Err = err.Error()
		return obs
	}

	var bytesTx atomic.Int64
	var mu sync.Mutex
	sentAt := make([]time.Time, cfg.Packets+1)
	results := make(chan readResult, 1)
	go func() { results <- readLoop(conn, session, cfg, &bytesTx, &mu, sentAt) }()

	stopWatch := make(chan struct{})
	var watchOnce sync.Once
	stopWatchFn := func() { watchOnce.Do(func() { close(stopWatch) }) }
	defer stopWatchFn()
	// Отмена ctx немедленно будит чтение и запись закрытием сокета.
	go func() {
		select {
		case <-ctx.Done():
			_ = conn.Close()
		case <-stopWatch:
		}
	}()

	sent := 0
	var lastSend time.Time
	var sendErr error
	payload := make([]byte, cfg.PayloadBytes)
	for seq := 1; seq <= cfg.Packets; seq++ {
		if cerr := ctx.Err(); cerr != nil {
			sendErr = cerr
			break
		}
		pkt := EncodeRequest(session, uint32(seq), payload)
		if int(bytesTx.Load())+len(pkt) > cfg.MaxBytes {
			sendErr = ErrBudgetExceeded
			break
		}
		mu.Lock()
		sentAt[seq] = time.Now()
		mu.Unlock()
		n, werr := conn.Write(pkt)
		if n > 0 {
			bytesTx.Add(int64(n))
		}
		if werr != nil {
			if cerr := ctx.Err(); cerr != nil {
				sendErr = cerr
			} else {
				sendErr = werr
			}
			break
		}
		sent++
		lastSend = time.Now()
		if seq < cfg.Packets {
			timer := time.NewTimer(cfg.Interval)
			select {
			case <-ctx.Done():
				timer.Stop()
				sendErr = ctx.Err()
			case <-timer.C:
			}
			if sendErr != nil {
				break
			}
		}
	}

	// Ждём окно переупорядочивания после последней отправки (не дольше ctx).
	if sendErr == nil {
		if wait := time.Until(lastSend.Add(cfg.ReorderWindow + windowSlack)); wait > 0 {
			timer := time.NewTimer(wait)
			select {
			case <-ctx.Done():
				sendErr = ctx.Err()
			case <-timer.C:
			}
			timer.Stop()
		}
	}
	_ = conn.Close()
	stopWatchFn()
	res := <-results

	obs.Sent = sent
	obs.BytesTx = int(bytesTx.Load())
	obs.BytesRx = res.bytesRx
	obs.Received = res.received
	obs.Reordered = res.reordered
	obs.Duplicated = res.duplicated
	obs.Pairs = res.pairs
	obs.At = time.Now()
	if sendErr == nil {
		if cerr := ctx.Err(); cerr != nil {
			sendErr = cerr
		}
	}
	if sendErr != nil {
		obs.Err = sendErr.Error()
		return obs
	}
	if res.err != nil && !errors.Is(res.err, net.ErrClosed) {
		obs.Err = res.err.Error()
		return obs
	}
	if res.pairs >= cfg.MinPairs {
		obs.RTTMS = quality.Measured(res.rtts[len(res.rtts)-1])
		if res.pairs >= 2 && res.jitter.have {
			obs.JitterMS = quality.Measured(res.jitter.value)
		}
	}
	if sent >= cfg.MinPackets {
		lost := sent - res.received
		if lost < 0 {
			lost = 0
		}
		obs.Loss = quality.Measured(float64(lost) / float64(sent))
	}
	return obs
}
