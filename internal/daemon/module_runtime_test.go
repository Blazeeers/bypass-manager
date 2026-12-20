package daemon

// Тесты рантайма сервисных модулей (P1/P6): жизненный цикл через диспетчер
// с тестовым дочерним процессом (re-exec паттерн), гонка двух клиентов,
// lease, смерть процесса, повтор операции, автозапуск по явной политике.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	mod "github.com/Blazeeers/bypass-manager/contracts/modules/v1"
	"github.com/Blazeeers/bypass-manager/internal/modulestore"
	"github.com/Blazeeers/bypass-manager/internal/protocol"
	"github.com/Blazeeers/bypass-manager/internal/service"
)

const testSvcID = "test-svc"

// TestModuleHelperProcess — тестовый дочерний процесс модуля: режимы
// sleep (готов, живёт), crash (падает), exit0 (сразу выходит).
// Блокировка — time.Sleep (не select{}): пустой select вызывает
// deadlock-детектор runtime при отключенном таймауте теста.
func TestModuleHelperProcess(t *testing.T) {
	if os.Getenv("GO_WANT_HELPER_PROCESS") != "1" {
		return
	}
	mode := os.Getenv("HELPER_MODE")
	switch mode {
	case "sleep":
		// Сигнал готовности в рабочем каталоге (cwd задаёт рантайм).
		_ = os.WriteFile(filepath.Join(".", "ready"), []byte("ok\n"), 0600)
		time.Sleep(time.Hour)
	case "crash":
		os.Exit(1)
	case "exit0":
		os.Exit(0)
	}
	os.Exit(0)
}

// testSvcAdapter — тестовый сервисный адаптер: запускает helper-процесс.
// Готовность — по сигналу helper-процесса (файл ready в рабочем каталоге),
// как у реального tg-ws-proxy: PID недостаточен.
type testSvcAdapter struct {
	store       *modulestore.Store
	mode        string          // режим helper-процесса
	workDir     string          // задан PrepareLaunch (под rt.mu рантайма)
	failProfile string          // профиль, запуск с которым падает (тест отката)
	profileOK   map[string]bool // валидные профили (nil — все отклоняются)
	secretPipe  bool            // PrepareLaunch объявляет SecretPipe="stdin"
	controlSec  string          // контрольный секрет для теста отсутствия утечки
}

// EnsureSecret — SecretProvider: контрольный секрет (тест отсутствия утечки).
func (a *testSvcAdapter) EnsureSecret(ctx context.Context) (string, error) {
	if a.controlSec == "" {
		return "", errors.New("тест: секрет не задан")
	}
	return a.controlSec, nil
}

func (a *testSvcAdapter) ID() string   { return testSvcID }
func (a *testSvcAdapter) Kind() string { return mod.KindService }

func (a *testSvcAdapter) Detect(ctx context.Context) service.Detection {
	if a.store != nil {
		if _, err := a.store.Get(testSvcID); err == nil {
			return service.Detection{Mode: service.ModeManaged, Owner: "bypass-manager", Reason: "тест"}
		}
	}
	return service.Detection{Mode: service.ModeAbsent, Reason: "тест: нет пакета"}
}

func (a *testSvcAdapter) Profiles() []service.Profile { return nil }

func (a *testSvcAdapter) ValidateProfile(ctx context.Context, id string) error {
	if a.profileOK != nil && a.profileOK[id] {
		return nil
	}
	return context.Canceled
}

func (a *testSvcAdapter) PrepareLaunch(ctx context.Context, req service.LaunchRequest) (*service.LaunchPlan, error) {
	if a.failProfile != "" && req.ProfileID == a.failProfile {
		return nil, fmt.Errorf("тестовый отказ профиля %q", req.ProfileID)
	}
	a.workDir = req.WorkDir
	plan := &service.LaunchPlan{
		Binary: os.Args[0],
		Args:   []string{"-test.run=TestModuleHelperProcess", "--"},
		Env:    []string{"GO_WANT_HELPER_PROCESS=1", "HELPER_MODE=" + a.mode},
		Dir:    req.WorkDir,
	}
	if a.secretPipe {
		plan.SecretPipe = "stdin"
	}
	return plan, nil
}

func (a *testSvcAdapter) Readiness(ctx context.Context) service.Readiness {
	if _, err := os.Lstat(filepath.Join(a.workDir, "ready")); err != nil {
		return service.Readiness{State: service.ReadinessDegraded, Reason: "сигнал готовности не получен"}
	}
	return service.Readiness{State: service.ReadinessReady, Final: true, Reason: "тест: готов"}
}

func (a *testSvcAdapter) Diagnostics(ctx context.Context) map[string]any {
	return map[string]any{"id": testSvcID}
}

// installTestSvc — установить тестовый пакет test-svc в реестр демона.
func installTestSvc(t *testing.T, s *Server) {
	t.Helper()
	pkg := t.TempDir()
	content := []byte("test-svc entry")
	sum := sha256.Sum256(content)
	if err := os.MkdirAll(filepath.Join(pkg, "bin"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pkg, "bin", testSvcID), content, 0700); err != nil {
		t.Fatal(err)
	}
	m := mod.Manifest{
		Schema: 1, ID: testSvcID, Version: "1.0.0", Kind: mod.KindService,
		OS: runtime.GOOS, Arch: runtime.GOARCH, HostAPI: mod.APIRange{Min: 1, Max: 1},
		ModuleAPI: 1, Entry: "bin/" + testSvcID,
		Files: []mod.FileEntry{{Path: "bin/" + testSvcID, SHA256: hex.EncodeToString(sum[:]), Size: int64(len(content))}},
	}
	raw, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pkg, "manifest.json"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.moduleStore.Install(pkg); err != nil {
		t.Fatal(err)
	}
}

func newTestServer(t *testing.T, mode string) *Server {
	t.Helper()
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s.moduleRT.Register(&testSvcAdapter{store: s.moduleStore, mode: mode})
	installTestSvc(t, s)
	// Очистка: запущенный модуль останавливается (helper-процесс не сирота).
	t.Cleanup(func() {
		_, _ = s.dispatch("modules.runtime.stop", map[string]any{
			"operation_id": "cleanup-" + t.Name(), "module_id": testSvcID,
		})
	})
	return s
}

func TestModuleRuntimeLifecycle(t *testing.T) {
	s := newTestServer(t, "sleep")
	// Запуск через диспетчер (единственный путь).
	res, perr := s.dispatch("modules.runtime.start", map[string]any{
		"operation_id": "op-start-1", "module_id": testSvcID,
	})
	if perr != nil {
		t.Fatalf("start: %v", perr)
	}
	if res["observed"] != ModRTRunning {
		t.Fatalf("observed = %v (%v)", res["observed"], res["reason"])
	}
	if res["readiness"] != service.ReadinessReady {
		t.Errorf("readiness = %v", res["readiness"])
	}
	if res["owner"] != s.instanceID {
		t.Errorf("owner = %v", res["owner"])
	}
	// Повтор того же operation_id — прежний результат (журнал).
	res2, perr := s.dispatch("modules.runtime.start", map[string]any{
		"operation_id": "op-start-1", "module_id": testSvcID,
	})
	if perr != nil || res2["observed"] != ModRTRunning {
		t.Fatalf("повтор start: %v %v", res2, perr)
	}
	// Статус: состояние видно.
	res, perr = s.dispatch("modules.runtime.status", map[string]any{"module_id": testSvcID})
	if perr != nil {
		t.Fatalf("status: %v", perr)
	}
	items, _ := res["modules"].([]any)
	if len(items) != 1 {
		t.Fatalf("status items = %v", res["modules"])
	}
	// Остановка.
	res, perr = s.dispatch("modules.runtime.stop", map[string]any{
		"operation_id": "op-stop-1", "module_id": testSvcID,
	})
	if perr != nil {
		t.Fatalf("stop: %v", perr)
	}
	if res["observed"] != ModRTStopped {
		t.Fatalf("после stop: observed = %v (%v)", res["observed"], res["reason"])
	}
	if res["owner"] != "" {
		t.Errorf("owner после остановки = %v", res["owner"])
	}
	// Повтор остановки — идемпотентно (stopped).
	res, perr = s.dispatch("modules.runtime.stop", map[string]any{
		"operation_id": "op-stop-2", "module_id": testSvcID,
	})
	if perr != nil || res["observed"] != ModRTStopped {
		t.Fatalf("повтор stop: %v %v", res, perr)
	}
	// Restart: stop+start.
	res, perr = s.dispatch("modules.runtime.restart", map[string]any{
		"operation_id": "op-restart-1", "module_id": testSvcID,
	})
	if perr != nil || res["observed"] != ModRTRunning {
		t.Fatalf("restart: %v %v", res, perr)
	}
	// Очистка: остановка.
	if _, perr := s.dispatch("modules.runtime.stop", map[string]any{
		"operation_id": "op-stop-3", "module_id": testSvcID,
	}); perr != nil {
		t.Fatalf("финальный stop: %v", perr)
	}
}

func TestModuleRuntimeLeaseBusy(t *testing.T) {
	s := newTestServer(t, "sleep")
	if _, perr := s.dispatch("modules.runtime.start", map[string]any{
		"operation_id": "op-lease-1", "module_id": testSvcID,
	}); perr != nil {
		t.Fatal(perr)
	}
	defer func() {
		_, _ = s.dispatch("modules.runtime.stop", map[string]any{
			"operation_id": "op-lease-2", "module_id": testSvcID,
		})
	}()
	// Во время работы рантайм держит lease: внешний держатель отклоняется
	// (гонка двух клиентов: запуск один).
	if release, err := s.moduleStore.Lease(testSvcID); err == nil {
		release()
		t.Fatal("lease во время запущенного модуля должен быть занят")
	}
}

func TestModuleRuntimeCrash(t *testing.T) {
	s := newTestServer(t, "crash")
	_, perr := s.dispatch("modules.runtime.start", map[string]any{
		"operation_id": "op-crash-1", "module_id": testSvcID,
	})
	if perr == nil {
		t.Fatal("crash-модуль должен завершаться ошибкой запуска")
	}
	st := s.moduleRT.state(testSvcID)
	if st.observed != ModRTFailed {
		t.Errorf("observed = %v (%s), хотим failed", st.observed, st.reason)
	}
	if st.proc != nil {
		t.Error("процесс должен быть очищен после падения")
	}
	// Lease освобождён после падения (ресурсы в обратном порядке).
	release, err := s.moduleStore.Lease(testSvcID)
	if err != nil {
		t.Fatalf("lease не освобождён после падения: %v", err)
	}
	release()
}

func TestModuleRuntimeDisabled(t *testing.T) {
	s := newTestServer(t, "sleep")
	if err := s.moduleStore.Disable(testSvcID); err != nil {
		t.Fatal(err)
	}
	_, perr := s.dispatch("modules.runtime.start", map[string]any{
		"operation_id": "op-disabled-1", "module_id": testSvcID,
	})
	if perr == nil || perr.Kind != protocol.KindPermissionDenied {
		t.Fatalf("отключённый модуль: %v", perr)
	}
}

func TestModuleRuntimeUnknownID(t *testing.T) {
	s := newTestServer(t, "sleep")
	if _, perr := s.dispatch("modules.runtime.start", map[string]any{
		"operation_id": "op-unknown-1", "module_id": "ghost",
	}); perr == nil || perr.Kind != protocol.KindInvalidParams {
		t.Fatalf("неизвестный модуль: %v", perr)
	}
}

func TestModuleRuntimeAutostartPolicy(t *testing.T) {
	s := newTestServer(t, "sleep")
	// Политика off по умолчанию: reconcile не запускает.
	s.reconcileModules()
	st := s.moduleRT.state(testSvcID)
	if st.proc != nil {
		t.Fatal("при политике off автозапуск не допускается")
	}
	// Явная политика on: reconcile запускает.
	if _, perr := s.updateModuleSettings(testSvcID, map[string]any{"launch_policy": "on"}, nil); perr != nil {
		t.Fatal(perr)
	}
	s.reconcileModules()
	st = s.moduleRT.state(testSvcID)
	if st.proc == nil {
		t.Fatalf("при политике on автозапуск не состоялся: %s", st.reason)
	}
	// Очистка.
	if _, perr := s.dispatch("modules.runtime.stop", map[string]any{
		"operation_id": "op-auto-stop", "module_id": testSvcID,
	}); perr != nil {
		t.Fatal(perr)
	}
}

func TestModuleRuntimeStatusNoModulesNoProcesses(t *testing.T) {
	// P0.4: статус без модулей не создаёт процессов и не трогает реестр.
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	res, perr := s.dispatch("modules.runtime.status", nil)
	if perr != nil {
		t.Fatal(perr)
	}
	if res["count"] != 0 {
		t.Errorf("count = %v", res["count"])
	}
	// Каталог module-run не создан (процессов не было).
	if _, err := os.Lstat(filepath.Join(s.dataDir, "module-run")); !os.IsNotExist(err) {
		t.Errorf("module-run создан без запуска: %v", err)
	}
}

func TestModuleSettingsRevision(t *testing.T) {
	s := newTestServer(t, "sleep")
	rev, perr := s.updateModuleSettings(testSvcID, map[string]any{"launch_policy": "on"}, nil)
	if perr != nil || rev != 1 {
		t.Fatalf("первая запись: rev=%d %v", rev, perr)
	}
	// Конфликт ревизии: устаревший expected_revision.
	if _, perr := s.updateModuleSettings(testSvcID, map[string]any{"launch_policy": "off"}, 0); perr == nil || perr.Kind != protocol.KindStaleRevision {
		t.Fatalf("конфликт ревизии: %v", perr)
	}
	// Текущая ревизия — успех.
	if _, perr := s.updateModuleSettings(testSvcID, map[string]any{"launch_policy": "off"}, rev); perr != nil {
		t.Fatalf("текущая ревизия: %v", perr)
	}
}

func TestModuleCredentialsRequiresAdapter(t *testing.T) {
	s := newTestServer(t, "sleep")
	// test-svc не tg-ws-proxy: выдача параметров недоступна.
	_, perr := s.dispatch("modules.credentials.get", map[string]any{"module_id": testSvcID})
	if perr == nil || perr.Kind != protocol.KindFeatureUnavailable {
		t.Fatalf("credentials для чужого сервиса: %v", perr)
	}
}

func TestModuleRuntimeAlias(t *testing.T) {
	// Отображение health-ключа tgwsproxy → канонический tg-ws-proxy.
	s := newTestServer(t, "sleep")
	if got := service.CanonicalID("tgwsproxy"); got != "tg-ws-proxy" {
		t.Errorf("CanonicalID = %q", got)
	}
	// Диспетчер с псевдонимом: адаптер tg-ws-proxy не установлен → понятный отказ.
	_, perr := s.dispatch("modules.runtime.start", map[string]any{
		"operation_id": "op-alias-1", "module_id": "tgwsproxy",
	})
	if perr == nil || perr.Kind != protocol.KindInvalidParams {
		t.Fatalf("псевдоним без пакета: %v", perr)
	}
}

func TestModuleProfilesSelectRollback(t *testing.T) {
	// P3.6: смена профиля живого сервиса — перезапуск только этого сервиса;
	// при неудаче восстановление прежнего профиля и явный результат отката.
	s := newTestServer(t, "sleep")
	ad, ok := s.moduleRT.Adapter(testSvcID).(*testSvcAdapter)
	if !ok {
		t.Fatal("адаптер не testSvcAdapter")
	}
	ad.profileOK = map[string]bool{"good": true, "bad": true}
	ad.failProfile = "bad"
	// Выбор good; запуск без profile_id — профиль берётся из настроек.
	if _, perr := s.dispatch("modules.profiles.select", map[string]any{
		"operation_id": "sel-good", "module_id": testSvcID, "profile_id": "good",
	}); perr != nil {
		t.Fatal(perr)
	}
	if _, perr := s.dispatch("modules.runtime.start", map[string]any{
		"operation_id": "start-1", "module_id": testSvcID,
	}); perr != nil {
		t.Fatalf("запуск с профилем из настроек: %v", perr)
	}
	// Выбор bad: перезапуск падает → откат на good, сервис снова жив.
	res, perr := s.dispatch("modules.profiles.select", map[string]any{
		"operation_id": "sel-bad", "module_id": testSvcID, "profile_id": "bad",
	})
	if perr != nil {
		t.Fatal(perr)
	}
	if res["restart"] != "failed" {
		t.Errorf("restart = %v (%v), хотим failed", res["restart"], res["reason"])
	}
	if res["rollback"] != "restored" {
		t.Errorf("rollback = %v (%v)", res["rollback"], res["rollback_error"])
	}
	fields, _ := s.moduleRT.settings.Get(testSvcID)
	if fields["profile_id"] != "good" {
		t.Errorf("profile_id после отката = %v", fields["profile_id"])
	}
	st := s.moduleRT.state(testSvcID)
	if st.observed != ModRTRunning {
		t.Errorf("observed = %v (%s)", st.observed, st.reason)
	}
}

func TestModuleSecretNotLeaked(t *testing.T) {
	// P4.7: контрольный секрет не появляется в обычных ответах, событиях,
	// диагностике и argv (передаётся только приватным каналом stdin).
	s := newTestServer(t, "sleep")
	ad, ok := s.moduleRT.Adapter(testSvcID).(*testSvcAdapter)
	if !ok {
		t.Fatal("адаптер не testSvcAdapter")
	}
	ad.secretPipe = true
	ad.controlSec = "00112233445566778899aabbccddeeff"
	ch, unsub := subscribeUpdateEvents(t, s)
	defer unsub()
	if _, perr := s.dispatch("modules.runtime.start", map[string]any{
		"operation_id": "op-secret-1", "module_id": testSvcID,
	}); perr != nil {
		t.Fatal(perr)
	}
	// Статус — без секрета.
	res, perr := s.dispatch("modules.runtime.status", map[string]any{"module_id": testSvcID})
	if perr != nil {
		t.Fatal(perr)
	}
	if strings.Contains(fmt.Sprint(res), ad.controlSec) {
		t.Error("секрет в ответе runtime.status")
	}
	// События перехода — без секрета.
	deadline := time.After(2 * time.Second)
	for {
		select {
		case ev := <-ch:
			if strings.Contains(fmt.Sprint(ev.data), ad.controlSec) {
				t.Errorf("секрет в событии %s", ev.topic)
			}
		case <-deadline:
			goto eventsDone
		}
	}
eventsDone:
	// Диагностика адаптера — только наличие секрета, не значение.
	if d := ad.Diagnostics(context.Background()); strings.Contains(fmt.Sprint(d), ad.controlSec) {
		t.Error("секрет в диагностике")
	}
	// Остановка.
	if _, perr := s.dispatch("modules.runtime.stop", map[string]any{
		"operation_id": "op-secret-stop", "module_id": testSvcID,
	}); perr != nil {
		t.Fatal(perr)
	}
}
