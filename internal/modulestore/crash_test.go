package modulestore

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestModuleSwitchCrash(t *testing.T) {
	if phase := os.Getenv("BM_TEST_SLOT_PHASE"); phase != "" {
		s := New(os.Getenv("BM_TEST_SLOT_ROOT"))
		s.switchHook = func(stage string) {
			if stage == phase {
				os.Exit(42)
			}
		}
		_, err := s.Put(os.Getenv("BM_TEST_SLOT_KIT"), "diag", true, "update")
		t.Fatalf("barrier not reached: %v", err)
	}
	for _, phase := range []string{"before", "after"} {
		t.Run(phase, func(t *testing.T) {
			dir, a, b := t.TempDir(), t.TempDir(), t.TempDir()
			makePackage(t, a, "diag")
			makePackage(t, b, "diag")
			path := filepath.Join(b, "manifest.json")
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if err = os.WriteFile(path, []byte(strings.Replace(string(raw), "1.0.0", "2.0.0", 1)), 0600); err != nil {
				t.Fatal(err)
			}
			s := New(dir)
			if _, err = s.Install(a); err != nil {
				t.Fatal(err)
			}
			if err = s.Disable("diag"); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestModuleSwitchCrash$")
			cmd.Env = append(os.Environ(), "BM_TEST_SLOT_ROOT="+dir, "BM_TEST_SLOT_KIT="+b, "BM_TEST_SLOT_PHASE="+phase)
			if output, err := cmd.CombinedOutput(); err == nil || cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != 42 {
				t.Fatalf("child: %v %s", err, output)
			}
			s = New(dir)
			e, err := s.Get("diag")
			if err != nil || e.State != StateDisabled {
				t.Fatal(e, err)
			}
			if phase == "after" {
				if e.Manifest.Version != "2.0.0" {
					t.Fatal(e)
				}
				e, err = s.RestorePrevious("diag", "update")
			}
			if err != nil || e.Manifest.Version != "1.0.0" || e.State != StateDisabled {
				t.Fatal(e, err)
			}
			if err = s.Enable("diag"); err != nil {
				t.Fatal(err)
			}
			if _, err = s.Runnable("diag"); err != nil {
				t.Fatal(err)
			}
		})
	}
}
