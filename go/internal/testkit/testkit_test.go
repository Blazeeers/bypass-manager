package testkit

import (
	"os"
	"sync"
	"testing"
	"time"
)

func TestValidateProfileName_Empty(t *testing.T) {
	if err := ValidateProfileName(""); err == nil {
		t.Fatal("пустое имя профиля должно отвергаться")
	}
	if err := ValidateProfileName("profile-1"); err != nil {
		t.Fatalf("непустое имя отклонено: %v", err)
	}
}

func TestTempProfile_Unique(t *testing.T) {
	// Два параллельных прогона не используют общие пути (приёмка B03).
	var wg sync.WaitGroup
	paths := make([]string, 4)
	for i := range paths {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			paths[i] = TempProfile(t, "profile")
		}(i)
	}
	wg.Wait()
	seen := map[string]bool{}
	for _, p := range paths {
		if seen[p] {
			t.Fatalf("повторяющийся путь профиля: %s", p)
		}
		seen[p] = true
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("каталог профиля не создан: %v", err)
		}
	}
}

func TestChannelName_Unique(t *testing.T) {
	a := ChannelName(t, "chan")
	b := ChannelName(t, "chan")
	if a == b {
		t.Fatalf("имена канала совпали: %s", a)
	}
}

func TestChildEnv_OnlyPassed(t *testing.T) {
	t.Setenv("SHOULD_NOT_LEAK", "yes")
	env := ChildEnv(map[string]string{"ONLY": "one"})
	if len(env) != 1 || env[0] != "ONLY=one" {
		t.Fatalf("среда не изолирована: %v", env)
	}
}

func TestFakeClock_Deterministic(t *testing.T) {
	start := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	c := NewFakeClock(start)
	if !c.Now().Equal(start) {
		t.Fatalf("начальное время: %v", c.Now())
	}
	c.Advance(5 * time.Second)
	if !c.Now().Equal(start.Add(5 * time.Second)) {
		t.Fatalf("после Advance: %v", c.Now())
	}
}

func TestLogWriteHook_StopsBeforeWrite(t *testing.T) {
	stopped := false
	BeforeLogWrite = func() { stopped = true }
	defer func() { BeforeLogWrite = nil }()
	Logf("не должно попасть в вывод")
	if !stopped {
		t.Fatal("хук не вызван перед записью журнала")
	}
}

func TestHelperProc_Exit0(t *testing.T) {
	p := SpawnHelper(t, "exit0")
	if err := p.Wait(); err != nil {
		t.Fatalf("помощник должен завершиться с кодом 0: %v", err)
	}
}

func TestHelperProc_Fail(t *testing.T) {
	p := SpawnHelper(t, "fail")
	if err := p.Wait(); err == nil {
		t.Fatal("помощник с кодом 1 должен вернуть ошибку")
	}
}

func TestHelperProc_Kill_NoLeak(t *testing.T) {
	// Прерванный помощник завершается; утечки процессов нет (B03.3).
	p := SpawnHelper(t, "sleep")
	time.Sleep(100 * time.Millisecond)
	if err := p.Kill(); err != nil {
		t.Fatalf("kill: %v", err)
	}
	if err := p.Wait(); err == nil {
		t.Fatal("после kill ожидается ошибка завершения")
	}
}

// TestHelperProcess — точка входа помощника для re-exec (должна быть в
// _test.go: go test находит тест-функции только там). Вне маркера HelperEnv
// тест просто пропускается.
func TestHelperProcess(t *testing.T) {
	mode := os.Getenv(HelperEnv)
	if mode == "" {
		t.Skip("не помощник")
	}
	switch mode {
	case "exit0":
		os.Exit(0)
	case "fail":
		os.Exit(1)
	case "sleep":
		time.Sleep(30 * time.Second)
	default:
		os.Exit(2)
	}
}
