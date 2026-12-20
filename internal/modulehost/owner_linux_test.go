package modulehost

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// A file lock is released on process death, even before init reaps a zombie.
func TestOwnerDeath(t *testing.T) {
	switch os.Getenv("BM_OWNER_TEST") {
	case "child":
		f, err := os.Create("alive")
		if err != nil || syscall.Flock(int(f.Fd()), syscall.LOCK_EX) != nil {
			t.Fatal("child lock")
		}
		defer f.Close()
		if err = os.WriteFile("ready", nil, 0600); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Minute)
		return
	case "owner":
		_, err := Launch(context.Background(), Spec{Binary: os.Args[0], Args: []string{"-test.run=^TestOwnerDeath$"}, Dir: os.Getenv("BM_TEST_DIR"), Env: []string{"BM_OWNER_TEST=child"}})
		if err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Minute)
		return
	}
	dir := t.TempDir()
	cmd := exec.Command(os.Args[0], "-test.run=^TestOwnerDeath$")
	cmd.Env = append(os.Environ(), "BM_OWNER_TEST=owner", "BM_TEST_DIR="+dir)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if cmd.ProcessState == nil {
			cmd.Process.Kill()
			cmd.Wait()
		}
	}()
	until := time.Now().Add(10 * time.Second)
	for {
		if _, err := os.Stat(filepath.Join(dir, "ready")); err == nil {
			break
		}
		if time.Now().After(until) {
			t.Fatal("child startup timeout")
		}
		time.Sleep(10 * time.Millisecond)
	}
	f, err := os.Open(filepath.Join(dir, "alive"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	lock := func() error { return syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) }
	if lock() != syscall.EWOULDBLOCK {
		t.Fatal("missing child lock")
	}
	if err = cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	until = time.Now().Add(5 * time.Second)
	for lock() != nil {
		if time.Now().After(until) {
			t.Fatal("child survived owner")
		}
		time.Sleep(10 * time.Millisecond)
	}
}
