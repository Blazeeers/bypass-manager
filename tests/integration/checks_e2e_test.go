//go:build integration

package integration

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/client"
	"github.com/Blazeeers/bypass-manager/internal/protocol"
)

const (
	checksClientEnv = "BYPASS_INTEGRATION_CHECKS_CLIENT"
	checksTargetEnv = "BYPASS_INTEGRATION_CHECKS_TARGET"
)

// TestHelperChecksClient — роль отдельного процесса-клиента: получает
// задание через checks.run, наблюдает переход состояния и печатает итог.
// os.Exit в конце: stdout — канал результата, не фреймворк тестов.
func TestHelperChecksClient(t *testing.T) {
	dir := os.Getenv(checksClientEnv)
	if dir == "" {
		return
	}
	target := os.Getenv(checksTargetEnv)
	c, err := client.Dial(dir)
	if err != nil {
		os.Exit(1)
	}
	defer c.Close()
	if _, perr := c.Hello("checks-client", "1.0", protocol.ChannelCommands, c.Token(dir)); perr != nil {
		os.Exit(1)
	}
	out, perr := c.Call("checks.run", map[string]any{
		"operation_id": "op-e2e-checks", "targets": []any{target},
	})
	if perr != nil {
		os.Exit(1)
	}
	jobID, _ := out["job_id"].(string)
	if jobID == "" {
		os.Exit(1)
	}
	deadline := time.Now().Add(30 * time.Second)
	for {
		res, perr := c.Call("jobs.get", map[string]any{"job_id": jobID})
		if perr != nil {
			os.Exit(1)
		}
		state, _ := res["state"].(string)
		switch state {
		case "succeeded", "failed", "cancelled":
			raw, _ := json.Marshal(map[string]any{
				"job_id": jobID, "state": state, "result": res["result"],
			})
			_, _ = os.Stdout.Write(append(raw, '\n'))
			os.Exit(0)
		}
		if time.Now().After(deadline) {
			os.Exit(1)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// TestChecksRunSeparateClientProcess — приёмка Q4-R03: отдельный процесс
// клиента получает ID, наблюдает переход состояния и реальный результат
// (демон — реальный бинарник, исполнитель — worker-роль того же бинарника,
// стенд — локальный сервер с известным ответом).
func TestChecksRunSeparateClientProcess(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("known"))
	}))
	defer srv.Close()

	bin := buildManager(t)
	dir := t.TempDir()
	daemonCmd := exec.Command(bin, "serve", "-data-dir", dir)
	daemonCmd.Stdout = os.Stderr // вывод демона — в лог теста
	if err := daemonCmd.Start(); err != nil {
		t.Fatalf("демон: %v", err)
	}
	t.Cleanup(func() {
		if daemonCmd.Process != nil {
			_ = daemonCmd.Process.Kill()
			_, _ = daemonCmd.Process.Wait()
		}
	})
	// Ждём endpoint.json (демон стартовал).
	deadline := time.Now().Add(15 * time.Second)
	for {
		if _, err := os.Stat(filepath.Join(dir, "endpoint.json")); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("демон не создал endpoint.json за 15s")
		}
		time.Sleep(50 * time.Millisecond)
	}

	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	clientCmd := exec.Command(exe, "-test.run=TestHelperChecksClient")
	clientCmd.Env = append(os.Environ(), checksClientEnv+"="+dir, checksTargetEnv+"="+srv.URL)
	out, err := clientCmd.CombinedOutput()
	if err != nil {
		t.Fatalf("клиент-процесс: %v\n%s", err, out)
	}
	var res struct {
		JobID  string         `json:"job_id"`
		State  string         `json:"state"`
		Result map[string]any `json:"result"`
	}
	if err := json.Unmarshal(out, &res); err != nil {
		t.Fatalf("итог клиента: %v\n%s", err, out)
	}
	if res.JobID == "" || res.State != "succeeded" {
		t.Fatalf("итог = %+v\n%s", res, out)
	}
	results, _ := res.Result["results"].([]any)
	if len(results) != 1 {
		t.Fatalf("результатов = %d: %v", len(results), res.Result)
	}
	one, _ := results[0].(map[string]any)
	if one["outcome"] != "ok" || one["status_code"] != float64(200) {
		t.Errorf("отчёт proбы = %v", one)
	}
}
