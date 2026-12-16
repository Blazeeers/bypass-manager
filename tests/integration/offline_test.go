//go:build integration

package integration

import (
	"context"
	"fmt"
	"net"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func TestReleaseOffline(t *testing.T) {
	manager := buildManager(t)
	ctl := buildCtl(t)
	cp := newControlPoint(t)

	dir := t.TempDir()
	// Демон: настоящий процесс с исполнительным потом (запускается первым —
	// CLI-мутации требуют endpoint.json).
	daemon := exec.Command(manager, "serve", "-data-dir", dir)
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

	cp.server.Close()
	if conn, e := net.DialTimeout("tcp", cp.listener.Addr().String(), time.Second); e == nil {
		conn.Close()
		t.Fatal("upstream is still open")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, ctl, "start", "-data-dir", dir, "-expected-rev", fmt.Sprint(rev+1), "-operation-id", "qr07-start").CombinedOutput()
	if err == nil || ctx.Err() != nil {
		t.Fatalf("expected prompt refusal, err=%v output=%s", err, out)
	}
	status := ctlRun(t, ctl, "status", "-data-dir", dir)
	health := status["health"].(map[string]any)
	if health["session"].(map[string]any)["state"] != "degraded" || health["executor"].(map[string]any)["ready"] != false || health["readiness"].(map[string]any)["http_path"] != false {
		t.Fatalf("false ready: %v", health)
	}
}
