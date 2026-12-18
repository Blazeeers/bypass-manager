package modules

// Интерфейс выполнения модуля (M04.4): draining-шлюз и учёт попыток
// (owner/generation/deadline/причина завершения) вокруг вызовов контракта
// Module/OneShot. Адаптер не дублирует таблицу переходов состояний — состояния
// устанавливает оркестратор через contracts.Lifecycle; адаптер гарантирует,
// что в draining новые вызовы отклоняются, а позднее поколение не завершается.

import (
	"context"
	"errors"
	"time"

	mod "github.com/Blazeeers/bypass-manager/contracts/modules/v1"
)

// LifecycleAdapter — выполнение модуля с draining и попытками.
type LifecycleAdapter struct {
	mod mod.Module
	one mod.OneShot // опционально: одноразовая задача
	lc  *mod.Lifecycle
}

// NewLifecycleAdapter — адаптер вокруг модуля m; one может быть nil (не
// одноразовый модуль).
func NewLifecycleAdapter(m mod.Module, one mod.OneShot) *LifecycleAdapter {
	return &LifecycleAdapter{mod: m, one: one, lc: mod.NewLifecycle()}
}

// Lifecycle — машина состояний (для оркестратора: состояния/draining/попытки).
func (a *LifecycleAdapter) Lifecycle() *mod.Lifecycle { return a.lc }

// Describe/Validate/Health/Reconcile — чтение/сверка без попытки (не мутации).
func (a *LifecycleAdapter) Describe() mod.Manifest              { return a.mod.Describe() }
func (a *LifecycleAdapter) Validate() error                     { return a.mod.Validate() }
func (a *LifecycleAdapter) Health(ctx context.Context) string   { return a.mod.Health(ctx) }
func (a *LifecycleAdapter) Reconcile(ctx context.Context) error { return a.mod.Reconcile(ctx) }

// Start — запуск модуля под попыткой (draining-шлюз внутри).
func (a *LifecycleAdapter) Start(ctx context.Context, owner string, deadline time.Time) error {
	return a.attempt(ctx, owner, deadline, func(ctx context.Context) error { return a.mod.Start(ctx) })
}

// Stop — остановка модуля под попыткой.
func (a *LifecycleAdapter) Stop(ctx context.Context, owner string, deadline time.Time) error {
	return a.attempt(ctx, owner, deadline, func(ctx context.Context) error { return a.mod.Stop(ctx) })
}

// Run — выполнение одноразовой задачи под попыткой.
func (a *LifecycleAdapter) Run(ctx context.Context, owner string, deadline time.Time) error {
	if a.one == nil {
		return errors.New("модуль не одноразовый (Run недоступен)")
	}
	return a.attempt(ctx, owner, deadline, func(ctx context.Context) error { return a.one.Run(ctx) })
}

// Cancel — отмена одноразовой задачи (вне попытки: отмена допустима и в
// draining, чтобы прервать работающую задачу).
func (a *LifecycleAdapter) Cancel() error {
	if a.one == nil {
		return errors.New("модуль не одноразовый (Cancel недоступен)")
	}
	return a.one.Cancel()
}

// attempt — выполнение fn под попыткой owner'а: BeginAttempt (draining-шлюз,
// рост поколения), при ошибке — EndAttempt с причиной failed, при успехе — ok.
func (a *LifecycleAdapter) attempt(ctx context.Context, owner string, deadline time.Time, fn func(context.Context) error) error {
	gen, err := a.lc.BeginAttempt(owner, deadline)
	if err != nil {
		return err // ErrDraining
	}
	if err := fn(ctx); err != nil {
		_ = a.lc.EndAttempt(owner, gen, "failed")
		return err
	}
	_ = a.lc.EndAttempt(owner, gen, "ok")
	return nil
}
