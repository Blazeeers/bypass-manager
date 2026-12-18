package modules

// Жизненный цикл модуля (M04.4): состояния установки и рантайма разделены,
// draining запрещает новые вызовы, каждая попытка имеет owner/generation/
// deadline/причину завершения. Контракты адаптера (Module/OneShot) не
// смешиваются со старым kernel.Module (Init/Capabilities).

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// Состояния установки (отдельны от рантайма).
const (
	InstallAbsent    = "absent"
	InstallStaged    = "staged"
	InstallInstalled = "installed"
	InstallRollback  = "rollback_pending"
)

// Состояния рантайма.
const (
	RuntimeDisabled = "disabled"
	RuntimeIdle     = "idle"
	RuntimeStarting = "starting"
	RuntimeReady    = "ready"
	RuntimeStopping = "stopping"
	RuntimeFailed   = "failed"
)

// installTransitions — разрешённые переходы состояний установки.
var installTransitions = map[[2]string]bool{
	{InstallAbsent, InstallStaged}:      true, // стейджинг
	{InstallStaged, InstallInstalled}:   true, // установка завершена
	{InstallStaged, InstallAbsent}:      true, // стейджинг отменён/откат
	{InstallInstalled, InstallRollback}: true, // начат откат
	{InstallRollback, InstallInstalled}: true, // откат завершён (восстановлено)
	{InstallRollback, InstallAbsent}:    true, // откат не удался (удалён)
}

// runtimeTransitions — разрешённые переходы состояний рантайма.
var runtimeTransitions = map[[2]string]bool{
	{RuntimeDisabled, RuntimeIdle}:   true, // включён
	{RuntimeIdle, RuntimeStarting}:   true, // запуск
	{RuntimeStarting, RuntimeReady}:  true, // готовность подтверждена
	{RuntimeStarting, RuntimeFailed}: true, // запуск не удался
	{RuntimeReady, RuntimeStopping}:  true, // остановка
	{RuntimeStopping, RuntimeIdle}:   true, // остановлен
	{RuntimeStopping, RuntimeFailed}: true, // остановка не удалась
	{RuntimeFailed, RuntimeIdle}:     true, // сброс/восстановление
}

// AllowedInstall / AllowedRuntime — разрешён ли переход таблицей.
func AllowedInstall(from, to string) bool { return installTransitions[[2]string{from, to}] }
func AllowedRuntime(from, to string) bool { return runtimeTransitions[[2]string{from, to}] }

// ErrDraining — новые вызовы запрещены в draining.
var ErrDraining = errors.New("модуль в draining: новые вызовы запрещены")

// ErrStaleGeneration — попытка старого поколения (late attempt отклоняется).
var ErrStaleGeneration = errors.New("попытка старого поколения отклонена")

// Attempt — попытка вызова модуля: владелец, поколение, срок и причина
// завершения. Поколение монотонно растёт на вызов; позднее завершение старого
// поколения отклоняется (как S06 в сеансе).
type Attempt struct {
	Owner      string
	Generation int64
	Deadline   time.Time
	Reason     string // причина завершения (пусто — не завершена)
}

// Module — минимальный контракт жизненного цикла модуля (M04.4). Не смешивается
// со старым kernel.Module (Init/Capabilities): это отдельный контракт.
type Module interface {
	// Describe — описание модуля для планирования.
	Describe() Manifest
	// Validate — валидность манифеста/составляющих до эффектов.
	Validate() error
	// Start — запуск (переход в starting; готовность — отдельным наблюдением).
	Start(ctx context.Context) error
	// Health — текущее состояние рантайма.
	Health(ctx context.Context) string
	// Stop — остановка (переход в stopping).
	Stop(ctx context.Context) error
	// Reconcile — сверка сохранённого состояния с фактическим.
	Reconcile(ctx context.Context) error
}

// OneShot — одноразовая задача (M04.4): Run и Cancel.
type OneShot interface {
	Run(ctx context.Context) error
	Cancel() error
}

// Lifecycle — чистая машина состояний модуля: установка + рантайм, draining,
// учёт попыток (owner/generation/deadline). Без I/O; переходы валидируются
// таблицами, новые вызовы в draining отклоняются, позднее поколение — отклоняется.
type Lifecycle struct {
	install    string
	runtime    string
	draining   bool
	generation int64
	attempts   map[string]Attempt // owner → последняя попытка
}

// NewLifecycle — машина в состоянии absent/disabled.
func NewLifecycle() *Lifecycle {
	return &Lifecycle{install: InstallAbsent, runtime: RuntimeDisabled, attempts: map[string]Attempt{}}
}

// Install/RUNTIME/Draining — текущие состояния.
func (l *Lifecycle) Install() string { return l.install }
func (l *Lifecycle) Runtime() string { return l.runtime }
func (l *Lifecycle) Draining() bool  { return l.draining }

// SetDraining — войти в draining (новые вызовы запрещаются); обратный
// переход — явный ExitDraining.
func (l *Lifecycle) SetDraining()  { l.draining = true }
func (l *Lifecycle) ExitDraining() { l.draining = false }

// SetInstall — переход состояния установки (валидируется таблицей).
func (l *Lifecycle) SetInstall(to string) error {
	if !AllowedInstall(l.install, to) {
		return fmt.Errorf("установка: переход %s -> %s запрещён", l.install, to)
	}
	l.install = to
	return nil
}

// SetRuntime — переход состояния рантайма (валидируется таблицей).
func (l *Lifecycle) SetRuntime(to string) error {
	if !AllowedRuntime(l.runtime, to) {
		return fmt.Errorf("рантайм: переход %s -> %s запрещён", l.runtime, to)
	}
	l.runtime = to
	return nil
}

// BeginAttempt — новая попытка вызова owner'а: в draining отклоняется;
// поколение растёт; срок — deadline. Возвращает generation попытки.
func (l *Lifecycle) BeginAttempt(owner string, deadline time.Time) (int64, error) {
	if l.draining {
		return 0, ErrDraining
	}
	l.generation++
	l.attempts[owner] = Attempt{Owner: owner, Generation: l.generation, Deadline: deadline}
	return l.generation, nil
}

// EndAttempt — завершение попытки owner'а с причиной; поколение вызывающей
// стороны старше сохранённого (generation < a.Generation) — поздний вызов,
// отклоняется.
func (l *Lifecycle) EndAttempt(owner string, generation int64, reason string) error {
	a, ok := l.attempts[owner]
	if !ok {
		return fmt.Errorf("попытка %q не найдена", owner)
	}
	if generation < a.Generation {
		return ErrStaleGeneration
	}
	a.Reason = reason
	l.attempts[owner] = a
	return nil
}

// Attempt — последняя попытка owner'а (для сверки).
func (l *Lifecycle) Attempt(owner string) (Attempt, bool) {
	a, ok := l.attempts[owner]
	return a, ok
}
