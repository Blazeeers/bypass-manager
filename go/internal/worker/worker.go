// Package worker — изолированный дочерний процесс диагностики (карточка C05).
//
// Worker получает от родителя закрытый канал (stdin/stdout), версию
// внутреннего протокола, ID запуска и ограниченное задание; поддерживает
// Ready, Run, Progress, Cancel, Result, Shutdown. Путь к исполняемому файлу
// от GUI не принимается: Runner запускает закреплённый доверенный бинарник
// с фиксированной ролью.
package worker

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"time"

	"github.com/Blazeeers/bypass-manager/go/internal/protocol"
)

// ProtocolVersion — версия внутреннего протокола worker.
const ProtocolVersion = 1

// Типы сообщений worker-протокола.
const (
	TypeReady    = "ready"
	TypeRun      = "run"
	TypeProgress = "progress"
	TypeCancel   = "cancel"
	TypeResult   = "result"
	TypeShutdown = "shutdown"
	TypeError    = "error"
)

// msg — сообщение worker-протокола (кадр LF-JSON, как в публичном API).
type msg struct {
	Type     string         `json:"type"`
	V        int            `json:"v,omitempty"`
	Gen      int64          `json:"gen,omitempty"`
	LaunchID string         `json:"launch_id,omitempty"`
	Task     map[string]any `json:"task,omitempty"`
	Report   map[string]any `json:"report,omitempty"`
	Message  string         `json:"message,omitempty"`
}

// Report — отчёт диагностики (Data — произвольная структура отчёта worker'а).
type Report struct {
	LaunchID string
	Data     map[string]any
}

// Options — параметры запуска worker.
type Options struct {
	// BinPath и BinArgs — доверенный бинарник и фиксированная роль (напр.
	// ["worker"]). Путь не берётся из запроса GUI.
	BinPath string
	BinArgs []string
	// Env — среда дочернего процесса (nil — наследуется от родителя).
	Env []string
	// Generation — поколение запуска (передаётся в Run).
	Generation int64
	// ReadyTimeout, RunTimeout, ShutdownTimeout — пределы фаз.
	ReadyTimeout    time.Duration
	RunTimeout      time.Duration
	ShutdownTimeout time.Duration
	// StderrLimit — предел stderr worker'а (ограниченный буфер).
	StderrLimit int64
}

func (o *Options) withDefaults() {
	if o.ReadyTimeout == 0 {
		o.ReadyTimeout = 5 * time.Second
	}
	if o.RunTimeout == 0 {
		o.RunTimeout = 30 * time.Second
	}
	if o.ShutdownTimeout == 0 {
		o.ShutdownTimeout = 5 * time.Second
	}
	if o.StderrLimit == 0 {
		o.StderrLimit = 64 * 1024
	}
}

// Runner — родительская сторона: запуск, рукопожатие, задание, отмена.
// Одиночный владелец cmd.Wait; stderr читается даже при переполнении.
type Runner struct {
	opts Options
}

// NewRunner создаёт Runner с заданными параметрами.
func NewRunner(opts Options) *Runner {
	opts.withDefaults()
	return &Runner{opts: opts}
}

// proc — запущенный worker с одиночным владельцем Wait и каналом сообщений.
type proc struct {
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	msgs   chan msgResult
	drain  chan struct{}
	done   chan error
	closed bool
}

type msgResult struct {
	m   msg
	err error
}

// spawn запускает процесс, заводит горутину-читателя stdout (единственный
// владелец Reads), ограниченный drain stderr и горутину-владельца Wait.
func (r *Runner) spawn() (*proc, error) {
	cmd := exec.Command(r.opts.BinPath, r.opts.BinArgs...)
	if r.opts.Env != nil {
		cmd.Env = r.opts.Env
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("worker: stdin: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("worker: stdout: %w", err)
	}
	// stderr через os.Pipe: читаем (с ограничением удержания) даже при
	// переполнении; дочерний процесс не блокируется на полном буфере.
	stderrR, stderrW, err := os.Pipe()
	if err != nil {
		return nil, fmt.Errorf("worker: stderr pipe: %w", err)
	}
	cmd.Stderr = stderrW
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("worker: запуск: %w", err)
	}
	p := &proc{
		cmd:   cmd,
		stdin: stdin,
		msgs:  make(chan msgResult),
		drain: make(chan struct{}),
		done:  make(chan error, 1),
	}
	// Владелец Wait.
	go func() { p.done <- cmd.Wait() }()
	// Читатель stdout → msgs (закрывается на EOF/ошибке).
	go func() {
		defer close(p.msgs)
		sc := bufio.NewScanner(stdout)
		sc.Buffer(make([]byte, 0, 4096), int(protocol.MaxMessageBytes))
		for sc.Scan() {
			var m msg
			line := sc.Bytes()
			if len(line)+1 > int(protocol.MaxMessageBytes) {
				p.msgs <- msgResult{err: fmt.Errorf("worker: кадр превышает лимит")}
				return
			}
			if err := json.Unmarshal(line, &m); err != nil {
				p.msgs <- msgResult{err: fmt.Errorf("worker: битый кадр: %w", err)}
				return
			}
			p.msgs <- msgResult{m: m}
		}
		if err := sc.Err(); err != nil {
			p.msgs <- msgResult{err: err}
		}
	}()
	// Drain stderr: удерживаем до StderrLimit (для диагностики), остаток
	// вычитываем, чтобы дочерний процесс не блокировался на переполнении.
	go func() {
		defer close(p.drain)
		stderrW.Close() // копия родителя: pr получит EOF при завершении ребёнка
		_, _ = io.Copy(io.Discard, io.LimitReader(stderrR, r.opts.StderrLimit))
		_, _ = io.Copy(io.Discard, stderrR)
		stderrR.Close()
	}()
	return p, nil
}

// recv ждёт сообщение с пределом времени; ctx-отмена возвращает ошибку.
func (p *proc) recv(ctx context.Context, timeout time.Duration) (msg, error) {
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case res, ok := <-p.msgs:
		if !ok {
			return msg{}, fmt.Errorf("worker: канал сообщений закрыт")
		}
		if res.err != nil {
			return msg{}, res.err
		}
		return res.m, nil
	case <-timer.C:
		return msg{}, fmt.Errorf("worker: предел ожидания %s", timeout)
	case <-ctx.Done():
		return msg{}, ctx.Err()
	}
}

func (p *proc) send(m msg) error {
	raw, perr := protocol.EncodeMessage(m)
	if perr != nil {
		return perr
	}
	_, err := p.stdin.Write(raw)
	return err
}

// shutdown закрывает stdin, ждёт завершения процесса с пределом, при
// необходимости убивает. Вызывается один раз (владельцем Wait).
func (p *proc) shutdown(timeout time.Duration) {
	if p.closed {
		return
	}
	p.closed = true
	_ = p.stdin.Close()
	select {
	case <-p.done:
	case <-time.After(timeout):
		_ = p.cmd.Process.Kill()
		<-p.done
	}
	<-p.drain // dren stderr завершён
}

// Run запускает worker, выполняет задание и возвращает отчёт. Отмена ctx —
// мягкая: отправляется Cancel, затем ограниченное ожидание и завершение.
func (r *Runner) Run(ctx context.Context, launchID string, task map[string]any) (Report, error) {
	p, err := r.spawn()
	if err != nil {
		return Report{}, err
	}
	defer p.shutdown(r.opts.ShutdownTimeout)

	// Рукопожатие: Ready с версией протокола.
	ready, err := p.recv(ctx, r.opts.ReadyTimeout)
	if err != nil {
		return Report{}, fmt.Errorf("worker: рукопожатие: %w", err)
	}
	if ready.Type != TypeReady || ready.V != ProtocolVersion {
		return Report{}, fmt.Errorf("worker: неожиданный Ready: %+v", ready)
	}

	// Задание.
	if err := p.send(msg{Type: TypeRun, V: ProtocolVersion, Gen: r.opts.Generation,
		LaunchID: launchID, Task: task}); err != nil {
		return Report{}, fmt.Errorf("worker: отправка задания: %w", err)
	}

	// Ожидание результата; Progress — наблюдение, не прерывает.
	deadline := time.Now().Add(r.opts.RunTimeout)
	for {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return Report{}, fmt.Errorf("worker: предел задания %s", r.opts.RunTimeout)
		}
		m, err := p.recv(ctx, remaining)
		if err != nil {
			// Отмена ctx: мягкая остановка.
			_ = p.send(msg{Type: TypeCancel, LaunchID: launchID})
			return Report{}, fmt.Errorf("worker: результат: %w", err)
		}
		switch m.Type {
		case TypeResult:
			if m.LaunchID != launchID {
				return Report{}, fmt.Errorf("worker: чужой Result: %s != %s", m.LaunchID, launchID)
			}
			return Report{LaunchID: m.LaunchID, Data: m.Report}, nil
		case TypeProgress, TypeCancel:
			continue
		case TypeError:
			return Report{}, fmt.Errorf("worker: ошибка: %s", m.Message)
		default:
			return Report{}, fmt.Errorf("worker: неизвестное сообщение: %s", m.Type)
		}
	}
}

// ServeWorker — worker-роль (дочерний процесс): шлёт Ready, читает задания
// из stdin, пишет отчёты в stdout. Вызывается командой `bypass-manager worker`.
// handler выполняет задание и возвращает отчёт.
func ServeWorker(stdin io.Reader, stdout io.Writer, gen int64, handler func(task map[string]any) (map[string]any, error)) error {
	if err := writeMsg(stdout, msg{Type: TypeReady, V: ProtocolVersion, Gen: gen}); err != nil {
		return err
	}
	sc := bufio.NewScanner(stdin)
	sc.Buffer(make([]byte, 0, 4096), int(protocol.MaxMessageBytes))
	for sc.Scan() {
		line := sc.Bytes()
		if len(line)+1 > int(protocol.MaxMessageBytes) {
			return fmt.Errorf("worker: кадр превышает лимит")
		}
		var m msg
		if err := json.Unmarshal(line, &m); err != nil {
			return fmt.Errorf("worker: битый кадр: %w", err)
		}
		switch m.Type {
		case TypeRun:
			report, herr := handler(m.Task)
			if herr != nil {
				_ = writeMsg(stdout, msg{Type: TypeError, LaunchID: m.LaunchID, Message: herr.Error()})
				continue
			}
			_ = writeMsg(stdout, msg{Type: TypeResult, LaunchID: m.LaunchID, Report: report})
		case TypeShutdown:
			return nil
		case TypeCancel:
			// Мягкая отмена: задание не прерывается на середине в этой версии.
			continue
		}
	}
	if err := sc.Err(); err != nil && err != io.EOF {
		return err
	}
	return nil // родитель закрыл канал — штатное завершение
}

func writeMsg(w io.Writer, m msg) error {
	raw, perr := protocol.EncodeMessage(m)
	if perr != nil {
		return perr
	}
	_, err := w.Write(raw)
	return err
}
