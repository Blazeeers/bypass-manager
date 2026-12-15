package main

import (
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"syscall"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/daemon"
	"github.com/Blazeeers/bypass-manager/internal/engine"
)

// executorReaper — порт возврата owned-ресурса исполнителя после аварии
// (QR08). Сверяет маркер владельца (pid + generation) с реестром: чужой
// процесс (другой pid/generation) не затрагивается — конфликт. Свой процесс
// завершается (SIGTERM, затем SIGKILL по истечении срока); маркер удаляется.
// Процесса нет (маркера нет / порт не отвечает) — возвращать нечего.
func executorReaper(dataDir string) daemon.ExecutorReaper {
	markerPath := filepath.Join(dataDir, "executor-owned.json")
	return func(pid int, generation int64) error {
		raw, err := os.ReadFile(markerPath)
		if err != nil {
			// Маркера нет: процесс прежнего поколения уже не существует.
			return nil
		}
		var m engine.OwnedMarker
		if err := json.Unmarshal(raw, &m); err != nil {
			return fmt.Errorf("маркер владельца: %w", err)
		}
		if m.PID != pid || m.Generation != generation {
			return fmt.Errorf("конфликт владения: маркер pid=%d gen=%d, реестр pid=%d gen=%d",
				m.PID, m.Generation, pid, generation)
		}
		// Жив ли процесс: порт маркера отвечает.
		alive := false
		if conn, derr := net.DialTimeout("tcp", m.Listen, 500*time.Millisecond); derr == nil {
			conn.Close()
			alive = true
		}
		if !alive {
			_ = os.Remove(markerPath)
			return nil
		}
		p, _ := os.FindProcess(pid)
		if p == nil {
			_ = os.Remove(markerPath)
			return nil
		}
		if runtime.GOOS != "windows" {
			_ = p.Signal(syscall.SIGTERM)
			deadline := time.Now().Add(2 * time.Second)
			for time.Now().Before(deadline) {
				c, derr := net.DialTimeout("tcp", m.Listen, 200*time.Millisecond)
				if derr != nil {
					break // процесс вышел
				}
				c.Close()
				time.Sleep(50 * time.Millisecond)
			}
		}
		if err := p.Kill(); err != nil {
			// Процесс мог выйти между проверкой и Kill — не конфликт.
			_ = os.Remove(markerPath)
			return nil
		}
		_ = os.Remove(markerPath)
		return nil
	}
}
