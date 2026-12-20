package main

import (
	"context"
	"testing"

	"github.com/Blazeeers/bypass-manager/internal/service"
)

type fakeZapretSrc struct {
	det   service.Detection
	ready service.Readiness
}

func (f fakeZapretSrc) Detect(ctx context.Context) service.Detection    { return f.det }
func (f fakeZapretSrc) Readiness(ctx context.Context) service.Readiness { return f.ready }

func TestZapretWireStatus(t *testing.T) {
	tests := []struct {
		name string
		src  fakeZapretSrc
		want string
		core string
	}{
		{"external + ready", fakeZapretSrc{
			det:   service.Detection{Mode: service.ModeExternal, Owner: "winws"},
			ready: service.Readiness{State: service.ReadinessReady},
		}, "running", "winws"},
		{"external + degraded", fakeZapretSrc{
			det:   service.Detection{Mode: service.ModeManaged, Owner: "bypass-manager"},
			ready: service.Readiness{State: service.ReadinessDegraded},
		}, "warn", "bypass-manager"},
		{"external + blocked", fakeZapretSrc{
			det:   service.Detection{Mode: service.ModeExternal},
			ready: service.Readiness{State: service.ReadinessBlocked},
		}, "bad", ""},
		{"absent", fakeZapretSrc{
			det: service.Detection{Mode: service.ModeAbsent},
		}, "off", ""},
		{"unknown", fakeZapretSrc{
			det: service.Detection{Mode: service.ModeUnknown},
		}, "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := &zapretWire{src: tt.src}
			st := w.Status(context.Background())
			if st.Observed != tt.want || st.Core != tt.core {
				t.Errorf("Status = %+v, хотим Observed=%q Core=%q", st, tt.want, tt.core)
			}
		})
	}
}

func TestZapretWireLifecycleRefused(t *testing.T) {
	w := &zapretWire{src: fakeZapretSrc{}}
	ctx := context.Background()
	if err := w.Start(ctx); err == nil {
		t.Error("Start без отказа")
	}
	if err := w.Stop(ctx); err == nil {
		t.Error("Stop без отказа")
	}
	if err := w.Restart(ctx); err == nil {
		t.Error("Restart без отказа")
	}
	if _, err := w.Strategies(ctx); err == nil {
		t.Error("Strategies без отказа")
	}
	if err := w.SetStrategy(ctx, "x"); err == nil {
		t.Error("SetStrategy без отказа")
	}
	if _, err := w.LaunchTrial(ctx, "x"); err == nil {
		t.Error("LaunchTrial без отказа")
	}
}
