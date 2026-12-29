package daemon

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
)

type captureRecorder struct {
	mu   sync.Mutex
	cand ExecutorCandidate
}

func (f *captureRecorder) Start(ctx context.Context, cand ExecutorCandidate) (ExecutorStatus, error) {
	f.mu.Lock()
	f.cand = cand
	f.mu.Unlock()
	return ExecutorStatus{Running: true, Generation: cand.Generation, ListenAddr: "127.0.0.1:9"}, nil
}
func (f *captureRecorder) Stop(context.Context) (ExecutorStatus, error) { return ExecutorStatus{}, nil }
func (f *captureRecorder) Status() ExecutorStatus                       { return ExecutorStatus{} }

func TestReviewSplit(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	_, e := patchSettings(t, s, "split", 0, map[string]any{
		"capture_mode": "tun_split",
		"automation":   map[string]any{"preset": "automatic"},
	})
	if e != nil {
		t.Fatal(e)
	}
	st, err := s.store.Load()
	if err != nil {
		t.Fatal(err)
	}
	in, err := s.buildRoutingInput(st, initialRouting(st))
	if err != nil {
		t.Fatal(err)
	}
	if !in.TunSplit || in.TunEnabled || !in.AdaptiveAll {
		t.Fatalf("split=%v full=%v adaptive=%v", in.TunSplit, in.TunEnabled, in.AdaptiveAll)
	}
	if in.CaptureMode() != "tun_split" || in.FullTunnel() {
		t.Fatalf("capture=%q full=%v", in.CaptureMode(), in.FullTunnel())
	}
	a := s.newAdaptive(st, "A", in)
	if a == nil {
		t.Fatal("tun_split accepted but adaptive session is nil")
	}
	t.Cleanup(a.Retire)
}

// T2: the executor candidate carries split plus a live policy entry; the
// strict full tunnel keeps its own mode and never gets an adaptive session.
func TestReviewSplitCandidateAndFullStrict(t *testing.T) {
	for _, tc := range []struct {
		mode, want string
		full       bool
		adaptive   bool
	}{
		{"tun_split", "tun_split", false, true},
		{"tun_full", "tun_full", true, false},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			s, _ := startDaemonWithFakeWorker(t)
			ex := &captureRecorder{}
			s.SetSessionExecutor(ex)
			rev := seedEndpointProfile(t, s)
			_, e := patchSettings(t, s, "cap-"+tc.mode, rev, map[string]any{
				// seedEndpointProfile sets mode=all, which also selects full routing.
				// Exercise capture independently under split routing.
				"routing_mode": "blocked",
				"capture_mode": tc.mode,
				"automation":   map[string]any{"preset": "automatic"},
			})
			if e != nil {
				t.Fatal(e)
			}
			st, _ := s.store.Load()
			rev = st.Revision
			if _, e := s.dispatch("connection.start", map[string]any{
				"operation_id": "cap-start-" + tc.mode, "expected_config_rev": json.Number(fmtRev(rev)),
			}); e != nil {
				t.Fatalf("start: %v", e)
			}
			ex.mu.Lock()
			cand := ex.cand
			ex.mu.Unlock()
			if cand.CaptureMode != tc.want || cand.FullTunnel != tc.full {
				t.Fatalf("mode=%q full=%v, want %q full=%v", cand.CaptureMode, cand.FullTunnel, tc.want, tc.full)
			}
			if cand.Routing == nil || cand.Routing.TunSplit != (tc.mode == "tun_split") {
				t.Fatalf("routing split flag: %+v", cand.Routing)
			}
			if (cand.Adaptive != nil) != tc.adaptive {
				t.Fatalf("adaptive=%v, want %v", cand.Adaptive != nil, tc.adaptive)
			}
			if cand.Adaptive != nil {
				t.Cleanup(cand.Adaptive.Retire)
			}
		})
	}
}

// Contradictory explicit capture settings must be rejected, not silently
// resolved in favour of one flag.
func TestReviewCaptureModeConflict(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	_, e := patchSettings(t, s, "conflict", 0, map[string]any{
		"tun_enabled":  true,
		"capture_mode": "existing_proxy",
	})
	if e == nil {
		t.Fatal("expected conflicting capture modes to be rejected")
	}
	st, _ := s.store.Load()
	if got := st.Data["capture_mode"]; got != nil {
		t.Fatalf("conflicting patch was stored: %v", got)
	}
}
