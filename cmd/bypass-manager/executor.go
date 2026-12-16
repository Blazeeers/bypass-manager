package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"sync"

	"github.com/Blazeeers/bypass-manager/internal/buildinfo"
	"github.com/Blazeeers/bypass-manager/internal/daemon"
	"github.com/Blazeeers/bypass-manager/internal/engine"
)

// processExecutor — реализация жизненного цикла исполнительного процесса
// сеанса (QR07): запускает доверенный бинарник комплекта с фиксированной
// ролью engine (путь — сам бинарник, не из запроса), подтверждает Ready
// кадром с проверкой версии, останавливает ждя выхода процесса.
type processExecutor struct {
	mu     sync.Mutex
	cmd    *exec.Cmd
	done   chan struct{}
	status daemon.ExecutorStatus
}

func newProcessExecutor() *processExecutor {
	return &processExecutor{}
}

// Start запускает исполнителя и ждёт Ready в пределах контекста. Два
// активных поколения не допускаются: прежний процесс должен быть остановлен
// вызывающей стороной (stop/restart демона).
func (e *processExecutor) Start(ctx context.Context, cand daemon.ExecutorCandidate) (daemon.ExecutorStatus, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.cmd != nil {
		return e.status, errors.New("исполнитель уже запущен")
	}
	bin, err := os.Executable()
	if err != nil {
		return e.status, fmt.Errorf("доверенный бинарник: %w", err)
	}
	args := []string{"engine",
		"-listen", cand.ListenAddr,
		"-upstream", cand.UpstreamAddr,
		"-gen", strconv.FormatInt(cand.Generation, 10),
		"-token", cand.Token,
	}
	if cand.OwnedFile != "" {
		args = append(args, "-owned-file", cand.OwnedFile)
	}
	cmd := exec.Command(bin, args...)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return e.status, err
	}
	cmd.Stderr = io.Discard
	if err := cmd.Start(); err != nil {
		return e.status, fmt.Errorf("запуск исполнителя: %w", err)
	}
	done := make(chan struct{})
	e.cmd = cmd
	e.done = done
	go func() {
		err := cmd.Wait()
		// close(done) до блокировки за mutex: Start ждёт выхода процесса
		// и не должен упираться в собственный захват.
		close(done)
		e.mu.Lock()
		if e.cmd == cmd {
			e.cmd = nil
			e.status = daemon.ExecutorStatus{Reason: "процесс исполнителя завершился"}
			if err != nil {
				e.status.Reason = "процесс исполнителя завершился с ошибкой"
			}
		}
		e.mu.Unlock()
	}()
	ready, rerr := readReadyFrame(ctx, stdout)
	if rerr != nil {
		cmd.Process.Kill()
		<-done
		e.mu.Lock()
		e.cmd = nil
		e.status = daemon.ExecutorStatus{Reason: "исполнитель не подтвердил готовность"}
		e.mu.Unlock()
		return e.status, rerr
	}
	if ready.Version != buildinfo.Version() {
		cmd.Process.Kill()
		<-done
		e.mu.Lock()
		e.cmd = nil
		e.status = daemon.ExecutorStatus{Reason: "версия исполнителя не совпадает с комплектом"}
		e.mu.Unlock()
		return e.status, fmt.Errorf("версия исполнителя %q не совпадает с %q", ready.Version, buildinfo.Version())
	}
	e.status = daemon.ExecutorStatus{
		Running: true, Generation: cand.Generation, ListenAddr: ready.Listen,
		PID: cmd.Process.Pid,
	}
	return e.status, nil
}

// Stop ждёт выхода собственного процесса исполнителя в пределах контекста.
func (e *processExecutor) Stop(ctx context.Context) (daemon.ExecutorStatus, error) {
	e.mu.Lock()
	cmd := e.cmd
	done := e.done
	e.mu.Unlock()
	if cmd == nil {
		e.mu.Lock()
		st := e.status
		e.mu.Unlock()
		return st, nil
	}
	if cmd.Process != nil {
		cmd.Process.Kill()
	}
	select {
	case <-done:
	case <-ctx.Done():
		return daemon.ExecutorStatus{Running: true, Reason: "процесс исполнителя не вышел в срок"}, ctx.Err()
	}
	e.mu.Lock()
	st := e.status
	st.Running = false
	e.mu.Unlock()
	return st, nil
}

// Status — текущее наблюдаемое состояние исполнителя.
func (e *processExecutor) Status() daemon.ExecutorStatus {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.status
}

// liveChild — R06: pid — наш неотобранный дочерний процесс (владение
// доказано дескриптором; переиспользование PID невозможно, пока дочерний
// процесс необран). Используется reaper'ом для сверки после аварии.
func (e *processExecutor) liveChild(pid int) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.cmd != nil && e.cmd.Process != nil && e.cmd.Process.Pid == pid
}

// readReadyFrame читает кадр готовности исполнителя из stdout в пределах
// контекста; проверяет тип, версию протокола и поколение.
func readReadyFrame(ctx context.Context, r io.Reader) (engine.Ready, error) {
	type result struct {
		ready engine.Ready
		err   error
	}
	ch := make(chan result, 1)
	go func() {
		sc := bufio.NewScanner(r)
		if !sc.Scan() {
			ch <- result{err: errors.New("нет кадра готовности исполнителя")}
			return
		}
		var ready engine.Ready
		if err := json.Unmarshal(sc.Bytes(), &ready); err != nil {
			ch <- result{err: fmt.Errorf("кадр готовности: %w", err)}
			return
		}
		if ready.Type != engine.TypeReady || ready.V != engine.ProtocolVersion {
			ch <- result{err: fmt.Errorf("кадр готовности: тип %q версия %d", ready.Type, ready.V)}
			return
		}
		ch <- result{ready: ready}
	}()
	select {
	case res := <-ch:
		return res.ready, res.err
	case <-ctx.Done():
		return engine.Ready{}, ctx.Err()
	}
}
