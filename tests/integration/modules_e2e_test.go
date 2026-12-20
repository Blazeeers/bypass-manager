package integration

// Живой smoke-тест каталога модулей (M06): демон + транспорт + клиент. Модуль
// устанавливается в каталог реестра демона (<профиль>/modules) тем же
// internal/modulestore, после чего modules.list/get/plan/enable/disable
// выполняются через реальный RPC-путь.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"github.com/Blazeeers/bypass-manager/internal/testkit"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	mod "github.com/Blazeeers/bypass-manager/contracts/modules/v1"
	"github.com/Blazeeers/bypass-manager/internal/modulestore"
	"github.com/Blazeeers/bypass-manager/internal/protocol"
)

// makeLivePackage — валидный пакет модуля в dir (manifest + файл точки входа).
func makeLivePackage(t *testing.T, dir, id string) {
	t.Helper()
	content := []byte("live module content " + id)
	sum := sha256.Sum256(content)
	if err := os.MkdirAll(filepath.Join(dir, "bin"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "bin", id), content, 0o700); err != nil {
		t.Fatal(err)
	}
	m := mod.Manifest{
		Schema: 1, ID: id, Version: "1.0.0", Kind: mod.KindOneshot,
		OS: runtime.GOOS, Arch: runtime.GOARCH, HostAPI: mod.APIRange{Min: 1, Max: 1},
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

// installLiveModule — установка пакета pkgDir в реестр каталога демона.
func installLiveModule(t *testing.T, storeDir, pkgDir, id string) {
	t.Helper()
	makeLivePackage(t, pkgDir, id)
	if _, err := modulestore.New(storeDir).Install(pkgDir); err != nil {
		t.Fatal(err)
	}
}

func TestModulesLiveCatalog(t *testing.T) {
	_, dir := startServer(t)
	installLiveModule(t, filepath.Join(dir, "modules"), t.TempDir(), "diag")

	c := dial(t, dir)
	if err := c.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatalf("deadline: %v", err)
	}
	if _, perr := c.Hello("integration-modules", "1.0", protocol.ChannelCommands, c.Token(dir)); perr != nil {
		t.Fatalf("hello: %v", perr)
	}

	// modules.list: каталог виден по живому RPC.
	res, perr := c.Call("modules.list", nil)
	if perr != nil {
		t.Fatalf("modules.list: %v", perr)
	}
	if cn, ok := res["count"].(json.Number); !ok || cn.String() != "1" {
		t.Fatalf("count=%v", res["count"])
	}
	items, _ := res["modules"].([]any)
	m0 := items[0].(map[string]any)
	if m0["id"] != "diag" || m0["status"] != "ready" || m0["enabled"] != true {
		t.Errorf("каталог: %+v", m0)
	}

	// modules.get отсутствующего — INVALID_PARAMS (absent).
	if _, perr := c.Call("modules.get", map[string]any{"module_id": "ghost"}); perr == nil || perr.Kind != protocol.KindInvalidParams {
		t.Errorf("absent: %v", perr)
	}

	// modules.disable → disabled; повтор enable возвращает ready.
	if _, perr := c.Call("modules.disable", map[string]any{"operation_id": "op-d", "module_id": "diag"}); perr != nil {
		t.Fatalf("disable: %v", perr)
	}
	res, perr = c.Call("modules.enable", map[string]any{"operation_id": "op-e", "module_id": "diag"})
	if perr != nil {
		t.Fatalf("enable: %v", perr)
	}
	if m, _ := res["module"].(map[string]any); m["status"] != "ready" {
		t.Errorf("enable: %+v", res)
	}

	// modules.plan — без эффектов, с контрольной суммой.
	res, perr = c.Call("modules.plan", nil)
	if perr != nil {
		t.Fatalf("plan: %v", perr)
	}
	if res["effects"] != false || res["checksum"] == nil {
		t.Errorf("plan: %+v", res)
	}

	// updater.modules.apply — установка пакета из kit_dir по живому RPC.
	pkg := t.TempDir()
	makeLivePackage(t, pkg, "diag2")
	sign := testkit.ModulePublisher(t, dir)
	sign(pkg, "one")
	res, perr = c.Call("updater.modules.apply", map[string]any{"operation_id": "op-a", "module_id": "diag2", "kit_dir": pkg})
	if perr != nil {
		t.Fatalf("updater.modules.apply: %v", perr)
	}
	if res["module_id"] != "diag2" || res["installed"] != true || res["transaction_id"] == nil {
		t.Errorf("apply: %+v", res)
	}
	// Повторная установка (модуль уже есть) — отказ.
	if _, perr := c.Call("updater.modules.apply", map[string]any{"operation_id": "op-a2", "module_id": "diag", "kit_dir": pkg}); perr == nil {
		t.Error("повторная установка должна отклоняться")
	}
	// updater.modules.rollback — восстановление пакета.
	sign(pkg, "two")
	res, perr = c.Call("updater.modules.rollback", map[string]any{"operation_id": "op-r", "module_id": "diag2", "kit_dir": pkg})
	if perr != nil {
		t.Fatalf("updater.modules.rollback: %v", perr)
	}
	if res["rolled_back"] != true {
		t.Errorf("rollback: %+v", res)
	}
}
