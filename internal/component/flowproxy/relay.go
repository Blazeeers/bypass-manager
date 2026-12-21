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

// RelayResults — результат двусторонней пересылки.
type RelayResults struct {
	RX, TX int64
}

// copyHalf копирует из src в dst с использованием пула буферов; учитывает
// half-close (CloseWrite) и отмену ctx. Возвращает число байт и ошибку
// (io.EOF — штатное завершение).
func copyHalf(ctx context.Context, dst net.Conn, src net.Conn, first ...func()) (int64, error) {
	buf := getBuf()
	defer putBuf(buf)
	b := *buf
	var total int64
	for {
		if ctx.Err() != nil {
			return total, ctx.Err()
		}
		n, err := src.Read(b)
		if n > 0 {
			if total == 0 && len(first) > 0 {
				first[0]()
			}
			written, werr := dst.Write(b[:n])
			total += int64(written)
			if werr != nil {
				return total, werr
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
		n, err := copyHalf(ctx, upstream, client)
		atomic.AddInt64(&rx, n)
		errc <- err
	}()
	go func() {
		n, err := copyHalf(ctx, client, upstream, first...)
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
	deadline := time.After(2 * time.Second)
	select {
	case <-errc:
	case <-deadline:
	}
	finish()

	res.RX, res.TX = atomic.LoadInt64(&rx), atomic.LoadInt64(&tx)
	return res, nil
}
