package modulehost

// Тесты изолированного запуска модулей (M05): запуск по требованию, graceful
// при отсутствующем модуле, отмена при старте, остановка без сирот, изоляция
// окружения. Helper-процесс — перезапуск тест-бинарника (стандартный паттерн).

import (
	"context"
	"errors"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"
)

// TestHelperProcess — режим helper-процесса: спит (HELPER_SLEEP=1) или выходит.
func TestHelperProcess(t *testing.T) {
	if os.Getenv("GO_WANT_HELPER_PROCESS") != "1" {
		return
	}
	if os.Getenv("HELPER_SLEEP") == "1" {
		time.Sleep(time.Hour)
	}
	os.Exit(0)
}

func helperSpec(t *testing.T, dir string, sleep bool) Spec {
	t.Helper()
	env := []string{"GO_WANT_HELPER_PROCESS=1"}
	if sleep {
		env = append(env, "HELPER_SLEEP=1")
	}
	return Spec{Binary: os.Args[0], Args: []string{"-test.run=TestHelperProcess", "--"}, Dir: dir, Env: env}
}

func TestLaunchRuns(t *testing.T) {
	dir := t.TempDir()
	p, err := Launch(context.Background(), helperSpec(t, dir, false))
	if err != nil {
		t.Fatal(err)
	}
	if p.PID() <= 0 {
		t.Errorf("PID = %d, хотим > 0", p.PID())
	}
	select {
	case <-p.Done():
	case <-time.After(10 * time.Second):
		t.Fatal("процесс не завершился")
	}
}

func TestLaunchMissingBinary(t *testing.T) {
	dir := t.TempDir()
	_, err := Launch(context.Background(), Spec{Binary: "no-such-module", Dir: dir})
	if !errors.Is(err, ErrModuleMissing) {
		t.Errorf("err = %v, хотим ErrModuleMissing (graceful)", err)
	}
}

func TestLaunchRequiresAbsDir(t *testing.T) {
	_, err := Launch(context.Background(), Spec{Binary: "x", Dir: "relative"})
	if err == nil {
		t.Error("неабсолютный каталог должен отклоняться")
	}
}

func TestLaunchCancelBefore(t *testing.T) {
	dir := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // отмена до запуска
	_, err := Launch(ctx, helperSpec(t, dir, false))
	if err == nil {
		t.Error("отмена до запуска должна возвращать ошибку")
	}
}

func TestLaunchStopKills(t *testing.T) {
	dir := t.TempDir()
	p, err := Launch(context.Background(), helperSpec(t, dir, true))
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Stop(); err != nil {
		t.Fatal(err)
	}
	// Done закрылся => cmd.Wait вернулся => процесс завершён и поглощён (сироты нет).
	select {
	case <-p.Done():
	case <-time.After(10 * time.Second):
		t.Fatal("Stop не дождался завершения (сирота?)")
	}
}

func TestLaunchIsolatedEnv(t *testing.T) {
	// Прямая проверка: isolatedEnv не наследует родительское окружение —
	// только переданный spec.Env (на Windows добавляет системные переменные).
	iso := isolatedEnv([]string{"A=1"})
	if len(iso) == 0 {
		t.Fatal("isolatedEnv пуст")
	}
	found := false
	for _, e := range iso {
		if e == "A=1" {
			found = true
		}
		if strings.Contains(e, "=") && !strings.HasPrefix(e, "A=") && runtime.GOOS != "windows" {
			t.Errorf("isolatedEnv наследует переменную %q (изоляция нарушена)", e)
		}
	}
	if !found {
		t.Errorf("isolatedEnv = %v, хотим содержать A=1", iso)
	}
	// Пустой spec.Env на не-Windows — пустое окружение (без наследования).
	if runtime.GOOS != "windows" {
		if len(isolatedEnv(nil)) != 0 {
			t.Errorf("isolatedEnv(nil) на unix = %v, хотим пусто", isolatedEnv(nil))
		}
	}
}
