package udpresponder

import (
	"context"
	"errors"
	"net"
	"sync"
	"sync/atomic"
	"time"
)

// readPoll — период дедлайна чтения, чтобы Serve замечал отмену ctx.
const readPoll = 25 * time.Millisecond

// Policy — управляемая порча ответов для стенда (V2). Пустая Policy —
// производственный режим: эхо с той же session и seq без задержек и дублей.
//   - Drop(seq) — не отвечать на номер;
//   - Delay(seq) — задержать ответ (горутина с таймером, приём не блокирует);
//   - Reorder(seq) — дополнительная задержка для имитации перестановки;
//   - Duplicate(seq) — число ДОПОЛНИТЕЛЬНЫХ копий ответа (1 → две копии).
type Policy struct {
	Drop      func(seq uint32) bool
	Delay     func(seq uint32) time.Duration
	Duplicate func(seq uint32) int
	Reorder   func(seq uint32) time.Duration
}

// Stats — счётчики ответчика.
type Stats struct {
	Received    uint64 // разобрано корректных запросов
	Dropped     uint64 // отброшено политикой
	Sent        uint64 // отправлено датаграмм-ответов (с дублями)
	Duplicated  uint64 // дополнительных копий запланировано
	Delayed     uint64 // ответов отправлено через горутину с таймером
	Invalid     uint64 // отброшено чужих/коротких пакетов
	WriteErrors uint64 // ошибок записи (кроме закрытого сокета при остановке)
}

// Responder — UDP-ответчик с эхо-заголовком BMU1.
type Responder struct {
	conn *net.UDPConn
	pol  Policy

	received    atomic.Uint64
	dropped     atomic.Uint64
	sent        atomic.Uint64
	duplicated  atomic.Uint64
	delayed     atomic.Uint64
	invalid     atomic.Uint64
	writeErrors atomic.Uint64

	wg       sync.WaitGroup
	done     chan struct{}
	doneOnce sync.Once
}

// NewResponder создаёт ответчик на готовом сокете. conn не закрывается
// Serve — владелец сокета закрывает его сам.
func NewResponder(conn *net.UDPConn, pol Policy) *Responder {
	return &Responder{conn: conn, pol: pol, done: make(chan struct{})}
}

// Stats возвращает текущие счётчики.
func (r *Responder) Stats() Stats {
	return Stats{
		Received:    r.received.Load(),
		Dropped:     r.dropped.Load(),
		Sent:        r.sent.Load(),
		Duplicated:  r.duplicated.Load(),
		Delayed:     r.delayed.Load(),
		Invalid:     r.invalid.Load(),
		WriteErrors: r.writeErrors.Load(),
	}
}

// Serve читает запросы до отмены ctx или закрытия сокета. Отложенные ответы
// (Delay/Reorder) отправляются горутинами и при выходе отменяются; Serve
// дожидается их завершения. По отмене ctx возвращает ctx.Err().
func (r *Responder) Serve(ctx context.Context) error {
	defer func() {
		r.doneOnce.Do(func() { close(r.done) })
		r.wg.Wait()
	}()
	buf := make([]byte, HeaderSize+MaxPayload)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := r.conn.SetReadDeadline(time.Now().Add(readPoll)); err != nil {
			return err
		}
		n, addr, err := r.conn.ReadFromUDP(buf)
		if err != nil {
			if cerr := ctx.Err(); cerr != nil {
				return cerr
			}
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() {
				continue
			}
			return err
		}
		r.handle(ctx, buf[:n], addr)
	}
}

func (r *Responder) handle(ctx context.Context, pkt []byte, addr *net.UDPAddr) {
	session, seq, payload, err := DecodeRequest(pkt)
	if err != nil {
		r.invalid.Add(1)
		return
	}
	r.received.Add(1)
	if r.pol.Drop != nil && r.pol.Drop(seq) {
		r.dropped.Add(1)
		return
	}
	resp := EncodeResponse(session, seq, payload)
	copies := 1
	if r.pol.Duplicate != nil {
		if extra := r.pol.Duplicate(seq); extra > 0 {
			copies += extra
			r.duplicated.Add(uint64(extra))
		}
	}
	var delay time.Duration
	if r.pol.Delay != nil {
		delay += r.pol.Delay(seq)
	}
	if r.pol.Reorder != nil {
		delay += r.pol.Reorder(seq)
	}
	dst := *addr
	send := func() {
		for i := 0; i < copies; i++ {
			if _, werr := r.conn.WriteToUDP(resp, &dst); werr != nil {
				if ctx.Err() == nil {
					r.writeErrors.Add(1)
				}
				return
			}
			r.sent.Add(1)
		}
	}
	if delay <= 0 {
		send()
		return
	}
	r.delayed.Add(1)
	r.wg.Add(1)
	go func() {
		defer r.wg.Done()
		timer := time.NewTimer(delay)
		defer timer.Stop()
		select {
		case <-timer.C:
			send()
		case <-ctx.Done():
		case <-r.done:
		}
	}()
}
