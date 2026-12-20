package zapret2

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	mod "github.com/Blazeeers/bypass-manager/contracts/modules/v1"
	"github.com/Blazeeers/bypass-manager/internal/modulestore"
	"github.com/Blazeeers/bypass-manager/internal/service"
)

// fakeExec — шов команд: таблица «команда аргументы → вывод/ошибка».
type fakeExec struct {
	table map[string]fakeResult
	calls []string
}

type fakeResult struct {
	out string
	err error
}

func (f *fakeExec) run(name string, args ...string) (string, error) {
	key := name + " " + strings.Join(args, " ")
	f.calls = append(f.calls, key)
	if v, ok := f.table[key]; ok {
		return v.out, v.err
	}
	return "", errors.New("not found: " + key)
}

// synthPE — минимальный валидный PE-заголовок с указанным machine.
func synthPE(t *testing.T, machine uint16) []byte {
	t.Helper()
	buf := make([]byte, 512)
	buf[0], buf[1] = 'M', 'Z'
	binary.LittleEndian.PutUint32(buf[0x3c:], 0x80) // e_lfanew
	buf[0x80], buf[0x81] = 'P', 'E'
	binary.LittleEndian.PutUint16(buf[0x84:], machine)
	return buf
}

// writeTestPackage — валидный пакет модуля (manifest + файл точки входа).
func writeTestPackage(t *testing.T, dir, id, version string) {
	t.Helper()
	content := []byte("test entry " + id)
	sum := sha256.Sum256(content)
	mustMkdir(t, filepath.Join(dir, "bin"))
	mustWrite(t, filepath.Join(dir, "bin", id), string(content))
	m := mod.Manifest{
		Schema: 1, ID: id, Version: version, Kind: mod.KindService,
		OS: runtime.GOOS, Arch: runtime.GOARCH, HostAPI: mod.APIRange{Min: 1, Max: 1},
		ModuleAPI: 1, Entry: "bin/" + id,
		Files: []mod.FileEntry{{Path: "bin/" + id, SHA256: hex.EncodeToString(sum[:]), Size: int64(len(content))}},
	}
	raw, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	mustWrite(t, filepath.Join(dir, "manifest.json"), string(raw))
}

func installTestModule(t *testing.T, store *modulestore.Store, id, version string) {
	t.Helper()
	pkg := t.TempDir()
	writeTestPackage(t, pkg, id, version)
	if _, err := store.Install(pkg); err != nil {
		t.Skipf("установка тестового пакета невозможна: %v", err)
	}
}

func TestDetectManaged(t *testing.T) {
	dir := t.TempDir()
	store := modulestore.New(filepath.Join(dir, "modules"))
	installTestModule(t, store, "zapret2", "1.2.3")
	a := New(store)
	d := a.Detect(context.Background())
	if d.Mode != service.ModeManaged {
		t.Fatalf("mode = %q (%s), хотим managed", d.Mode, d.Reason)
	}
	if d.Owner != "bypass-manager" || d.Version != "1.2.3" {
		t.Errorf("detection = %+v", d)
	}
}

func TestDetectAbsent(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("платформенная логика Linux")
	}
	a := New(nil)
	a.SetSeams(nil, t.TempDir()) // пустая песочница: ничего не обнаружено
	d := a.Detect(context.Background())
	if d.Mode != service.ModeAbsent {
		t.Fatalf("mode = %q (%s), хотим absent", d.Mode, d.Reason)
	}
}

func TestDetectExternalLinuxStates(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("платформенная логика Linux")
	}
	cases := []struct {
		name     string
		unitFile bool
		dir      bool
		state    string // вывод systemctl is-active
		sysd     bool
		wantMode string
		wantOwn  string
	}{
		{"активная служба", true, true, "active\n", true, service.ModeExternal, "systemd"},
		{"failed", true, true, "failed\n", true, service.ModeExternal, "systemd"},
		{"inactive", true, true, "inactive\n", true, service.ModeExternal, "systemd"},
		{"юнит без systemd", true, false, "", false, service.ModeExternal, "systemd"},
		{"каталог без юнита", false, true, "", true, service.ModeExternal, "файловая"},
	}
	for _, c := range cases {
		root := t.TempDir()
		fx := &fakeExec{table: map[string]fakeResult{}}
		if c.sysd {
			fx.table["systemctl --version"] = fakeResult{out: "systemd 255"}
			fx.table["systemctl is-active zapret2.service"] = fakeResult{out: c.state}
		}
		a := New(nil)
		a.SetSeams(fx.run, root)
		if c.unitFile {
			mustMkdir(t, filepath.Join(root, "etc/systemd/system"))
			mustWrite(t, filepath.Join(root, "etc/systemd/system/zapret2.service"), "[Unit]\n")
		}
		if c.dir {
			mustMkdir(t, filepath.Join(root, "opt/zapret2"))
		}
		d := a.Detect(context.Background())
		if d.Mode != c.wantMode {
			t.Errorf("%s: mode = %q (%s), хотим %q", c.name, d.Mode, d.Reason, c.wantMode)
		}
		if c.wantOwn != "" && !strings.Contains(d.Owner, c.wantOwn) {
			t.Errorf("%s: owner = %q, хотим содержать %q", c.name, d.Owner, c.wantOwn)
		}
	}
}

func TestProfilesParse(t *testing.T) {
	raw := []byte(`{"schema":1,"profiles":[{"id":"general","version":"1.0.0","engine_gen":2,"os":"linux","min_version":"2.0.0","max_version":"2.9.9","resources":["lua/general.lua"],"checksums":{"lua/general.lua":"` + strings.Repeat("a", 64) + `"}}]}`)
	profiles, err := ParseProfiles(raw)
	if err != nil {
		t.Fatalf("ParseProfiles: %v", err)
	}
	if len(profiles) != 1 || profiles[0].ID != "general" {
		t.Fatalf("profiles = %+v", profiles)
	}
	// Невалидная схема — отказ.
	if _, err := ParseProfiles([]byte(`{"schema":2,"profiles":[]}`)); err == nil {
		t.Error("схема 2 должна отклоняться")
	}
	// Битый профиль в каталоге — отказ разбора.
	bad := []byte(`{"schema":1,"profiles":[{"id":"X!","version":"1.0.0","engine_gen":2,"os":"linux","min_version":"1.0.0","max_version":"2.0.0","resources":["a"],"checksums":{"a":"` + strings.Repeat("a", 64) + `"}}]}`)
	if _, err := ParseProfiles(bad); err == nil {
		t.Error("невалидный профиль должен отклоняться")
	}
}

func TestPrepareLaunchExternalRefused(t *testing.T) {
	a := New(nil)
	a.SetSeams(nil, t.TempDir())
	_, err := a.PrepareLaunch(context.Background(), service.LaunchRequest{Mode: service.ModeExternal})
	if err == nil {
		t.Fatal("external-запуск должен отклоняться")
	}
	if !strings.Contains(err.Error(), "внешняя установка") {
		t.Errorf("err = %v", err)
	}
}

func TestPrepareLaunchProfileArgs(t *testing.T) {
	dir := t.TempDir()
	store := modulestore.New(filepath.Join(dir, "modules"))
	installTestModule(t, store, "zapret2", "1.0.0")
	// Каталог профилей в слоте пакета.
	slot, err := store.Slot("zapret2")
	if err != nil {
		t.Fatal(err)
	}
	profiles := []byte(`{"schema":1,"profiles":[` +
		`{"id":"general","version":"1.0.0","engine_gen":2,"os":"linux","min_version":"2.0.0","max_version":"2.9.9","resources":["lua/general.lua"],"args":["--dpi-desync=fake"],"checksums":{"lua/general.lua":"` + strings.Repeat("a", 64) + `"}},` +
		`{"id":"legacy","version":"1.0.0","engine_gen":1,"os":"linux","min_version":"1.0.0","max_version":"1.9.9","resources":["lua/legacy.lua"],"checksums":{"lua/legacy.lua":"` + strings.Repeat("b", 64) + `"}}]}`)
	if err := os.WriteFile(filepath.Join(slot, "profiles.json"), profiles, 0600); err != nil {
		t.Fatal(err)
	}
	a := New(store)
	a.SetPrereqSeam(func(context.Context) error { return nil }) // тестовая платформа
	// Ресурсы профиля должны существовать в пакете.
	mustMkdir(t, filepath.Join(slot, "lua"))
	mustWrite(t, filepath.Join(slot, "lua/general.lua"), "--")
	plan, err := a.PrepareLaunch(context.Background(), service.LaunchRequest{
		Mode: service.ModeManaged, ProfileID: "general", WorkDir: t.TempDir(),
	})
	if err != nil {
		t.Fatalf("PrepareLaunch: %v", err)
	}
	if len(plan.Args) != 1 || plan.Args[0] != "--dpi-desync=fake" {
		t.Errorf("args = %v", plan.Args)
	}
	// Профиль первого поколения — отказ (не подменяем zapret1 на zapret2).
	if _, err := a.PrepareLaunch(context.Background(), service.LaunchRequest{
		Mode: service.ModeManaged, ProfileID: "legacy", WorkDir: t.TempDir(),
	}); err == nil {
		t.Error("профиль engine_gen=1 должен отклоняться")
	}
	// Неизвестный профиль — отказ.
	if _, err := a.PrepareLaunch(context.Background(), service.LaunchRequest{
		Mode: service.ModeManaged, ProfileID: "ghost", WorkDir: t.TempDir(),
	}); err == nil {
		t.Error("неизвестный профиль должен отклоняться")
	}
}

func TestPEMachine(t *testing.T) {
	dir := t.TempDir()
	cases := []struct {
		machine uint16
		name    string
	}{
		{peMachineAmd64, "x64"},
		{peMachineI386, "x86"},
		{peMachineArm64, "ARM64"},
	}
	for _, c := range cases {
		p := filepath.Join(dir, c.name+".exe")
		if err := os.WriteFile(p, synthPE(t, c.machine), 0600); err != nil {
			t.Fatal(err)
		}
		m, err := peMachine(p)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if m != c.machine || peMachineName(m) != c.name {
			t.Errorf("%s: machine=0x%04x name=%q", c.name, m, peMachineName(m))
		}
	}
	// Не-PE файл — ошибка.
	p := filepath.Join(dir, "bad.exe")
	if err := os.WriteFile(p, []byte("not a pe file at all"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := peMachine(p); err == nil {
		t.Error("не-PE файл должен отклоняться")
	}
}

func TestWinws2MachineOK(t *testing.T) {
	if !winws2MachineOK(peMachineAmd64, "amd64") {
		t.Error("x64-сборка на amd64 должна подходить")
	}
	if !winws2MachineOK(peMachineAmd64, "arm64") {
		t.Error("x64-сборка на ARM64 нужна (Cygwin не поддерживает ARM)")
	}
	if winws2MachineOK(peMachineI386, "amd64") {
		t.Error("x86-сборка на amd64 не подходит")
	}
	if !winws2MachineOK(peMachineI386, "386") {
		t.Error("x86-сборка на 386 подходит")
	}
}

func mustMkdir(t *testing.T, p string) {
	t.Helper()
	if err := os.MkdirAll(p, 0700); err != nil {
		t.Fatal(err)
	}
}

func mustWrite(t *testing.T, p, content string) {
	t.Helper()
	if err := os.WriteFile(p, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
}
