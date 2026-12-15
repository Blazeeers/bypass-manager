// Package testkit — тестовые утилиты изоляции (карточка B03).
//
// Изолирует профили, имена каналов, переменные среды дочерних процессов и
// часы; предоставляет помощника из тестового бинарника с ожиданием завершения
// и показом утёкших ресурсов.
package testkit

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// HelperEnv — маркер помощника в среде тестового бинарника.
const HelperEnv = "DEVCK_TEST_HELPER"

// ValidateProfileName проверяет имя профиля: пустое запрещено даже при
// пустом пути (B03.3 — общий профиль недопустим).
func ValidateProfileName(name string) error {
	if name == "" {
		return fmt.Errorf("testkit: имя профиля не может быть пустым")
	}
	return nil
}

// TempProfile возвращает уникальный непустой каталог профиля.
func TempProfile(t *testing.T, name string) string {
	t.Helper()
	if err := ValidateProfileName(name); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), name)
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatalf("testkit: каталог профиля: %v", err)
	}
	return dir
}

var channelCounter atomic.Int64

// ChannelName возвращает уникальное имя канала/endpoint для параллельных прогонов.
func ChannelName(t *testing.T, prefix string) string {
	t.Helper()
	return fmt.Sprintf("%s-%s-%d-%d", prefix, t.Name(), time.Now().UnixNano(), channelCounter.Add(1))
}

// ChildEnv возвращает среду дочернего процесса: только явно переданные
// переменные (без наследования от рабочей машины).
func ChildEnv(extra map[string]string) []string {
	out := make([]string, 0, len(extra))
	for k, v := range extra {
		out = append(out, k+"="+v)
	}
	return out
}

// FakeClock — управляемое монотонное время (таймеры — монотонные часы, GO-PLAN §2).
type FakeClock struct {
	mu  sync.Mutex
	now time.Time
}

// NewFakeClock создаёт часы с заданным начальным временем.
func NewFakeClock(start time.Time) *FakeClock { return &FakeClock{now: start} }

// Now возвращает текущее время часов.
func (c *FakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

// Advance переводит время вперёд на d.
func (c *FakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// BeforeLogWrite — хук перед записью журнала; тестовые сборки устанавливают
// хук, чтобы остановиться до записи (B03.2).
var BeforeLogWrite func()

// Logf пишет строку журнала, сначала вызывая BeforeLogWrite (если установлен).
func Logf(format string, args ...any) {
	if BeforeLogWrite != nil {
		BeforeLogWrite()
	}
	fmt.Printf(format+"\n", args...)
}

// HelperProc — помощник из тестового бинарника (re-exec паттерн).
// Wait дожидается завершения процесса; Kill прерывает помощника.
type HelperProc struct {
	cmd  *exec.Cmd
	done chan struct{}
	err  error
}

// SpawnHelper запускает помощника в режиме mode (exit0 | fail | sleep).
func SpawnHelper(t *testing.T, mode string) *HelperProc {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=TestHelperProcess")
	cmd.Env = ChildEnv(map[string]string{HelperEnv: mode})
	done := make(chan struct{})
	if err := cmd.Start(); err != nil {
		t.Fatalf("testkit: запуск помощника: %v", err)
	}
	p := &HelperProc{cmd: cmd, done: done}
	go func() { p.err = cmd.Wait(); close(done) }()
	t.Cleanup(func() {
		// Помощник должен быть завершён после теста (утечки не допускаются).
		select {
		case <-done:
			return
		default:
			_ = cmd.Process.Kill()
			<-done
		}
	})
	return p
}

// Wait дожидается завершения помощника и возвращает ошибку завершения.
func (p *HelperProc) Wait() error { <-p.done; return p.err }

// Kill прерывает помощник.
func (p *HelperProc) Kill() error { return p.cmd.Process.Kill() }
