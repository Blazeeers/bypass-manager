//go:build lab

package main

import (
	"context"
	"testing"

	"github.com/Blazeeers/bypass-manager/internal/component"
	"github.com/Blazeeers/bypass-manager/internal/daemon"
	"github.com/Blazeeers/bypass-manager/internal/domain/config"
)

// TestLaunchRunRetiresAdaptiveOnEarlyFailure — если пересборка (launchRun)
// падает до installAdaptive, свежая AdaptiveSession из фабрики должна быть
// Retire'нута (иначе остаётся armed/живой пул и циклы). После Retire
// Plan возвращает not_ready; до исправления сессия оставалась armed.
func TestLaunchRunRetiresAdaptiveOnEarlyFailure(t *testing.T) {
	a, cleanup, err := daemon.NewLabSession(daemon.LabOptions{
		Reachability: map[string]any{"mode": "profiles", "active_checks": "off", "persist": false},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cleanup)
	a.Ready()
	if _, _, reason := a.Plan("x.example:443", false); reason == "not_ready" {
		t.Fatal("подготовка: сессия не armed после Ready")
	}
	// Пустой outbound xray + непустой routing: engineConfigFromDir падает
	// с ошибкой разбора ДО installAdaptive.
	spec := &externalLaunchSpec{capture: "existing_proxy", node: component.Node{Engine: "xray"}, routing: &config.Input{}}
	if _, err := spec.launchRun(context.Background(), a); err == nil {
		t.Fatal("ожидалась ошибка launchRun до installAdaptive")
	}
	if _, _, reason := a.Plan("x.example:443", false); reason != "not_ready" {
		t.Fatalf("AdaptiveSession не Retire'нута после ранней ошибки launchRun: reason=%q", reason)
	}
}
