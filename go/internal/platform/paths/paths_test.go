package paths

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestFromXDG_Default(t *testing.T) {
	env := map[string]string{"HOME": "/home/u"}
	p := FromXDG("app", "", env)
	if p.DataDir != filepath.Join("/home/u", ".config", "app") {
		t.Errorf("data = %s", p.DataDir)
	}
	if p.StateDir != filepath.Join("/home/u", ".local", "state", "app") {
		t.Errorf("state = %s", p.StateDir)
	}
	if p.CacheDir != filepath.Join("/home/u", ".cache", "app") {
		t.Errorf("cache = %s", p.CacheDir)
	}
	// Производные каталоги от data.
	if p.RuntimeDir != filepath.Join(p.DataDir, "runtime") {
		t.Errorf("runtime = %s", p.RuntimeDir)
	}
}

// Песочница через env-корень: все каталоги строго под root.
func TestFromXDG_Sandbox(t *testing.T) {
	env := map[string]string{"HOME": "/home/u", "OMAVPN_ROOT": "/sandbox"}
	p := FromXDG("app", "OMAVPN_ROOT", env)
	// Точные ожидания через filepath.Join (OS-зависимый разделитель).
	if p.DataDir != filepath.Join("/sandbox", ".config", "app") {
		t.Errorf("sandbox data = %s", p.DataDir)
	}
	if p.StateDir != filepath.Join("/sandbox", ".local", "state", "app") {
		t.Errorf("sandbox state = %s", p.StateDir)
	}
	if p.CacheDir != filepath.Join("/sandbox", ".cache", "app") {
		t.Errorf("sandbox cache = %s", p.CacheDir)
	}
	// HOME не используется в песочнице.
	if strings.Contains(p.DataDir, "home") {
		t.Errorf("песочница использует HOME: %s", p.DataDir)
	}
}

func TestFromXDG_XDGVars(t *testing.T) {
	env := map[string]string{
		"HOME": "/home/u", "XDG_CONFIG_HOME": "/cfg",
		"XDG_STATE_HOME": "/state", "XDG_CACHE_HOME": "/cache",
	}
	p := FromXDG("app", "", env)
	if p.DataDir != filepath.Join("/cfg", "app") {
		t.Errorf("data = %s", p.DataDir)
	}
	if p.StateDir != filepath.Join("/state", "app") {
		t.Errorf("state = %s", p.StateDir)
	}
	if p.CacheDir != filepath.Join("/cache", "app") {
		t.Errorf("cache = %s", p.CacheDir)
	}
}

func TestFromAppData(t *testing.T) {
	env := map[string]string{"APPDATA": "/roaming"}
	p := FromAppData("app", env)
	if p.DataDir != filepath.Join("/roaming", "app") {
		t.Errorf("data = %s", p.DataDir)
	}
	if p.StateDir != filepath.Join("/roaming", "app", "state") {
		t.Errorf("state = %s", p.StateDir)
	}
	if p.CacheDir != filepath.Join("/roaming", "app", "cache") {
		t.Errorf("cache = %s", p.CacheDir)
	}
}

func TestPortable(t *testing.T) {
	p := Portable("/exe/dir")
	if p.DataDir != filepath.Join("/exe/dir", "data") {
		t.Errorf("portable data = %s", p.DataDir)
	}
}

// Пустое окружение — предсказуемо (fallback на UserHomeDir), без паники.
func TestEmptyEnv(t *testing.T) {
	p := FromXDG("app", "", map[string]string{})
	if p.DataDir == "" {
		t.Error("пустое окружение дало пустой data")
	}
	pa := FromAppData("app", map[string]string{})
	if pa.DataDir == "" {
		t.Error("пустое окружение дало пустой appdata")
	}
}

// Разделение каталогов: data/state/cache/runtime/temp/locks/logs различимы.
func TestDirsSeparated(t *testing.T) {
	p := New("/base", "", "")
	dirs := []string{p.DataDir, p.StateDir, p.CacheDir, p.RuntimeDir, p.TempDir, p.LockDir, p.LogDir}
	seen := map[string]bool{}
	for _, d := range dirs {
		if seen[d] {
			t.Errorf("каталог %s не отделён", d)
		}
		seen[d] = true
	}
}
