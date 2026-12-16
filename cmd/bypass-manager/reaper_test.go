package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/engine"
)

// TestHelperChild — режим дочернего процесса: собственный временный процесс
// (живёт 30s в режиме sleep или сразу завершается в режиме quick).
func TestHelperChild(t *testing.T) {
	mode := os.Getenv("BYPASS_REAPER_CHILD")
	if mode == "" {
		t.Skip("только режим дочернего процесса")
	}
	if mode == "sleep" {
		time.Sleep(30 * time.Second)
	}
}

func startChild(t *testing.T, mode string) *exec.Cmd {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=TestHelperChild")
	cmd.Env = append(os.Environ(), "BYPASS_REAPER_CHILD="+mode)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_, _ = cmd.Process.Wait()
	})
	return cmd
}

func writeMarker(t *testing.T, dir string, m engine.OwnedMarker) string {
	t.Helper()
	raw, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "executor-owned.json")
	if err := os.WriteFile(p, raw, 0600); err != nil {
		t.Fatal(err)
	}
	return p
}

// TestReaperPIDReuseSimulator — R06: PID «переиспользован» (маркер ссылается
// на чужой живой процесс с другим временем создания): сигнал не посылается,
// чужой процесс жив, маркер сохранён.
func TestReaperPIDReuseSimulator(t *testing.T) {
	child := startChild(t, "sleep")
	dir := t.TempDir()
	marker := writeMarker(t, dir, engine.OwnedMarker{
		Generation: 1, PID: child.Process.Pid, Listen: "127.0.0.1:1",
		StartedAt: time.Now().Add(-time.Hour).UnixNano(), // чужое время создания
	})
	reaper := executorReaper(dir, nil)
	if err := reaper(child.Process.Pid, 1); err == nil {
		t.Fatal("владение не доказано — ожидалась ошибка")
	}
	if !processAlive(child.Process.Pid) {
		t.Fatal("чужой процесс завершён — сигнал был послан")
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("маркер сохранён, получено %v", err)
	}
}

// TestReaperCorruptMarkerPreserved — повреждённый маркер: ошибка, содержимое
// сохранено для разбора (данные восстановления не удаляются).
func TestReaperCorruptMarkerPreserved(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(dir, "executor-owned.json")
	if err := os.WriteFile(marker, []byte("{битый_json"), 0600); err != nil {
		t.Fatal(err)
	}
	reaper := executorReaper(dir, nil)
	if err := reaper(123, 1); err == nil {
		t.Fatal("повреждённый маркер — ошибка")
	}
	raw, err := os.ReadFile(marker)
	if err != nil || string(raw) != "{битый_json" {
		t.Fatalf("маркер сохранён без изменений: %q %v", raw, err)
	}
}

// TestReaperGenerationChange — смена поколения: конфликт, процесс жив,
// маркер сохранён.
func TestReaperGenerationChange(t *testing.T) {
	child := startChild(t, "sleep")
	dir := t.TempDir()
	marker := writeMarker(t, dir, engine.OwnedMarker{
		Generation: 1, PID: child.Process.Pid, Listen: "127.0.0.1:1",
		StartedAt: engine.ProcessCreationNanos(child.Process.Pid),
	})
	reaper := executorReaper(dir, nil)
	if err := reaper(child.Process.Pid, 2); err == nil {
		t.Fatal("смена поколения — конфликт")
	}
	if !processAlive(child.Process.Pid) {
		t.Fatal("процесс жив при конфликте поколения")
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("маркер сохранён при конфликте: %v", err)
	}
}

// TestReaperOwnedDeadPort — R06: недоступный порт живого процесса не основание
// для удаления маркера; владение доказано идентичностью — процесс завершён,
// маркер удалён после подтверждённого выхода.
func TestReaperOwnedDeadPort(t *testing.T) {
	child := startChild(t, "sleep")
	dir := t.TempDir()
	marker := writeMarker(t, dir, engine.OwnedMarker{
		Generation: 1, PID: child.Process.Pid, Listen: "127.0.0.1:1", // порт мёртв
		StartedAt: engine.ProcessCreationNanos(child.Process.Pid),
	})
	reaper := executorReaper(dir, nil)
	if err := reaper(child.Process.Pid, 1); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for processAlive(child.Process.Pid) && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	if processAlive(child.Process.Pid) {
		t.Fatal("свой процесс не завершён")
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("маркер удалён после подтверждённого выхода")
	}
	// Две сверки подряд: повтор идемпотентен (маркера нет).
	if err := reaper(child.Process.Pid, 1); err != nil {
		t.Fatalf("повторная сверка: %v", err)
	}
}

// TestReaperLiveChildHandle — R06: владение доказано дескриптором (наш
// неотобранный дочерний процесс) даже без идентичности в маркере.
func TestReaperLiveChildHandle(t *testing.T) {
	child := startChild(t, "sleep")
	dir := t.TempDir()
	marker := writeMarker(t, dir, engine.OwnedMarker{
		Generation: 1, PID: child.Process.Pid, Listen: "127.0.0.1:1",
		StartedAt: 0, // старый маркер без идентичности
	})
	liveChild := func(pid int) bool { return pid == child.Process.Pid }
	reaper := executorReaper(dir, liveChild)
	if err := reaper(child.Process.Pid, 1); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for processAlive(child.Process.Pid) && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	if processAlive(child.Process.Pid) {
		t.Fatal("свой процесс не завершён")
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("маркер удалён после подтверждённого выхода")
	}
}

// TestReaperOldMarkerUnproven — старый маркер без идентичности и без
// дескриптора: владение не доказано, сигнал не послан, маркер сохранён.
func TestReaperOldMarkerUnproven(t *testing.T) {
	child := startChild(t, "sleep")
	dir := t.TempDir()
	marker := writeMarker(t, dir, engine.OwnedMarker{
		Generation: 1, PID: child.Process.Pid, Listen: "127.0.0.1:1",
		StartedAt: 0,
	})
	reaper := executorReaper(dir, nil)
	if err := reaper(child.Process.Pid, 1); err == nil {
		t.Fatal("старый маркер — владение не доказано, ожидалась ошибка")
	}
	if !processAlive(child.Process.Pid) {
		t.Fatal("чужой/недоказанный процесс не должен завершаться")
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("маркер сохранён: %v", err)
	}
}

// TestReaperAbsentProcess — процесса нет: маркер устарел и удалён, ошибки нет.
func TestReaperAbsentProcess(t *testing.T) {
	child := startChild(t, "quick")
	pid := child.Process.Pid
	startedAt := engine.ProcessCreationNanos(pid)
	_, _ = child.Process.Wait() // дожидаемся выхода
	dir := t.TempDir()
	marker := writeMarker(t, dir, engine.OwnedMarker{Generation: 1, PID: pid, Listen: "127.0.0.1:1", StartedAt: startedAt})
	reaper := executorReaper(dir, nil)
	if err := reaper(pid, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("маркер удалён при отсутствии процесса")
	}
}
