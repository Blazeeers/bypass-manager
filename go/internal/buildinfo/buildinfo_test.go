package buildinfo

import (
	"runtime"
	"strings"
	"testing"
)

func TestDefaults(t *testing.T) {
	if Version() != "dev" {
		t.Errorf("Version() = %q, хотим dev (сборка разработки)", Version())
	}
	if Commit() != "unknown" {
		t.Errorf("Commit() = %q, хотим unknown без ldflags", Commit())
	}
	if APIVersion() != "v1" {
		t.Errorf("APIVersion() = %q, хотим v1", APIVersion())
	}
}

func TestRuntimeFields(t *testing.T) {
	if GoVersion() != runtime.Version() {
		t.Errorf("GoVersion() = %q, хотим %q", GoVersion(), runtime.Version())
	}
	if OS() != runtime.GOOS {
		t.Errorf("OS() = %q, хотим %q", OS(), runtime.GOOS)
	}
	if Arch() != runtime.GOARCH {
		t.Errorf("Arch() = %q, хотим %q", Arch(), runtime.GOARCH)
	}
}

func TestStringContainsAllFields(t *testing.T) {
	s := String()
	for _, want := range []string{
		"bypass-manager", Version(), Commit(), APIVersion(), GoVersion(), OS(), Arch(),
	} {
		if !strings.Contains(s, want) {
			t.Errorf("String() = %q, хотим содержать %q", s, want)
		}
	}
}
