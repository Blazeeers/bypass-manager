package flowproxy

import (
	"context"
	"errors"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"time"
)

// bufPool — пул буферов 16 КиБ для пересылки (план §4).
const copyBufSize = 16 * 1024

var bufPool = sync.Pool{New: func() any { b := make([]byte, copyBufSize); return &b }}

func getBuf() *[]byte {
	p := bufPool.Get().(*[]byte)
	return p
}

func putBuf(p *[]byte) {
	bufPool.Put(p)
}

// Stats — статистика пересылки соединения.
type Stats struct {
	RX atomic.Int64 // принято от клиента
	TX atomic.Int64 // передано клиенту
}

// LiveStats — живые счётчики пересылки (план §6). RX — полезные байты,
// успешно записанные во вход (клиент→вход), TX — успешно записанные
// клиенту (вход→клиент). Время — unixnano; 0 означает «события не было».
// Содержимое пакетов не копируется.
type LiveStats struct {
	RX        atomic.Int64
	TX        atomic.Int64
	LastRX    atomic.Int64 // время последней успешной записи RX
	LastTX    atomic.Int64 // время последней успешной записи TX
	FirstByte atomic.Int64 // время первого успешного байта TX (ответа входа)
}

// RelayResults — результат двусторонней пересылки.
type RelayResults struct {
	RX, TX int64
}

// Relay выполняет двустороннюю пересылку между client и upstream до
// завершения одного из направлений или отмены ctx. Возвращает результаты и
// ошибку. Отмена ограничивает ожидание незакрытого второго направления.
func Relay(ctx context.Context, client, upstream net.Conn, first ...func()) (RelayResults, error) {
	return RelayWithStats(ctx, client, upstream, nil, first...)
}

// RelayWithStats — Relay с живыми счётчиками stats (может быть nil).
// first вызывается один раз после первой успешной записи ответа входа
// клиенту.
func RelayWithStats(ctx context.Context, client, upstream net.Conn, stats *LiveStats, first ...func()) (RelayResults, error) {
	out := relayAdvanced(ctx, client, upstream, stats, first...)
	return out.results, out.err
}

type halfCopyResult struct {
	n        int64
	readErr  error
	writeErr error
}

func copyHalfDetailed(ctx context.Context, dst net.Conn, src net.Conn, stats *LiveStats, rx bool, first ...func()) halfCopyResult {
	buf := getBuf()
	defer putBuf(buf)
	b := *buf
	var total int64
	firstDone := rx || len(first) == 0 || first[0] == nil
	for {
		if ctx.Err() != nil {
			return halfCopyResult{n: total, readErr: ctx.Err()}
		}
		n, rerr := src.Read(b)
		if n > 0 {
			written, werr := dst.Write(b[:n])
			if werr != nil {
				return halfCopyResult{n: total, writeErr: werr}
			}
			if written > 0 {
				total += int64(written)
				now := time.Now().UnixNano()
				if stats != nil {
					if rx {
						stats.LastRX.Store(now)
						stats.RX.Add(int64(written))
					} else {
						stats.LastTX.Store(now)
						stats.FirstByte.CompareAndSwap(0, now)
						stats.TX.Add(int64(written))
					}
				}
				if !firstDone {
					firstDone = true
					first[0]()
				}
			}
		}
		if rerr != nil {
			if rerr == io.EOF {
				if cw, ok := dst.(interface{ CloseWrite() error }); ok {
					_ = cw.CloseWrite()
				}
				return halfCopyResult{n: total}
			}
			return halfCopyResult{n: total, readErr: rerr}
		}
	}
}

type relayOutcome struct {
	results       RelayResults
	err           error
	upstreamError error
}

// relayAdvanced retains the direction of the first copy error so the server
// can report an attributable upstream failure before any reply byte.
func relayAdvanced(ctx context.Context, client, upstream net.Conn, stats *LiveStats, first ...func()) relayOutcome {
	var res RelayResults
	var once sync.Once
	finish := func() {
		once.Do(func() {
			_ = client.Close()
			_ = upstream.Close()
		})
	}
	type half struct {
		upstreamSide bool
		res          halfCopyResult
	}
	errc := make(chan half, 2)
	var rx, tx int64
	var replied atomic.Bool
	firstReply := func() {
		replied.Store(true)
		if len(first) > 0 && first[0] != nil {
			first[0]()
		}
	}
	go func() {
		// client -> upstream (RX)
		r := copyHalfDetailed(ctx, upstream, client, stats, true)
		atomic.AddInt64(&rx, r.n)
		errc <- half{upstreamSide: false, res: r}
	}()
	go func() {
		// upstream -> client (TX)
		r := copyHalfDetailed(ctx, client, upstream, stats, false, firstReply)
		atomic.AddInt64(&tx, r.n)
		errc <- half{upstreamSide: true, res: r}
	}()
	upstreamCandidate := func(h half) error {
		if h.upstreamSide {
			return h.res.readErr
		}
		return h.res.writeErr
	}
	attributable := func(err error) bool {
		if err == nil || errors.Is(err, io.EOF) || errors.Is(err, context.Canceled) ||
			errors.Is(err, context.DeadlineExceeded) || errors.Is(err, net.ErrClosed) {
			return false
		}
		return ctx.Err() == nil
	}
	var firstHalf half
	select {
	case firstHalf = <-errc:
	case <-ctx.Done():
		finish()
		res.RX, res.TX = atomic.LoadInt64(&rx), atomic.LoadInt64(&tx)
		return relayOutcome{results: res, err: ctx.Err()}
	}
	if ctx.Err() == nil && !replied.Load() {
		candidate := upstreamCandidate(firstHalf)
		if attributable(candidate) {
			finish()
			res.RX, res.TX = atomic.LoadInt64(&rx), atomic.LoadInt64(&tx)
			return relayOutcome{results: res, upstreamError: candidate}
		}
	}
	// The second half may still surface an upstream reset after the client
	// half-closed first (EOF was copied cleanly in the other direction).
	var secondHalf *half
	timer := time.NewTimer(2 * time.Second)
	defer timer.Stop()
	var stopErr error
	select {
	case h := <-errc:
		secondHalf = &h
	case <-timer.C:
	case <-ctx.Done():
		stopErr = ctx.Err()
	}
	finish()
	res.RX, res.TX = atomic.LoadInt64(&rx), atomic.LoadInt64(&tx)
	if ctx.Err() == nil && stopErr == nil && !replied.Load() && secondHalf != nil {
		// Only attribute the second side after a clean client-side half-close
		// (client CloseWrite/EOF). A client read failure is cancellation, and
		// a clean upstream-side EOF is not an upstream fault.
		firstClientClean := !firstHalf.upstreamSide && firstHalf.res.readErr == nil && firstHalf.res.writeErr == nil
		if firstClientClean {
			if err := upstreamCandidate(*secondHalf); attributable(err) {
				return relayOutcome{results: res, upstreamError: err}
			}
		}
	}
	return relayOutcome{results: res, err: stopErr}
}
