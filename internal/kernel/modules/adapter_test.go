package modules

// Тестовый адаптер (M04.6): управляемый модуль, реализующий контракт
// Module + OneShot с настраиваемым поведением, для проверки интерфейса
// выполнения (draining, попытки, run/cancel).

import (
	"context"
	"errors"
	"testing"
	"time"

	mod "github.com/Blazeeers/bypass-manager/contracts/modules/v1"
)

// testModule — управляемый модуль с настраиваемыми исходами.
type testModule struct {
	manifest  mod.Manifest
	startErr  error
	stopErr   error
	runErr    error
	started   bool
	stopped   bool
	cancelled bool
	ran       bool
}

func newTestModule() *testModule {
	return &testModule{manifest: mod.Manifest{
		Schema: 1, ID: "test", Version: "1.0.0", Kind: mod.KindService,
		OS: "linux", Arch: "amd64", HostAPI: mod.APIRange{Min: 1, Max: 1},
		ModuleAPI: 1, Entry: "bin/test",
		Provides: []string{"test.feat"},
		Files:    []mod.FileEntry{{Path: "bin/test", SHA256: repeatHex(64), Size: 1}},
	}}
}

func (m *testModule) Describe() mod.Manifest { return m.manifest }
func (m *testModule) Validate() error        { return m.manifest.Validate() }
func (m *testModule) Start(context.Context) error {
	if m.startErr != nil {
		return m.startErr
	}
	m.started = true
	return nil
}
func (m *testModule) Health(context.Context) string {
	if m.started && !m.stopped {
		return mod.RuntimeReady
	}
	return mod.RuntimeIdle
}
func (m *testModule) Stop(context.Context) error {
	if m.stopErr != nil {
		return m.stopErr
	}
	m.stopped = true
	return nil
}
func (m *testModule) Reconcile(context.Context) error { return nil }
func (m *testModule) Run(context.Context) error {
	if m.runErr != nil {
		return m.runErr
	}
	m.ran = true
	return nil
}
func (m *testModule) Cancel() error {
	m.cancelled = true
	return nil
}

var _ mod.Module = (*testModule)(nil)
var _ mod.OneShot = (*testModule)(nil)

func TestAdapterStartStop(t *testing.T) {
	m := newTestModule()
	a := NewLifecycleAdapter(m, nil)
	deadline := time.Now().Add(time.Minute)
	if err := a.Start(context.Background(), "owner", deadline); err != nil {
		t.Fatal(err)
	}
	if !m.started {
		t.Error("модуль не запущен")
	}
	if err := a.Stop(context.Background(), "owner", deadline); err != nil {
		t.Fatal(err)
	}
	if !m.stopped {
		t.Error("модуль не остановлен")
	}
	// Попытки записаны с причиной.
	at, ok := a.Lifecycle().Attempt("owner")
	if !ok || at.Reason != "ok" {
		t.Errorf("попытка: %+v", at)
	}
}

func TestAdapterDraining(t *testing.T) {
	m := newTestModule()
	a := NewLifecycleAdapter(m, m) // one-shot: Cancel допустим и в draining
	deadline := time.Now().Add(time.Minute)
	a.Lifecycle().SetDraining()
	// В draining новые вызовы отклоняются.
	if err := a.Start(context.Background(), "owner", deadline); !errors.Is(err, mod.ErrDraining) {
		t.Errorf("start в draining: %v, хотим ErrDraining", err)
	}
	if m.started {
		t.Error("модуль не должен запускаться в draining")
	}
	// Отмена (Cancel) допустима и в draining — вне попытки.
	if err := a.Cancel(); err != nil {
		t.Errorf("cancel в draining: %v", err)
	}
}

func TestAdapterStartFailure(t *testing.T) {
	m := newTestModule()
	m.startErr = errors.New("отказ запуска")
	a := NewLifecycleAdapter(m, nil)
	deadline := time.Now().Add(time.Minute)
	if err := a.Start(context.Background(), "owner", deadline); err == nil {
		t.Fatal("отказ запуска должен передаваться")
	}
	// Попытка завершена с причиной failed.
	at, ok := a.Lifecycle().Attempt("owner")
	if !ok || at.Reason != "failed" {
		t.Errorf("попытка при отказе: %+v, хотим reason=failed", at)
	}
}

func TestAdapterOneShot(t *testing.T) {
	m := newTestModule()
	a := NewLifecycleAdapter(m, m) // one-shot
	deadline := time.Now().Add(time.Minute)
	if err := a.Run(context.Background(), "owner", deadline); err != nil {
		t.Fatal(err)
	}
	if !m.ran {
		t.Error("задача не выполнена")
	}
	if err := a.Cancel(); err != nil {
		t.Fatal(err)
	}
	if !m.cancelled {
		t.Error("задача не отменена")
	}
}

func TestAdapterNotOneShot(t *testing.T) {
	m := newTestModule()
	a := NewLifecycleAdapter(m, nil) // не one-shot
	if err := a.Run(context.Background(), "owner", time.Now().Add(time.Minute)); err == nil {
		t.Error("Run без OneShot должен давать ошибку")
	}
	if err := a.Cancel(); err == nil {
		t.Error("Cancel без OneShot должен давать ошибку")
	}
}

func TestAdapterReads(t *testing.T) {
	m := newTestModule()
	a := NewLifecycleAdapter(m, nil)
	if a.Describe().ID != "test" {
		t.Error("Describe")
	}
	if err := a.Validate(); err != nil {
		t.Errorf("Validate: %v", err)
	}
	if a.Health(context.Background()) != mod.RuntimeIdle {
		t.Error("Health до запуска")
	}
	if err := a.Reconcile(context.Background()); err != nil {
		t.Errorf("Reconcile: %v", err)
	}
}
