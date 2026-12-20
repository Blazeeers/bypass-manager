package main

import (
	"context"
	"errors"
	"path/filepath"

	"github.com/Blazeeers/bypass-manager/internal/daemon"
	"github.com/Blazeeers/bypass-manager/internal/modulestore"
	"github.com/Blazeeers/bypass-manager/internal/service"
	"github.com/Blazeeers/bypass-manager/internal/service/zapret2"
)

// errZapretLifecycle — жизненный цикл zapret принадлежит модульному рантайму
// (modules.runtime.*); адаптер сервиса его не дублирует (P1.2.1).
var errZapretLifecycle = errors.New("zapret: жизненный цикл через modules.runtime.*")

// zapretSource — минимальный источник состояния zapret (*zapret2.Adapter).
type zapretSource interface {
	Detect(ctx context.Context) service.Detection
	Readiness(ctx context.Context) service.Readiness
}

// zapretWire — DPIController-адаптер поверх сервисного адаптера zapret2
// (P1.2.1): Status из Detect+Readiness; стратегии/trial — P1.2.3.
type zapretWire struct {
	src zapretSource
}

func newZapretWire(dataDir string) *zapretWire {
	return &zapretWire{src: zapret2.New(modulestore.New(filepath.Join(dataDir, "modules")))}
}

func (w *zapretWire) Status(ctx context.Context) daemon.DPIState {
	st := daemon.DPIState{}
	d := w.src.Detect(ctx)
	switch d.Mode {
	case service.ModeExternal, service.ModeManaged:
		st.Observed = "running"
		st.Core = d.Owner
		switch w.src.Readiness(ctx).State {
		case service.ReadinessDegraded:
			st.Observed = "warn"
		case service.ReadinessBlocked, service.ReadinessUnavailable:
			st.Observed = "bad"
		case service.ReadinessUnknown:
			st.Observed = ""
		}
	case service.ModeAbsent:
		st.Observed = "off"
	}
	return st
}

func (w *zapretWire) Start(ctx context.Context) error   { return errZapretLifecycle }
func (w *zapretWire) Stop(ctx context.Context) error    { return errZapretLifecycle }
func (w *zapretWire) Restart(ctx context.Context) error { return errZapretLifecycle }

func (w *zapretWire) Strategies(ctx context.Context) ([]string, error) {
	return nil, errZapretLifecycle
}

func (w *zapretWire) SetStrategy(ctx context.Context, name string) error {
	return errZapretLifecycle
}

func (w *zapretWire) LaunchTrial(ctx context.Context, name string) (func(), error) {
	return nil, errZapretLifecycle
}
