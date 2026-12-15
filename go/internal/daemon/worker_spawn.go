package daemon

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"os/exec"

	"github.com/Blazeeers/bypass-manager/go/internal/supervisor"
	"github.com/Blazeeers/bypass-manager/go/internal/worker"
)

// workerHandle — Handle надзора поверх worker-процесса: Ready — кадр
// {"type":"ready"} из stdout; Wait — завершение процесса; Kill — принудительно.
type workerHandle struct {
	cmd   *exec.Cmd
	ready chan struct{}
	done  chan error
}

func (h *workerHandle) Ready() <-chan struct{} { return h.ready }
func (h *workerHandle) Wait() error            { return <-h.done }
func (h *workerHandle) Kill() error            { return h.cmd.Process.Kill() }

// spawnWorkerProcess запускает worker-роль бинарника (доверенный путь:
// сам бинарник демона, фиксированный аргумент — не из запроса GUI) и
// ждёт рукопожатие Ready в пределах ReadyTimeout надзора.
func spawnWorkerProcess(ctx context.Context, binPath string) (supervisor.Handle, error) {
	cmd := exec.CommandContext(ctx, binPath, "worker")
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	cmd.Stderr = io.Discard
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	h := &workerHandle{
		cmd:   cmd,
		ready: make(chan struct{}),
		done:  make(chan error, 1),
	}

	go func() {
		defer func() { err := cmd.Wait(); stdin.Close(); h.done <- err }()
		sc := bufio.NewScanner(stdout)
		if sc.Scan() {
			var m struct {
				Type string `json:"type"`
				V    int    `json:"v"`
			}
			if json.Unmarshal(sc.Bytes(), &m) == nil && m.Type == worker.TypeReady && m.V == worker.ProtocolVersion {
				close(h.ready)
			}
		}
		// Процесс умер до Ready: Ready не закрывается — надзор увидит
		// Wait и решит судьбу попытки.
	}()

	return h, nil
}
