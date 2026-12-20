package daemon

// M01: снимок свежести пути в core.health. Читатель проверяет свежесть
// независимо от живости наблюдателя: устаревшее измерение не подтверждает
// путь до нового результата; подтверждённый отказ остаётся отказом.

import (
	"context"
	"testing"
	"time"
)

type freshFakeExecutor struct{ st ExecutorStatus }

func (f freshFakeExecutor) Start(context.Context, ExecutorCandidate) (ExecutorStatus, error) {
	return f.st, nil
}
func (f freshFakeExecutor) Stop(context.Context) (ExecutorStatus, error) { return f.st, nil }
func (f freshFakeExecutor) Status() ExecutorStatus                       { return f.st }

func TestExecutorHealthPathFreshness(t *testing.T) {
	now := time.Now()
	cases := []struct {
		name      string
		st        ExecutorStatus
		session   bool
		wantPath  string
		wantStale bool
	}{
		{
			name:      "свежий верифицированный путь",
			st:        ExecutorStatus{Running: true, Path: "verified", PathMeasuredAt: now.Add(-time.Second)},
			session:   true,
			wantPath:  "verified",
			wantStale: false,
		},
		{
			name:      "устаревший верифицированный путь — unknown до нового результата",
			st:        ExecutorStatus{Running: true, Path: "verified", PathMeasuredAt: now.Add(-2 * pathFreshnessWindow)},
			session:   true,
			wantPath:  "unknown",
			wantStale: true,
		},
		{
			name:      "подтверждённый отказ остаётся отказом при устаревании",
			st:        ExecutorStatus{Running: true, Path: "unavailable", PathMeasuredAt: now.Add(-2 * pathFreshnessWindow)},
			session:   true,
			wantPath:  "unavailable",
			wantStale: true,
		},
		{
			name:      "измерения не было — путь не подтверждён",
			st:        ExecutorStatus{Running: true, Path: "verified"},
			session:   true,
			wantPath:  "unknown",
			wantStale: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out := executorHealth(freshFakeExecutor{st: tc.st}, tc.session)
			if out["path"] != tc.wantPath {
				t.Errorf("path = %v, хотим %q", out["path"], tc.wantPath)
			}
			if out["path_stale"] != tc.wantStale {
				t.Errorf("path_stale = %v, хотим %v", out["path_stale"], tc.wantStale)
			}
			if tc.wantStale && out["ready"] != (tc.st.Running && tc.session && tc.st.Path != "unavailable") {
				t.Errorf("ready = %v — семантика готовности не должна меняться свежестью", out["ready"])
			}
		})
	}
}

// M01: readiness.http_path в health требует подтверждённый и свежий путь.
func TestExecutorHealthStaleNotHttpPath(t *testing.T) {
	st := ExecutorStatus{Running: true, Path: "verified", PathMeasuredAt: time.Now().Add(-time.Hour)}
	out := executorHealth(freshFakeExecutor{st: st}, true)
	if out["path"] == "verified" {
		t.Error("устаревший verified не должен подтверждать путь")
	}
}
func TestExecutorHealthFuture(t *testing.T) {
	ex := freshFakeExecutor{st: ExecutorStatus{Running: true, Path: "verified", PathMeasuredAt: time.Now().Add(time.Hour), ProbeCycles: 2, LastCycle: time.Second}}
	h := executorHealth(ex, true)
	if h["path"] != "unknown" || h["probe_cycles"] != 2 || h["last_cycle_ms"] != int64(1000) {
		t.Fatal(h)
	}
}
