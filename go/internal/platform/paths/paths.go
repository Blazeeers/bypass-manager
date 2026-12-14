// Package paths — платформенный резолвер путей (карточка F01): каталоги
// данных, состояния, кэша, runtime, temp, блокировок и логов.
//
// Перенос AppPaths (platforms/common.py): XDG-конвенция Linux (с песочницей
// через env-корень), Windows %APPDATA%, portable (bin/data рядом с exe).
// Каталоги не создаются — создание дело Fs при первом использовании.
// Окружение инъектируется (тесты без реального профиля/FS).
package paths

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// Paths — каталоги приложения.
type Paths struct {
	DataDir    string
	StateDir   string
	CacheDir   string
	RuntimeDir string // endpoint.json, блокировки (runtime)
	TempDir    string
	LockDir    string
	LogDir     string
}

// New строит Paths из явных каталогов; state/cache/runtime/temp/locks/logs —
// производные от data (переопределяются пустыми строками только state/cache).
func New(dataDir, stateDir, cacheDir string) Paths {
	if stateDir == "" {
		stateDir = filepath.Join(dataDir, "state")
	}
	if cacheDir == "" {
		cacheDir = filepath.Join(dataDir, "cache")
	}
	return Paths{
		DataDir: dataDir, StateDir: stateDir, CacheDir: cacheDir,
		RuntimeDir: filepath.Join(dataDir, "runtime"),
		TempDir:    filepath.Join(dataDir, "tmp"),
		LockDir:    filepath.Join(dataDir, "locks"),
		LogDir:     filepath.Join(dataDir, "logs"),
	}
}

func expandUser(v string) string {
	if v == "~" || strings.HasPrefix(v, "~/") || strings.HasPrefix(v, `~\`) {
		home, err := os.UserHomeDir()
		if err == nil {
			v = filepath.Join(home, strings.TrimPrefix(strings.TrimPrefix(v, "~"), string(filepath.Separator)))
		}
	}
	return v
}

func homeDir(environ map[string]string) string {
	if v := strings.TrimSpace(environ["HOME"]); v != "" {
		return expandUser(v)
	}
	if h, err := os.UserHomeDir(); err == nil {
		return h
	}
	return ""
}

func xdgVar(environ map[string]string, name, defaultBase, appName string) string {
	if v := strings.TrimSpace(environ[name]); v != "" {
		return filepath.Join(expandUser(v), appName)
	}
	return filepath.Join(defaultBase, appName)
}

// FromXDG — XDG-конвенция Linux. rootEnv задан и установлен — все каталоги
// строго под песочницей (иначе тест с XDG-* мог бы записать в рабочий конфиг).
func FromXDG(appName, rootEnv string, environ map[string]string) Paths {
	if rootEnv != "" {
		if rootValue := strings.TrimSpace(environ[rootEnv]); rootValue != "" {
			root := expandUser(rootValue)
			return New(
				filepath.Join(root, ".config", appName),
				filepath.Join(root, ".local", "state", appName),
				filepath.Join(root, ".cache", appName),
			)
		}
	}
	home := homeDir(environ)
	return New(
		xdgVar(environ, "XDG_CONFIG_HOME", filepath.Join(home, ".config"), appName),
		xdgVar(environ, "XDG_STATE_HOME", filepath.Join(home, ".local", "state"), appName),
		xdgVar(environ, "XDG_CACHE_HOME", filepath.Join(home, ".cache"), appName),
	)
}

// FromAppData — Windows-конвенция: %APPDATA%/<app> (state/cache — внутри).
func FromAppData(appName string, environ map[string]string) Paths {
	var base string
	if appdata := strings.TrimSpace(environ["APPDATA"]); appdata != "" {
		base = appdata
	} else {
		base = filepath.Join(homeDir(environ), "AppData", "Roaming")
	}
	root := filepath.Join(base, appName)
	return New(root, filepath.Join(root, "state"), filepath.Join(root, "cache"))
}

// Portable — bin/data рядом с исполняемым файлом (tray portable).
func Portable(exeDir string) Paths {
	return New(filepath.Join(exeDir, "data"), "", "")
}

// PlatformDefault — конвенция по умолчанию для текущей ОС (XDG на Linux,
// %APPDATA% на Windows, portable иначе).
func PlatformDefault(appName, exeDir string, environ map[string]string) Paths {
	switch runtime.GOOS {
	case "linux":
		return FromXDG(appName, "", environ)
	case "windows":
		return FromAppData(appName, environ)
	default:
		return Portable(exeDir)
	}
}
