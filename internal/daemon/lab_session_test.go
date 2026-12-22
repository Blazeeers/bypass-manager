//go:build lab

package daemon

import (
	"os"
	"testing"

	"github.com/Blazeeers/bypass-manager/internal/domain/automation"
)

func TestLabSessionCountersAndCleanup(t *testing.T) {
	auto := automation.Defaults()
	auto.DefaultPath = automation.PathProxy
	auto, err := auto.ApplyPatch(map[string]any{"overrides": map[string]any{
		"unknown_destinations": automation.UnknownDefaultPath,
		"ask_before_switch":    false,
	}})
	if err != nil {
		t.Fatal(err)
	}
	a, cleanup, err := NewLabSession(LabOptions{
		Automation:   auto,
		Reachability: map[string]any{"mode": "profiles", "active_checks": "off", "persist": false},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cleanup)
	dir := a.owner.dataDir
	if c := a.LabCounters(); c.QualityRequests != 0 || c.Attempts != 0 || c.ScheduledProbes != 0 {
		t.Fatalf("до Ready счётчики не нулевые: %+v", c)
	}
	a.ConfigureExitsWithUDP([]AlternateExit{{ID: "B", Alias: "receiver-b", Tag: "alt-b", Protocols: []string{"tcp", "udp"}}}, nil, nil)
	a.Ready()
	if p, allowed, reason := a.PlanFlow(1, "127.0.0.1:1", false); p != "proxy" || len(allowed) != 1 || allowed[0] != "proxy" || reason != "default_path" {
		t.Fatalf("PlanFlow: primary=%q allowed=%v reason=%q", p, allowed, reason)
	}
	cleanup()
	if c := a.LabCounters(); c.Attempts != 0 {
		t.Fatalf("в простое появились пробы: %+v", c)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("временный каталог сессии не удалён после cleanup: %q (err=%v)", dir, err)
	}
	// Повторный cleanup (как из t.Cleanup) безопасен и идемпотентен.
	cleanup()
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("каталог появился после повторного cleanup: %q (err=%v)", dir, err)
	}
}
