//go:build integration

package integration

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"github.com/Blazeeers/bypass-manager/internal/client"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"testing"
	"time"
)

// controlPoint — локальный контрольный сервис (тестовая точка QR07):
// выдаёт уникальный идентификатор опыта и принимает запросы только через
// исполнителя (маркер цепочки X-Bypass-Engine). Прямой запрос без маркера
// отклоняется — это отдельное наблюдение «прямой путь не удовлетворяет проверке».
type controlPoint struct {
	offline  atomic.Bool
	server   *http.Server
	listener net.Listener
	url      string
}

func newControlPoint(t *testing.T) *controlPoint {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	cp := &controlPoint{listener: ln, url: "http://" + ln.Addr().String()}
	mux := http.NewServeMux()
	mux.HandleFunc("/probe", func(w http.ResponseWriter, r *http.Request) {
		if cp.offline.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		marker := r.Header.Get("X-Bypass-Engine")
		if marker == "" {
			w.WriteHeader(http.StatusUnauthorized)
			fmt.Fprint(w, `{"error":"no_marker"}`)
			return
		}
		idBytes := make([]byte, 8)
		if _, err := rand.Read(idBytes); err != nil {
			t.Error(err)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"experiment_id":"%s","marker":%q}`, hex.EncodeToString(idBytes), marker)
	})
	cp.server = &http.Server{Handler: mux}
	go cp.server.Serve(ln)
	t.Cleanup(func() { cp.server.Close() })
	return cp
}

// TestExecutorChainQR07 — демонстрация QR07 через настоящие процессы:
// демон запускает исполнитель (роль engine доверенного бинарника), сеанс
// подтверждается, контрольный запрос проходит по цепочке
// клиент → исполнитель → тестовая точка и возвращает уникальный
// идентификатор опыта; прямой запрос без исполнителя отклоняется; после
// остановки тестовый путь не работает, исходное состояние сохранено.
func TestExecutorChainQR07(t *testing.T) {
	manager := buildManager(t)
	ctl := buildCtl(t)
	cp := newControlPoint(t)

	dir := t.TempDir()
	// Демон: настоящий процесс с исполнительным потом (запускается первым —
	// CLI-мутации требуют endpoint.json).
	daemon := exec.Command(manager, "serve", "-engine-stats", "-data-dir", dir)
	if err := daemon.Start(); err != nil {
		t.Fatal(err)
	}
	daemonStopped := false
	t.Cleanup(func() {
		if !daemonStopped {
			daemon.Process.Kill()
			daemon.Wait()
		}
	})
	waitDaemonReady(t, ctl, dir)

	// Настройка профиля: режим, профиль, каталог; приватный endpoint узла
	// добавляется каталогом (settings.patch не принимает лишних полей узла).
	patchFile := filepath.Join(t.TempDir(), "patch.json")
	writeJSON(t, patchFile, map[string]any{
		"mode":     "all",
		"profiles": []any{map[string]any{"id": "default", "name": "Default"}},
		"catalog": map[string]any{
			"rev":   1,
			"nodes": []any{map[string]any{"id": "node-a", "name": "Node A"}},
		},
	})
	ctlRun(t, ctl, "set", "-data-dir", dir, "-patch-file", patchFile, "-expected-rev", "0", "-operation-id", "qr07-set")
	ctlRun(t, ctl, "apply", "-data-dir", dir, "-profile-id", "default", "-expected-rev", "1", "-operation-id", "qr07-apply")

	srcFile := filepath.Join(t.TempDir(), "catalog.json")
	writeJSON(t, srcFile, map[string]any{
		"rev": 2,
		"nodes": []any{map[string]any{
			"id": "node-a", "name": "Node A", "endpoint": cp.listener.Addr().String(),
		}},
	})
	catOut := ctlRun(t, ctl, "catalog", "-data-dir", dir, "-source", srcFile, "-expected-rev", "2", "-operation-id", "qr07-cat")
	jobID, _ := catOut["job_id"].(string)
	waitJobState(t, ctl, dir, jobID)
	rev := 3
	ctlRun(t, ctl, "select", "-data-dir", dir, "-node-id", "node-a", "-expected-rev", fmt.Sprint(rev), "-catalog-rev", "2", "-operation-id", "qr07-select")

	// Старт сеанса: подтверждение исполнителя.
	start := ctlRun(t, ctl, "start", "-data-dir", dir, "-expected-rev", fmt.Sprint(rev+1), "-operation-id", "qr07-start")
	if start["status"] != "running" {
		t.Fatalf("start = %v", start)
	}

	// Адрес исполнителя из health.
	status := ctlRun(t, ctl, "status", "-data-dir", dir)
	health, _ := status["health"].(map[string]any)
	executorState, _ := health["executor"].(map[string]any)
	listen, _ := executorState["listen"].(string)
	if executorState["ready"] != true || listen == "" {
		t.Fatalf("health executor = %v", health["executor"])
	}

	// Цепочка клиент → исполнитель → тестовая точка: два запроса — два
	// уникальных идентификатора опыта.
	id1 := probeChain(t, listen)
	id2 := probeChain(t, listen)
	if id1 == "" || id2 == "" || id1 == id2 {
		t.Fatalf("идентификаторы опыта: %q %q", id1, id2)
	}

	stream, err := client.ResumeStats(dir, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	select {
	case event := <-stream.Events():
		data, _ := event["data"].(map[string]any)
		rx, err := strconv.ParseUint(fmt.Sprint(data["rx_bytes"]), 10, 64)
		if err != nil || rx == 0 || data["source"] != "http_body" || data["scope"] != "process" {
			t.Fatal("missing process traffic")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("process statistics timeout")
	}
	stream.Close()
	// Прямой запрос без исполнителя не удовлетворяет проверке.
	resp, err := http.Get(cp.url + "/probe")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("прямой запрос: код %d, хотим 401", resp.StatusCode)
	}

	// Only health probes observe a mid-session outage. A retry of start must
	// not create a new generation to recover a healthy process.
	if health["readiness"].(map[string]any)["http_path"] != true {
		t.Fatal(health)
	}
	waitPath := func(want bool, state string) {
		t.Helper()
		deadline := time.Now().Add(14 * time.Second)
		for time.Now().Before(deadline) {
			h := ctlRun(t, ctl, "status", "-data-dir", dir)["health"].(map[string]any)
			if h["readiness"].(map[string]any)["http_path"] == want && h["session"].(map[string]any)["state"] == state {
				return
			}
			time.Sleep(250 * time.Millisecond)
		}
		t.Fatalf("path did not transition to %s", state)
	}
	cp.offline.Store(true)
	waitPath(false, "degraded")
	cp.offline.Store(false)
	waitPath(true, "running")

	// Остановка: тестовый путь перестаёт работать, состояние сохранено.
	stop := ctlRun(t, ctl, "stop", "-data-dir", dir, "-expected-rev", fmt.Sprint(intFromJSON(start["config_rev"])), "-operation-id", "qr07-stop")
	if stop["status"] != "stopped" {
		t.Fatalf("stop = %v", stop)
	}
	// Состояние после остановки: сеанс stopped, данные профиля на месте.
	state := ctlRun(t, ctl, "state", "-data-dir", dir)
	stData, _ := state["data"].(map[string]any)
	if stData["mode"] != "all" {
		t.Fatalf("состояние после остановки = %v", stData)
	}
	if conn, _ := stData["connection"].(map[string]any); conn["status"] != "stopped" {
		t.Fatalf("connection после остановки = %v", conn)
	}
	daemonStopped = true
	daemon.Process.Kill()
	daemon.Wait()
	if conn, err := net.DialTimeout("tcp", listen, 2*time.Second); err == nil {
		conn.Close()
		t.Fatal("порт исполнителя всё ещё открыт после остановки")
	}
}

func ctlRun(t *testing.T, ctl string, args ...string) map[string]any {
	t.Helper()
	out, err := exec.Command(ctl, args...).CombinedOutput()
	if err != nil {
		t.Fatalf("bypass-ctl %v: %v\n%s", args, err, out)
	}
	var res map[string]any
	if err := json.Unmarshal(out, &res); err != nil {
		t.Fatalf("bypass-ctl %v: не JSON: %v\n%s", args, err, out)
	}
	return res
}

func ctlRunState(t *testing.T, ctl, dir string) map[string]any {
	out, err := exec.Command(ctl, "status", "-data-dir", dir, "-timeout", "2s").CombinedOutput()
	if err != nil {
		return nil
	}
	var res map[string]any
	if err := json.Unmarshal(out, &res); err != nil {
		return nil
	}
	return res
}

func waitDaemonReady(t *testing.T, ctl, dir string) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		if ctlRunState(t, ctl, dir) != nil {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal("демон не стал готов")
}

func waitJobState(t *testing.T, ctl, dir, jobID string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		job := ctlRun(t, ctl, "job", "-data-dir", dir, "-job-id", jobID)
		switch job["state"] {
		case "succeeded":
			return
		case "failed", "cancelled":
			t.Fatalf("задание %s: %v", jobID, job)
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("задание %s не завершилось", jobID)
}

func probeChain(t *testing.T, listen string) string {
	t.Helper()
	resp, err := http.Get("http://" + listen + "/probe")
	if err != nil {
		t.Fatalf("запрос через исполнителя: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("код через исполнителя: %d", resp.StatusCode)
	}
	var body map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	id, _ := body["experiment_id"].(string)
	return id
}

func writeJSON(t *testing.T, path string, value any) {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
}

func intFromJSON(v any) int {
	switch t := v.(type) {
	case float64:
		return int(t)
	case json.Number:
		n, _ := t.Int64()
		return int(n)
	}
	return 0
}
