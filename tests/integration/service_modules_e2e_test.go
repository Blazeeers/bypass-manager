package integration

// Сквозной сценарий сервисного модуля через настоящий IPC (P6): установка
// пакета, разрешение, запуск, события, статус вторым клиентом, остановка и
// откат. Дочерний процесс — переносимый тестовый helper (re-exec паттерн),
// готовность подтверждается сигналом экземпляра (ready-файл), не PID.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	mod "github.com/Blazeeers/bypass-manager/contracts/modules/v1"
	"github.com/Blazeeers/bypass-manager/internal/modulestore"
	"github.com/Blazeeers/bypass-manager/internal/protocol"
	"github.com/Blazeeers/bypass-manager/internal/service"
	"github.com/Blazeeers/bypass-manager/internal/testkit"
)

const svcE2EID = "svc-e2e"

// TestSvcHelperProcess — переносимый дочерний процесс сервисного модуля:
// пишет сигнал готовности в рабочий каталог (cwd задаёт рантайм) и живёт.
// Блокировка — time.Sleep (не select{}: deadlock-детектор при -test.timeout=0).
func TestSvcHelperProcess(t *testing.T) {
	if os.Getenv("BYPASS_INTEGRATION_SVC_HELPER") != "1" {
		return
	}
	_ = os.WriteFile(filepath.Join(".", "ready"), []byte("ok\n"), 0600)
	time.Sleep(time.Hour)
}

// svcE2EAdapter — тестовый сервисный адаптер: запускает helper-процесс.
type svcE2EAdapter struct {
	store   *modulestore.Store
	workDir string
}

func (a *svcE2EAdapter) ID() string   { return svcE2EID }
func (a *svcE2EAdapter) Kind() string { return mod.KindService }

func (a *svcE2EAdapter) Detect(ctx context.Context) service.Detection {
	if a.store != nil {
		if _, err := a.store.Get(svcE2EID); err == nil {
			return service.Detection{Mode: service.ModeManaged, Owner: "bypass-manager", Reason: "e2e"}
		}
	}
	return service.Detection{Mode: service.ModeAbsent, Reason: "e2e: нет пакета"}
}

func (a *svcE2EAdapter) Profiles() []service.Profile                          { return nil }
func (a *svcE2EAdapter) ValidateProfile(ctx context.Context, id string) error { return nil }

func (a *svcE2EAdapter) PrepareLaunch(ctx context.Context, req service.LaunchRequest) (*service.LaunchPlan, error) {
	a.workDir = req.WorkDir
	return &service.LaunchPlan{
		Binary: os.Args[0],
		Args:   []string{"-test.run=TestSvcHelperProcess", "--"},
		Env:    []string{"BYPASS_INTEGRATION_SVC_HELPER=1"},
		Dir:    req.WorkDir,
	}, nil
}

func (a *svcE2EAdapter) Readiness(ctx context.Context) service.Readiness {
	if _, err := os.Lstat(filepath.Join(a.workDir, "ready")); err != nil {
		return service.Readiness{State: service.ReadinessDegraded, Reason: "сигнал готовности не получен"}
	}
	return service.Readiness{State: service.ReadinessReady, Final: true, Reason: "e2e: готов"}
}

func (a *svcE2EAdapter) Diagnostics(ctx context.Context) map[string]any {
	return map[string]any{"id": svcE2EID}
}

// installSvcE2EPackage — валидный пакет сервисного модуля в каталог реестра.
func installSvcE2EPackage(t *testing.T, storeDir string) {
	t.Helper()
	pkg := t.TempDir()
	content := []byte("svc-e2e entry")
	sum := sha256.Sum256(content)
	if err := os.MkdirAll(filepath.Join(pkg, "bin"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pkg, "bin", svcE2EID), content, 0700); err != nil {
		t.Fatal(err)
	}
	m := mod.Manifest{
		Schema: 1, ID: svcE2EID, Version: "1.0.0", Kind: mod.KindService,
		OS: runtime.GOOS, Arch: runtime.GOARCH, HostAPI: mod.APIRange{Min: 1, Max: 1},
		ModuleAPI: 1, Entry: "bin/" + svcE2EID,
		Files: []mod.FileEntry{{Path: "bin/" + svcE2EID, SHA256: hex.EncodeToString(sum[:]), Size: int64(len(content))}},
	}
	raw, _ := json.Marshal(m)
	if err := os.WriteFile(filepath.Join(pkg, "manifest.json"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := modulestore.New(storeDir).Install(pkg); err != nil {
		t.Fatal(err)
	}
}

func TestServiceModuleE2E(t *testing.T) {
	srv, dir := startServer(t)
	srv.RegisterServiceAdapter(&svcE2EAdapter{store: modulestore.New(filepath.Join(dir, "modules"))})
	installSvcE2EPackage(t, filepath.Join(dir, "modules"))

	c := dial(t, dir)
	if err := c.SetDeadline(time.Now().Add(15 * time.Second)); err != nil {
		t.Fatal(err)
	}
	token := c.Token(dir)
	if _, perr := c.Hello("integration-svc", "1.0", protocol.ChannelCommands, token); perr != nil {
		t.Fatalf("hello: %v", perr)
	}
	// Подписка на события до запуска (переход рантайма публикуется).
	sub, err := srv.Bus().Subscribe(0, 32)
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Bus().Unsubscribe(sub)

	// Запуск через настоящий IPC.
	res, perr := c.Call("modules.runtime.start", map[string]any{
		"operation_id": "e2e-start", "module_id": svcE2EID,
	})
	if perr != nil {
		t.Fatalf("runtime.start: %v", perr)
	}
	if res["observed"] != "running" {
		t.Fatalf("observed = %v (%v)", res["observed"], res["reason"])
	}
	if res["readiness"] != "ready" {
		t.Errorf("readiness = %v", res["readiness"])
	}
	// Событие перехода рантайма получено подписчиком.
	gotEvent := false
	deadline := time.After(3 * time.Second)
	for !gotEvent {
		select {
		case ev := <-sub.Events():
			if ev.Type == "module.runtime" {
				gotEvent = true
			}
		case <-deadline:
			t.Error("событие module.runtime не получено")
		}
	}
	// Статус вторым клиентом (независимое соединение видит состояние).
	c2 := dial(t, dir)
	if err := c2.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, perr := c2.Hello("integration-svc-2", "1.0", protocol.ChannelCommands, c2.Token(dir)); perr != nil {
		t.Fatalf("hello2: %v", perr)
	}
	res2, perr := c2.Call("modules.runtime.status", map[string]any{"module_id": svcE2EID})
	if perr != nil {
		t.Fatalf("status2: %v", perr)
	}
	items, _ := res2["modules"].([]any)
	if len(items) != 1 {
		t.Fatalf("второй клиент: modules = %v", res2["modules"])
	}
	if m, _ := items[0].(map[string]any); m["observed"] != "running" {
		t.Errorf("второй клиент: observed = %v", m["observed"])
	}
	// Остановка.
	res, perr = c.Call("modules.runtime.stop", map[string]any{
		"operation_id": "e2e-stop", "module_id": svcE2EID,
	})
	if perr != nil {
		t.Fatalf("runtime.stop: %v", perr)
	}
	if res["observed"] != "stopped" {
		t.Errorf("после stop: observed = %v", res["observed"])
	}
}

func TestServiceModuleSignedApplyRollback(t *testing.T) {
	// Цепочка доверия для сервисного модуля: подписанный пакет через
	// updater.modules.apply + откат по transaction_id (настоящий IPC).
	srv, dir := startServer(t)
	srv.RegisterServiceAdapter(&svcE2EAdapter{store: modulestore.New(filepath.Join(dir, "modules"))})
	c := dial(t, dir)
	if err := c.SetDeadline(time.Now().Add(15 * time.Second)); err != nil {
		t.Fatal(err)
	}
	token := c.Token(dir)
	if _, perr := c.Hello("integration-svc-signed", "1.0", protocol.ChannelCommands, token); perr != nil {
		t.Fatalf("hello: %v", perr)
	}
	// Подписанный пакет v1.1.0 (продакшен-корень — временный test-ключ).
	pkg := t.TempDir()
	content := []byte("svc-e2e v1.1.0")
	sum := sha256.Sum256(content)
	if err := os.MkdirAll(filepath.Join(pkg, "bin"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pkg, "bin", svcE2EID), content, 0700); err != nil {
		t.Fatal(err)
	}
	m := mod.Manifest{
		Schema: 1, ID: svcE2EID, Version: "1.1.0", Kind: mod.KindService,
		OS: runtime.GOOS, Arch: runtime.GOARCH, HostAPI: mod.APIRange{Min: 1, Max: 1},
		ModuleAPI: 1, Entry: "bin/" + svcE2EID,
		Files: []mod.FileEntry{{Path: "bin/" + svcE2EID, SHA256: hex.EncodeToString(sum[:]), Size: int64(len(content))}},
	}
	raw, _ := json.Marshal(m)
	if err := os.WriteFile(filepath.Join(pkg, "manifest.json"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	sign := testkit.ModulePublisher(t, dir)
	sign(pkg, "svc-e2e-nonce-1")
	res, perr := c.Call("updater.modules.apply", map[string]any{
		"operation_id": "e2e-apply", "module_id": svcE2EID, "kit_dir": pkg,
	})
	if perr != nil {
		t.Fatalf("apply: %v", perr)
	}
	tx, _ := res["transaction_id"].(string)
	if tx == "" || res["installed"] != true {
		t.Fatalf("apply: %+v", res)
	}
	// Откат тем же пакетом (restore-путь kit_dir): свежая подпись, тот же digest.
	sign(pkg, "svc-e2e-nonce-2")
	res, perr = c.Call("updater.modules.rollback", map[string]any{
		"operation_id": "e2e-rb", "module_id": svcE2EID, "kit_dir": pkg,
	})
	if perr != nil {
		t.Fatalf("rollback: %v", perr)
	}
	if res["rolled_back"] != true {
		t.Errorf("rollback: %+v", res)
	}
}
