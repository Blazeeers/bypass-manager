// Package component starts only known, pinned components. The daemon passes
// configuration on stdin. The elevated bridge never reads node files.
package component

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"time"
)

// Official release binaries, amd64. Verify the archive separately on install.
var digests = map[string]string{
	"xray":         "e87bce586acdb9136aa5b1f1d9c8db9f1ea1d145b6d86368c7f6f662f9f6a66d",
	"xray.exe":     "1ca7a2cf61ba2c5d20b21a80d405b57933939751081cb289f07bd8ddf7cc3185",
	"sing-box":     "82b7f19e7e5b381d317d4396c1e5d7849ac123ba2719ca4feb9cf1a627befc0f",
	"sing-box.exe": "3b05bed4dcbfcaf2cea3de786486d8bcc0354582b104a31db67c3a7c27ff9b2c",
}

// Official Linux arm64 binaries from the same releases as amd64.
var linuxARM64Digests = map[string]string{
	"xray":     "c2d1e66a130556d32089adcf38202fcb6f9027e41fb456cc2cda9a5fabdc093a",
	"sing-box": "6c197cce43fd8c7aeeb409576d5a507a1a943b17ef586abac07ba321237e4dec",
}

// Pinned engine versions (docs/EXTERNAL.md), keyed like digests.
var versions = map[string]string{
	"xray":         "26.11.9",
	"xray.exe":     "26.11.9",
	"sing-box":     "1.14.9",
	"sing-box.exe": "1.14.9",
}

// EngineVersion returns the pinned engine version for engine/goos ("" if unknown).
func EngineVersion(engine, goos string) string {
	file := engine
	if goos == "windows" {
		file += ".exe"
	}
	return versions[file]
}

type Child struct {
	stopMu sync.Mutex
	cmd    *exec.Cmd
	Done   chan struct{}
}

func Start(dir, engine string, config any) (*Child, error) {
	return startForArch(runtime.GOARCH, runtime.GOOS, dir, engine, config)
}

// startForArch — внутренний запуск с явными goarch/goos (для детерминированных
// тестов архитектуры и хеша на любом хосте). startBound остаётся платформенным.
func startForArch(goarch, goos, dir, engine string, config any) (*Child, error) {
	return startBoundForArch(goarch, goos, dir, engine, config, startBound)
}

func startBoundForArch(goarch, goos, dir, engine string, config any, launch func(*exec.Cmd) (func(), error)) (*Child, error) {
	pins := digests
	if goarch == "arm64" && goos == "linux" {
		pins = linuxARM64Digests
	} else if goarch != "amd64" {
		return nil, errors.New("unsupported component or directory")
	}
	if !filepath.IsAbs(dir) || (engine != "xray" && engine != "sing-box") {
		return nil, errors.New("unsupported component or directory")
	}
	file := engine
	if goos == "windows" {
		file += ".exe"
	}
	path := filepath.Join(dir, file)
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s missing or not a regular file", file)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return nil, err
	}
	if fmt.Sprintf("%x", h.Sum(nil)) != pins[file] {
		return nil, fmt.Errorf("%s: SHA-256 mismatch", file)
	}
	payload, err := json.Marshal(config)
	if err != nil {
		return nil, err
	}
	input := "stdin"
	if engine == "xray" {
		input = "stdin:"
	}
	cmd := exec.Command(path, "run", "-c", input)
	cmd.Dir = dir
	// Never inherit proxy, optional config, or plugin settings from the parent.
	cmd.Env = []string{}
	if goos == "windows" {
		for _, k := range []string{"SystemRoot", "WINDIR", "TEMP", "TMP"} {
			cmd.Env = append(cmd.Env, k+"="+os.Getenv(k))
		}
	}
	pipe, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	defer pipe.Close()
	release, err := launch(cmd)
	if err != nil {
		return nil, err
	}
	c := &Child{cmd: cmd, Done: make(chan struct{})}
	go func() { _ = cmd.Wait(); release(); close(c.Done) }()
	if _, err := pipe.Write(payload); err != nil {
		_ = c.Stop()
		return nil, errors.New("component configuration rejected")
	}
	return c, nil
}

func (c *Child) PID() int { return c.cmd.Process.Pid }
func (c *Child) Alive() bool {
	select {
	case <-c.Done:
		return false
	default:
		return true
	}
}
func (c *Child) Stop() error {
	// The session owner and watcher may race to terminate the same child.
	// Serialize Kill + Wait, retaining the ability to retry a failed stop.
	c.stopMu.Lock()
	defer c.stopMu.Unlock()
	if !c.Alive() {
		return nil
	}
	if err := c.cmd.Process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
		// Windows may report access denied during asynchronous exit.
		// Only the Wait completion below proves that the child is gone.
		select {
		case <-c.Done:
			return nil
		case <-time.After(3 * time.Second):
			return err
		}
	}
	select {
	case <-c.Done:
		return nil
	case <-time.After(3 * time.Second):
		return errors.New("component exit not confirmed")
	}
}
