package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"time"

	mod "github.com/Blazeeers/bypass-manager/contracts/modules/v1"
	"github.com/Blazeeers/bypass-manager/internal/modulehost"
	"github.com/Blazeeers/bypass-manager/internal/modulelimits"
	"github.com/Blazeeers/bypass-manager/internal/modulestore"
)

// Only the owner retains a process handle. Never send a signal to a PID
// supplied by a file. The random generation isolates concurrent stop requests.
func ownModule(dir, id, duration string, ready io.Writer, budget ...modulelimits.Limits) int {
	var limits modulelimits.Limits
	if len(budget) > 0 {
		limits = budget[0]
	}
	timeout, err := time.ParseDuration(duration)
	if err != nil || timeout < 0 || !mod.ValidName(id) || !filepath.IsAbs(dir) {
		return exitArgs
	}
	store := modulestore.New(dir)
	release, err := store.Lease(id)
	if err != nil {
		return exitRefused
	}
	defer release()
	path, err := store.Runnable(id)
	if err != nil {
		return exitRefused
	}
	var key [24]byte
	if _, err = rand.Read(key[:]); err != nil {
		return exitRefused
	}
	token := hex.EncodeToString(key[:])
	marker := filepath.Join(dir, id+".pid")
	stop := marker + "." + token + ".stop"
	// Only a generation marker from a dead lease holder can be reclaimed.
	if old, err := os.ReadFile(marker); err == nil {
		if _, err := hex.DecodeString(string(old)); err != nil || len(old) != 48 {
			return exitRefused
		}
		if os.Remove(marker) != nil {
			return exitRefused
		}
		_ = os.Remove(marker + "." + string(old) + ".stop")
	}
	f, err := os.CreateTemp(dir, ".owner-")
	if err != nil {
		return exitRefused
	}
	defer os.Remove(f.Name())
	_, err = f.WriteString(token)
	if f.Close() != nil || err != nil || os.Link(f.Name(), marker) != nil {
		return exitRefused
	}
	defer func() {
		if data, err := os.ReadFile(marker); err == nil && string(data) == token {
			_ = os.Remove(marker)
		}
	}()
	defer os.Remove(stop)
	p, err := modulehost.Launch(context.Background(), modulehost.Spec{Limits: limits, Binary: path, Dir: filepath.Dir(path)})
	if err != nil {
		return exitRefused
	}
	defer p.Stop()
	if _, err = fmt.Fprintln(ready, p.PID()); err != nil {
		return exitRefused
	}
	var deadline <-chan time.Time
	if timeout > 0 {
		timer := time.NewTimer(timeout)
		defer timer.Stop()
		deadline = timer.C
	}
	tick := time.NewTicker(250 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-p.Done():
			if p.Wait() != nil {
				return exitRefused
			}
			return exitOK
		case <-deadline:
			return exitRefused
		case <-tick.C:
			if _, err := os.Lstat(stop); err == nil {
				return exitOK
			}
			if b, err := os.ReadFile(marker); err != nil || string(b) != token {
				return exitRefused
			}
		}
	}
}

func background(dir, id string, timeout time.Duration, out, errs io.Writer, limits modulelimits.Limits) int {
	exe, err := os.Executable()
	if err != nil {
		return exitRefused
	}
	root, err := filepath.Abs(dir)
	if err != nil {
		return exitRefused
	}
	b, _ := json.Marshal(limits)
	cmd := exec.Command(exe, "module-owner", root, id, timeout.String(), string(b))
	r, err := cmd.StdoutPipe()
	if err != nil {
		return exitRefused
	}
	defer r.Close()
	if cmd.Start() != nil {
		return exitRefused
	}
	var pid int
	if _, err = fmt.Fscanln(bufio.NewReader(r), &pid); err != nil || pid <= 0 {
		_ = cmd.Wait()
		fmt.Fprintln(errs, "не удалось запустить модуль, проверьте запись владельца")
		return exitRefused
	}
	go cmd.Wait()
	fmt.Fprintf(out, "run %s: фон (PID %d)\n", id, pid)
	return exitOK
}
func stopOwned(dir, id string, out, errs io.Writer) int {
	if !mod.ValidName(id) || !filepath.IsLocal(id) {
		return exitArgs
	}
	marker := filepath.Join(dir, id+".pid")
	b, err := os.ReadFile(marker)
	if err != nil {
		return exitRefused
	}
	token := string(b)
	if _, err = hex.DecodeString(token); (len(token) != 32 && len(token) != 48) || err != nil {
		if len(token) > 0 && len(token) != 32 {
			if _, parseErr := strconv.Atoi(token); parseErr != nil {
				_ = os.Remove(marker)
			}
		}
		fmt.Fprintln(errs, "нет подтверждения владельца, сигнал не отправлен")
		return exitRefused
	}
	stop := marker + "." + token + ".stop"
	f, err := os.OpenFile(stop, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err == nil {
		f.Close()
	} else if !os.IsExist(err) {
		return exitRefused
	}
	for i := 0; i < 60; i++ {
		time.Sleep(50 * time.Millisecond)
		v, err := os.ReadFile(marker)
		if os.IsNotExist(err) || err == nil && string(v) != token {
			fmt.Fprintf(out, "%s остановлен\n", id)
			return exitOK
		}
	}
	fmt.Fprintln(errs, "остановка не подтверждена")
	return exitIndet
}
