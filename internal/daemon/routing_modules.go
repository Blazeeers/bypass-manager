package daemon

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strconv"
	"sync"

	"github.com/Blazeeers/bypass-manager/internal/domain/routing"
	"github.com/Blazeeers/bypass-manager/internal/modulestore"
	"github.com/Blazeeers/bypass-manager/internal/service"
	"github.com/Blazeeers/bypass-manager/internal/service/tgwsproxy"
	"github.com/Blazeeers/bypass-manager/internal/service/zapret2"
)

// The module runtime owns the child, package lease, health check and secret pipe.
type managedService struct {
	s  *Server
	id string
	mu sync.Mutex
}

func (m *managedService) change(ctx context.Context, stop, start bool, profile string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if start && m.s.stopping() {
		return errors.New("daemon stopping")
	}
	params := map[string]any{"module_id": m.id, "profile_id": profile}
	if stop {
		if _, e := m.s.moduleRuntimeStop(params, "routing-stop", m.id); e != nil {
			return e
		}
	}
	if start {
		if _, e := m.s.moduleRuntimeStart(params, "routing-start", m.id); e != nil {
			return e
		}
	}
	return nil
}
func (m *managedService) Start(ctx context.Context) error   { return m.change(ctx, false, true, "") }
func (m *managedService) Stop(ctx context.Context) error    { return m.change(ctx, true, false, "") }
func (m *managedService) Restart(ctx context.Context) error { return m.change(ctx, true, true, "") }

type managedDPI struct {
	*managedService
	external DPIController
}

func (m *managedDPI) Status(ctx context.Context) DPIState {
	entry, err := m.s.moduleStore.Get(m.id)
	if err != nil {
		if m.external != nil {
			return m.external.Status(ctx)
		}
		return DPIState{Observed: "unavailable"}
	}
	if entry.State == modulestore.StateDisabled {
		return DPIState{Observed: "off_config"}
	}
	fields, _ := m.s.moduleRT.settings.Get(m.id)
	name, _ := fields["profile_id"].(string)
	state := DPIState{Observed: "stopped", Core: m.id, Strategy: name}
	rt := m.s.moduleRT
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if st := rt.states[m.id]; st != nil && st.proc != nil {
		select {
		case <-st.proc.Done():
			return state
		default:
		}
		if st.observed == ModRTDegraded {
			state.Observed = "warn"
		} else if st.observed == ModRTRunning {
			state.Observed = "running"
		}
	}
	return state
}
func (m *managedDPI) Strategies(ctx context.Context) ([]string, error) {
	ad := m.s.moduleRT.Adapter(m.id)
	var ids []string
	for _, profile := range ad.Profiles() {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if ad.ValidateProfile(ctx, profile.ID) == nil {
			ids = append(ids, profile.ID)
		}
	}
	return ids, nil
}
func (m *managedDPI) SetStrategy(ctx context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := m.s.moduleRT.Adapter(m.id).ValidateProfile(ctx, id); err != nil {
		return err
	}
	fields, rev := m.s.moduleRT.settings.Get(m.id)
	old, _ := fields["profile_id"].(string)
	if old == id {
		return nil
	}
	if _, e := m.s.updateModuleSettings(m.id, map[string]any{"profile_id": id}, rev); e != nil {
		return e
	}
	if m.s.moduleRT.moduleRunning(m.id) {
		result := m.s.moduleProfileSwitch(m.id, id, old, "routing-select")
		if result["restart"] != "ok" {
			return fmt.Errorf("strategy restart failed: %v", result["reason"])
		}
	}
	return nil
}
func (m *managedDPI) LaunchTrial(ctx context.Context, id string) (func(), error) {
	if err := m.s.moduleRT.Adapter(m.id).ValidateProfile(ctx, id); err != nil {
		return nil, err
	}
	if _, err := m.s.moduleStore.Get(m.id); err != nil {
		return nil, err
	}
	running := m.s.moduleRT.moduleRunning(m.id)
	restore := sync.OnceFunc(func() { _ = m.change(context.Background(), true, running && !m.s.stopping(), "") })
	if err := m.change(ctx, running, true, id); err != nil {
		restore()
		return nil, err
	}
	return restore, nil
}

type managedTG struct{ *managedService }

func (m *managedTG) Status(ctx context.Context) TgwsState {
	entry, err := m.s.moduleStore.Get(m.id)
	if err == nil && entry.State == modulestore.StateDisabled {
		return TgwsState{Observed: "off_config"}
	}
	rt := m.s.moduleRT
	ad, ok := rt.Adapter(m.id).(*tgwsproxy.Adapter)
	if !ok {
		return TgwsState{Observed: "unavailable"}
	}
	rt.mu.Lock()
	defer rt.mu.Unlock()
	st := rt.states[m.id]
	if st == nil || st.proc == nil {
		if err != nil {
			return TgwsState{Observed: "unavailable"}
		}
		return TgwsState{Observed: "stopped"}
	}
	select {
	case <-st.proc.Done():
		return TgwsState{Observed: "stopped"}
	default:
	}
	if ad.Readiness(ctx).State != service.ReadinessReady {
		return TgwsState{Observed: "degraded"}
	}
	host, port, _ := ad.HostPort()
	expected := m.s.tgSettings()
	if expected["host"] != host || fmt.Sprint(expected["port"]) != strconv.Itoa(port) {
		return TgwsState{Observed: "degraded"}
	}
	return TgwsState{Observed: "running", Endpoint: net.JoinHostPort(host, strconv.Itoa(port))}
}
func (s *Server) wireRoutingModules(external DPIController) {
	s.SetDPIController(&managedDPI{&managedService{s: s, id: zapret2.ID}, external})
	s.SetTgwsController(&managedTG{&managedService{s: s, id: tgwsproxy.ID}})
}
func (s *Server) tgSettings() map[string]any {
	cfg := tgwsproxy.DefaultSettings()
	fields, _ := s.moduleRT.settings.Get(tgwsproxy.ID)
	for k, v := range fields {
		cfg[k] = v
	}
	if st, err := s.store.Load(); err == nil && st.Data["tgws_port"] != nil {
		cfg["port"] = routing.SettingsFrom(st.Data).TgwsPort
	}
	return cfg
}

// An enabled local proxy supplies the default only for an unconfigured client.
func (s *Server) plannerSettings(data map[string]any) routing.Settings {
	cfg := routing.SettingsFrom(data)
	if data["telegram_mode"] != nil || cfg.TgwsManualOff || s.moduleRT == nil {
		return cfg
	}
	for _, r := range cfg.Selection.Rules {
		if r.Path == "tgws" {
			return cfg
		}
		if r.Service == "" {
			continue
		}
		if g, ok := cfg.ServiceCatalog.Group(r.Service); ok && g.UsesMechanism("tgws") {
			return cfg
		}
	}
	fields, _ := s.moduleRT.settings.Get(tgwsproxy.ID)
	if fields["launch_policy"] == "on" || s.moduleRT.moduleRunning(tgwsproxy.ID) {
		cfg.TelegramMode = "tgws"
	}
	return cfg
}

func (m *managedService) installed() bool {
	if m.s.moduleStore == nil {
		return false
	}
	entry, err := m.s.moduleStore.Get(m.id)
	return err == nil && entry.State == modulestore.StateInstalled
}
