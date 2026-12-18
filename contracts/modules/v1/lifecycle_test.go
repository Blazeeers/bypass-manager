package modules

// Тесты жизненного цикла (M04.4): таблицы переходов установки/рантайма,
// draining, поколения попыток. Негативный контроль на запрещённые переходы.

import (
	"errors"
	"testing"
	"time"
)

func TestInstallTransitions(t *testing.T) {
	l := NewLifecycle()
	if l.Install() != InstallAbsent || l.Runtime() != RuntimeDisabled {
		t.Fatalf("начальное состояние: %s/%s", l.Install(), l.Runtime())
	}
	// Валидный путь: absent → staged → installed → rollback → installed.
	for _, to := range []string{InstallStaged, InstallInstalled, InstallRollback, InstallInstalled} {
		if err := l.SetInstall(to); err != nil {
			t.Errorf("установка %s: %v", to, err)
		}
	}
	// Негативный контроль: прямой переход absent → installed запрещён.
	l2 := NewLifecycle()
	if err := l2.SetInstall(InstallInstalled); err == nil {
		t.Error("absent → installed должен запрещаться")
	}
	// rollback → absent (откат не удался): из installed сначала в rollback.
	if err := l.SetInstall(InstallRollback); err != nil {
		t.Fatalf("installed → rollback: %v", err)
	}
	if err := l.SetInstall(InstallAbsent); err != nil {
		t.Errorf("rollback → absent: %v", err)
	}
}

func TestRuntimeTransitions(t *testing.T) {
	l := NewLifecycle()
	// Валидный путь: disabled → idle → starting → ready → stopping → idle.
	for _, to := range []string{RuntimeIdle, RuntimeStarting, RuntimeReady, RuntimeStopping, RuntimeIdle} {
		if err := l.SetRuntime(to); err != nil {
			t.Errorf("рантайм %s: %v", to, err)
		}
	}
	// Негативный контроль: disabled → starting запрещён (нужно idle).
	l2 := NewLifecycle()
	if err := l2.SetRuntime(RuntimeStarting); err == nil {
		t.Error("disabled → starting должен запрещаться")
	}
	// Ветка отказа: starting → failed → idle.
	l3 := NewLifecycle()
	l3.SetRuntime(RuntimeIdle)
	l3.SetRuntime(RuntimeStarting)
	if err := l3.SetRuntime(RuntimeFailed); err != nil {
		t.Errorf("starting → failed: %v", err)
	}
	if err := l3.SetRuntime(RuntimeIdle); err != nil {
		t.Errorf("failed → idle: %v", err)
	}
}

func TestDraining(t *testing.T) {
	l := NewLifecycle()
	deadline := time.Now().Add(time.Minute)
	// До draining попытка разрешена.
	if _, err := l.BeginAttempt("owner", deadline); err != nil {
		t.Fatal(err)
	}
	l.SetDraining()
	if !l.Draining() {
		t.Error("draining не установлен")
	}
	// В draining новая попытка запрещена.
	if _, err := l.BeginAttempt("owner2", deadline); !errors.Is(err, ErrDraining) {
		t.Errorf("вызов в draining: %v, хотим ErrDraining", err)
	}
	l.ExitDraining()
	if _, err := l.BeginAttempt("owner2", deadline); err != nil {
		t.Errorf("после ExitDraining: %v", err)
	}
}

func TestAttemptGeneration(t *testing.T) {
	l := NewLifecycle()
	deadline := time.Now().Add(time.Minute)
	g1, err := l.BeginAttempt("owner", deadline)
	if err != nil {
		t.Fatal(err)
	}
	g2, err := l.BeginAttempt("owner", deadline)
	if err != nil {
		t.Fatal(err)
	}
	if g2 != g1+1 {
		t.Errorf("поколение: %d → %d, хотим рост", g1, g2)
	}
	// Поздний вызов старого поколения отклоняется.
	if err := l.EndAttempt("owner", g1, "done"); !errors.Is(err, ErrStaleGeneration) {
		t.Errorf("старое поколение: %v, хотим ErrStaleGeneration", err)
	}
	// Текущее поколение завершается успешно.
	if err := l.EndAttempt("owner", g2, "done"); err != nil {
		t.Errorf("текущее поколение: %v", err)
	}
	a, ok := l.Attempt("owner")
	if !ok || a.Reason != "done" || a.Generation != g2 {
		t.Errorf("попытка: %+v", a)
	}
	// Неизвестный owner.
	if err := l.EndAttempt("ghost", g2, "x"); err == nil {
		t.Error("неизвестный owner должен давать ошибку")
	}
}

func TestAllowedTables(t *testing.T) {
	// Точки из таблиц экспортированы для демона/CLI.
	if !AllowedInstall(InstallAbsent, InstallStaged) || AllowedInstall(InstallInstalled, InstallAbsent) {
		t.Error("таблица установки некорректна")
	}
	if !AllowedRuntime(RuntimeIdle, RuntimeStarting) || AllowedRuntime(RuntimeDisabled, RuntimeStarting) {
		t.Error("таблица рантайма некорректна")
	}
}
