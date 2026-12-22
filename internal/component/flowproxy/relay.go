package flowproxy

import (
	"context"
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

// copyHalf копирует из src в dst с использованием пула буферов; учитывает
// half-close (CloseWrite) и отмену ctx. Возвращает число байт и ошибку
// (io.EOF — штатное завершение). В счётчики попадают только байты
// полностью успешного Write; колбэк first вызывается после первой успешной
// записи в направлении TX (ответ входа клиенту).
func copyHalf(ctx context.Context, dst net.Conn, src net.Conn, stats *LiveStats, rx bool, first ...func()) (int64, error) {
	buf := getBuf()
	defer putBuf(buf)
	b := *buf
	var total int64
	firstDone := rx || len(first) == 0 || first[0] == nil
	for {
		if ctx.Err() != nil {
			return total, ctx.Err()
		}
		n, err := src.Read(b)
		if n > 0 {
			written, werr := dst.Write(b[:n])
			if werr != nil {
				// Недописанные байты не считаются успешной передачей.
				return total, werr
			}
			if written > 0 {
				total += int64(written)
				now := time.Now().UnixNano()
				if stats != nil {
					if rx {
						// Метка раньше счётчика: увидевший новый счётчик
						// гарантированно видит и время.
						stats.LastRX.Store(now)
						stats.RX.Add(int64(written))
					} else {
						// Сначала метки, счётчик последним: к моменту
						// первого успешного байта TX уже видны и время, и счётчик.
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
		if err != nil {
			if err == io.EOF {
				// Штатный EOF: попробовать half-close, если поддерживается.
				if cw, ok := dst.(interface{ CloseWrite() error }); ok {
					_ = cw.CloseWrite()
				}
				return total, nil
			}
			return total, err
		}
	}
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
	var res RelayResults
	var once sync.Once
	finish := func() {
		once.Do(func() {
			_ = client.Close()
			_ = upstream.Close()
		})
	}

	errc := make(chan error, 2)
	var rx, tx int64

	go func() {
		n, err := copyHalf(ctx, upstream, client, stats, true)
		atomic.AddInt64(&rx, n)
		errc <- err
	}()
	go func() {
		n, err := copyHalf(ctx, client, upstream, stats, false, first...)
		atomic.AddInt64(&tx, n)
		errc <- err
	}()

	// Ждём первое завершение; затем даём второму направлению ограниченный
	// бюджет на закрытие (не короткий общий idle timeout на живые матчи).
	select {
	case <-errc:
	case <-ctx.Done():
		finish()
		res.RX, res.TX = atomic.LoadInt64(&rx), atomic.LoadInt64(&tx)
		return res, ctx.Err()
	}
	// Небольшой бюджет на хвост второго направления.
	deadline := time.NewTimer(2 * time.Second)
	defer deadline.Stop()
	var stopErr error
	select {
	case <-errc:
	case <-deadline.C:
	case <-ctx.Done():
		stopErr = ctx.Err()
	}
	finish()

	res.RX, res.TX = atomic.LoadInt64(&rx), atomic.LoadInt64(&tx)
	return res, stopErr
}
