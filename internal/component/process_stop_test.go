package component

import (
	"os"
	"os/exec"
	"testing"
	"time"
)

func TestConcurrentChildStop(t *testing.T) {
	if os.Getenv("BM_CHILD_STOP_TEST") == "1" {
		time.Sleep(15 * time.Second)
		return
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestConcurrentChildStop$")
	cmd.Env = append(os.Environ(), "BM_CHILD_STOP_TEST=1")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	c := &Child{cmd: cmd, Done: make(chan struct{})}
	go func() { _ = cmd.Wait(); close(c.Done) }()
	errs := make(chan error, 8)
	for range cap(errs) {
		go func() { errs <- c.Stop() }()
	}
	for range cap(errs) {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	if c.Alive() {
		t.Fatal("child still alive")
	}
}
