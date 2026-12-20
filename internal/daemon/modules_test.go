package daemon

// Тесты каталога модулей демона (M06): modules.list/get/plan/enable/disable
// и статусы absent/disabled/incompatible/ready; идемпотентность мутаций по
// operation_id и конфликт иных параметров.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"github.com/Blazeeers/bypass-manager/internal/testkit"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	mod "github.com/Blazeeers/bypass-manager/contracts/modules/v1"
	"github.com/Blazeeers/bypass-manager/internal/modulestore"
	"github.com/Blazeeers/bypass-manager/internal/protocol"
)

// makeDaemonModule — валидный пакет модуля в dir (manifest + файл точки входа)
// с заявленными платформой os/arch.
func makeDaemonModule(t *testing.T, dir, id, goos, arch string) {
	t.Helper()
	content := []byte("daemon module content " + id)
	sum := sha256.Sum256(content)
	if err := os.MkdirAll(filepath.Join(dir, "bin"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "bin", id), content, 0o700); err != nil {
		t.Fatal(err)
	}
	m := mod.Manifest{
		Schema: 1, ID: id, Version: "1.0.0", Kind: mod.KindOneshot,
		OS: goos, Arch: arch, HostAPI: mod.APIRange{Min: 1, Max: 1},
		ModuleAPI: 1, Entry: "bin/" + id,
		Provides: []string{id + ".feat"},
		Files:    []mod.FileEntry{{Path: "bin/" + id, SHA256: hex.EncodeToString(sum[:]), Size: int64(len(content))}},
	}
	raw, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "manifest.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

// otherOS — платформа, отличная от хоста (для статуса incompatible).
func otherOS() string {
	if runtime.GOOS == "linux" {
		return "windows"
	}
	return "linux"
}

func TestModulesListGetStatuses(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	// Готовый модуль (платформа хоста).
	pkgReady := t.TempDir()
	makeDaemonModule(t, pkgReady, "ready", runtime.GOOS, runtime.GOARCH)
	if _, err := s.moduleStore.Install(pkgReady); err != nil {
		t.Fatal(err)
	}
	// Несовместимый модуль (другая ОС).
	pkgIncompat := t.TempDir()
	makeDaemonModule(t, pkgIncompat, "incompat", otherOS(), runtime.GOARCH)
	if _, err := s.moduleStore.Install(pkgIncompat); err != nil {
		t.Fatal(err)
	}

	// modules.list: ready + incompatible.
	out, perr := s.dispatch("modules.list", map[string]any{})
	if perr != nil {
		t.Fatal(perr)
	}
	if c, _ := out["count"].(int); c != 2 {
		t.Fatalf("count=%v, хотим 2", out["count"])
	}
	items, _ := out["modules"].([]any)
	byID := map[string]map[string]any{}
	for _, it := range items {
		m := it.(map[string]any)
		byID[m["id"].(string)] = m
	}
	if byID["ready"]["status"] != "ready" || byID["ready"]["enabled"] != true {
		t.Errorf("ready: %+v", byID["ready"])
	}
	if byID["incompat"]["status"] != "incompatible" {
		t.Errorf("incompat: %+v", byID["incompat"])
	}
	if byID["incompat"]["reason"] == nil || byID["incompat"]["reason"] == "" {
		t.Errorf("incompatible без причины: %+v", byID["incompat"])
	}

	// modules.get готового.
	got, perr := s.dispatch("modules.get", map[string]any{"module_id": "ready"})
	if perr != nil {
		t.Fatal(perr)
	}
	if got["status"] != "ready" || got["version"] != "1.0.0" {
		t.Errorf("get ready: %+v", got)
	}

	// modules.get отсутствующего → INVALID_PARAMS (absent).
	if _, perr := s.dispatch("modules.get", map[string]any{"module_id": "ghost"}); perr == nil || perr.Kind != protocol.KindInvalidParams {
		t.Errorf("absent: %v", perr)
	}
}

func TestModulesEnableDisableIdempotent(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	pkg := t.TempDir()
	makeDaemonModule(t, pkg, "diag", runtime.GOOS, runtime.GOARCH)
	if _, err := s.moduleStore.Install(pkg); err != nil {
		t.Fatal(err)
	}

	// disable → disabled.
	params := map[string]any{"operation_id": "op-1", "module_id": "diag"}
	out, perr := s.dispatch("modules.disable", params)
	if perr != nil {
		t.Fatal(perr)
	}
	if m, _ := out["module"].(map[string]any); m["status"] != "disabled" {
		t.Fatalf("disable: %+v", out)
	}
	// Повтор того же operation_id — тот же результат без повторного эффекта.
	out2, perr := s.dispatch("modules.disable", params)
	if perr != nil {
		t.Fatal(perr)
	}
	if !jsonEqual(out, out2) {
		t.Errorf("повтор != исходный результат: %v vs %v", out, out2)
	}
	// Иной отпечаток при том же operation_id → OPERATION_CONFLICT.
	conflict := map[string]any{"operation_id": "op-1", "module_id": "diag"}
	if _, perr := s.dispatch("modules.enable", conflict); perr == nil || perr.Kind != protocol.KindOperationConflict {
		t.Errorf("конфликт: %v", perr)
	}
	// enable → ready.
	out3, perr := s.dispatch("modules.enable", map[string]any{"operation_id": "op-2", "module_id": "diag"})
	if perr != nil {
		t.Fatal(perr)
	}
	if m, _ := out3["module"].(map[string]any); m["status"] != "ready" {
		t.Fatalf("enable: %+v", out3)
	}
	// Отсутствующий модуль → INVALID_PARAMS, без побочных эффектов.
	if _, perr := s.dispatch("modules.enable", map[string]any{"operation_id": "op-3", "module_id": "ghost"}); perr == nil || perr.Kind != protocol.KindInvalidParams {
		t.Errorf("enable absent: %v", perr)
	}
}

func TestModulesPlanNoEffects(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	pkg := t.TempDir()
	makeDaemonModule(t, pkg, "diag", runtime.GOOS, runtime.GOARCH)
	if _, err := s.moduleStore.Install(pkg); err != nil {
		t.Fatal(err)
	}
	if err := s.moduleStore.Disable("diag"); err != nil {
		t.Fatal(err)
	}
	out, perr := s.dispatch("modules.plan", map[string]any{})
	if perr != nil {
		t.Fatal(perr)
	}
	if out["effects"] != false {
		t.Errorf("plan effects=%v", out["effects"])
	}
	if out["checksum"] == nil || out["checksum"] == "" {
		t.Errorf("plan без контрольной суммы: %+v", out)
	}
	plan, _ := out["plan"].([]any)
	if len(plan) != 1 {
		t.Fatalf("plan=%v", out["plan"])
	}
	p0 := plan[0].(map[string]any)
	if p0["id"] != "diag" || p0["action"] != "enable" || p0["status"] != "disabled" {
		t.Errorf("plan entry: %+v", p0)
	}
	// План не изменил состояние модуля.
	e, err := s.moduleStore.Get("diag")
	if err != nil || e.State != "disabled" {
		t.Errorf("plan изменил состояние: %v %v", e.State, err)
	}
}

// TestUpdaterModulesApplyRollback — установка и откат модуля в роли обновлятора
// (M06): идемпотентность apply, отклонение повторной установки, откат с
// восстановлением пакета; битый пакет при откате не удаляет модуль.
func TestUpdaterModulesApplyRollback(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	pkg := t.TempDir()
	makeDaemonModule(t, pkg, "diag", runtime.GOOS, runtime.GOARCH)

	// apply: установка модуля из пакета.
	sign := testkit.ModulePublisher(t, s.profileDir)
	sign(pkg, "one")
	out, perr := s.dispatch("updater.modules.apply", map[string]any{
		"operation_id": "op-apply", "module_id": "diag", "kit_dir": pkg,
	})
	if perr != nil {
		t.Fatalf("apply: %v", perr)
	}
	if out["module_id"] != "diag" || out["transaction_id"] == nil {
		t.Errorf("apply: %+v", out)
	}
	if _, err := s.moduleStore.Get("diag"); err != nil {
		t.Errorf("модуль не установлен: %v", err)
	}
	// Повтор того же operation_id — тот же результат без повторного эффекта.
	out2, perr := s.dispatch("updater.modules.apply", map[string]any{
		"operation_id": "op-apply", "module_id": "diag", "kit_dir": pkg,
	})
	if perr != nil {
		t.Fatalf("повтор apply: %v", perr)
	}
	if !jsonEqual(out, out2) {
		t.Errorf("повтор != исходный: %v vs %v", out, out2)
	}
	// Повторная установка (новый operation_id, модуль уже есть) — отказ.
	if _, perr := s.dispatch("updater.modules.apply", map[string]any{
		"operation_id": "op-apply2", "module_id": "diag", "kit_dir": pkg,
	}); perr == nil {
		t.Error("повторная установка должна отклоняться")
	}

	// rollback: восстановить пакет (remove + install).
	sign(pkg, "two")
	out3, perr := s.dispatch("updater.modules.rollback", map[string]any{
		"operation_id": "op-rb", "module_id": "diag", "kit_dir": pkg,
	})
	if perr != nil {
		t.Fatalf("rollback: %v", perr)
	}
	if out3["rolled_back"] != true {
		t.Errorf("rollback: %+v", out3)
	}
	if _, err := s.moduleStore.Get("diag"); err != nil {
		t.Errorf("модуль не восстановлен: %v", err)
	}

	// rollback с битым пакетом — отказ без удаления модуля.
	bad := t.TempDir()
	makeDaemonModule(t, bad, "diag", runtime.GOOS, runtime.GOARCH)
	raw, _ := os.ReadFile(filepath.Join(bad, "manifest.json"))
	var m map[string]any
	json.Unmarshal(raw, &m)
	m["version"] = "1.0" // невалидная версия
	badRaw, _ := json.Marshal(m)
	os.WriteFile(filepath.Join(bad, "manifest.json"), badRaw, 0o600)
	if _, perr := s.dispatch("updater.modules.rollback", map[string]any{
		"operation_id": "op-rb2", "module_id": "diag", "kit_dir": bad,
	}); perr == nil {
		t.Error("rollback с битым пакетом должен отклоняться")
	}
	if _, err := s.moduleStore.Get("diag"); err != nil {
		t.Errorf("битый пакет при откате удалил модуль: %v", err)
	}
}

// TestModulesRevisionAndSource — source (каталог пакета) и ревизия в сводке;
// каждая мутация увеличивает ревизию.
func TestModulesRevisionAndSource(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	pkg := t.TempDir()
	makeDaemonModule(t, pkg, "diag", runtime.GOOS, runtime.GOARCH)
	if _, err := s.moduleStore.Install(pkg); err != nil {
		t.Fatal(err)
	}
	got, perr := s.dispatch("modules.get", map[string]any{"module_id": "diag"})
	if perr != nil {
		t.Fatal(perr)
	}
	if got["source"] != pkg {
		t.Errorf("source=%v, хотим %s", got["source"], pkg)
	}
	if rev, _ := got["revision"].(int); rev != 1 {
		t.Errorf("revision=%v после установки, хотим 1", got["revision"])
	}
	if _, perr := s.dispatch("modules.disable", map[string]any{"operation_id": "op-r1", "module_id": "diag"}); perr != nil {
		t.Fatal(perr)
	}
	got, _ = s.dispatch("modules.get", map[string]any{"module_id": "diag"})
	if rev, _ := got["revision"].(int); rev != 2 {
		t.Errorf("revision=%v после disable, хотим 2", got["revision"])
	}
}

// TestModulesExpectedRevision — устаревшая ревизия отклоняется до записи
// намерения (без побочных эффектов), совпавшая выполняется.
func TestModulesExpectedRevision(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	pkg := t.TempDir()
	makeDaemonModule(t, pkg, "diag", runtime.GOOS, runtime.GOARCH)
	if _, err := s.moduleStore.Install(pkg); err != nil {
		t.Fatal(err)
	}
	if _, perr := s.dispatch("modules.disable", map[string]any{
		"operation_id": "op-rev", "module_id": "diag", "expected_revision": json.Number("99"),
	}); perr == nil || perr.Kind != protocol.KindStaleRevision {
		t.Errorf("устаревшая ревизия = %v, хотим STALE_REVISION", perr)
	}
	if e, _ := s.moduleStore.Get("diag"); e.State != modulestore.StateInstalled {
		t.Errorf("проверка ревизии изменила состояние: %v", e.State)
	}
	out, perr := s.dispatch("modules.disable", map[string]any{
		"operation_id": "op-rev2", "module_id": "diag", "expected_revision": json.Number("1"),
	})
	if perr != nil {
		t.Fatalf("совпавшая ревизия: %v", perr)
	}
	if m, _ := out["module"].(map[string]any); m["status"] != "disabled" {
		t.Errorf("disable с ревизией: %+v", out)
	}
}

// TestModulesBusyStateWriteFails — отказ записи состояния модуля даёт BUSY
// (каталог не может выполнить мутацию).
func TestModulesBusyStateWriteFails(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	pkg := t.TempDir()
	makeDaemonModule(t, pkg, "diag", runtime.GOOS, runtime.GOARCH)
	if _, err := s.moduleStore.Install(pkg); err != nil {
		t.Fatal(err)
	}
	statePath := filepath.Join(s.moduleStore.Dir(), "diag", "state.json")
	if err := os.Chmod(statePath, 0o444); err != nil {
		t.Skipf("chmod недоступен: %v", err)
	}
	defer os.Chmod(statePath, 0o600)
	_, perr := s.dispatch("modules.disable", map[string]any{"operation_id": "op-busy", "module_id": "diag"})
	if perr == nil || perr.Kind != protocol.KindBusy {
		t.Errorf("отказ записи состояния = %v, хотим BUSY", perr)
	}
}

func jsonEqual(a, b map[string]any) bool {
	ja, _ := json.Marshal(a)
	jb, _ := json.Marshal(b)
	return string(ja) == string(jb)
}
