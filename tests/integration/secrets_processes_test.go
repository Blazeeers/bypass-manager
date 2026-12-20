//go:build integration

package integration

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/storage"
)

// F02 требование 7: два экземпляра тестового бинарника с общим временным
// профилем — конкурентные записи, тайм-аут блокировки, смерть владельца
// блокировки, недоступный каталог, старый формат, удаление. Уникальная
// синтетическая строка-маркер проверяется на отсутствие в публичных выходах.

const helperSecretsEnv = "BYPASS_SECRETS_HELPER"

const secretsMarker = "MARKER-SECRETS-2PROC-48213"

// TestSecretsHelperProcess — внутренняя роль: операции хранилища секретов
// над общим каталогом. Коды выхода: 0 — успех, 1 — ошибка операции,
// 2 — блокировка занята (ожидание), 3 — небезопасный каталог,
// 4 — повреждённые данные.
func TestSecretsHelperProcess(t *testing.T) {
	if os.Getenv(helperSecretsEnv) != "1" {
		return
	}
	dir := os.Getenv("BYPASS_SECRETS_DIR")
	store := storage.NewFileSecretsStore(filepath.Join(dir, "secrets"))
	op := os.Getenv("BYPASS_SECRETS_OP")
	switch op {
	case "set":
		if wait := os.Getenv("BYPASS_SECRETS_WAIT_MS"); wait != "" {
			store.WaitLimit = time.Duration(mustAtoi(wait)) * time.Millisecond
		}
		if err := store.Set(os.Getenv("BYPASS_SECRETS_ID"), os.Getenv("BYPASS_SECRETS_VALUE")); err != nil {
			if errors.Is(err, storage.ErrSecretsBusy) {
				os.Exit(2)
			}
			os.Exit(1)
		}
		os.Exit(0)
	case "get":
		value, err := store.Get(os.Getenv("BYPASS_SECRETS_ID"))
		if err != nil || value != os.Getenv("BYPASS_SECRETS_EXPECT") {
			os.Exit(1)
		}
		os.Exit(0)
	case "delete":
		if err := store.Delete(os.Getenv("BYPASS_SECRETS_ID")); err != nil {
			os.Exit(1)
		}
		os.Exit(0)
	case "hold":
		release, err := store.HoldLock(context.Background())
		if err != nil {
			os.Exit(1)
		}
		// Блокировка удерживается до завершения процесса (смерть владельца).
		time.Sleep(60 * time.Second)
		release()
		os.Exit(0)
	case "corrupt":
		// Старый/чужой формат: версия 2 — хранилище должно отказывать.
		if err := os.MkdirAll(filepath.Join(dir, "secrets"), 0o700); err != nil {
			os.Exit(1)
		}
		if err := os.WriteFile(filepath.Join(dir, "secrets", "secrets.json"), []byte(`{"version":2,"values":{}}`), 0o600); err != nil {
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(1)
}

func mustAtoi(s string) int {
	n, _ := strconv.Atoi(s)
	return n
}

func runSecretsHelper(t *testing.T, dir string, env map[string]string) *exec.Cmd {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=TestSecretsHelperProcess", "--")
	cmd.Env = append(os.Environ(), helperSecretsEnv+"=1", "BYPASS_SECRETS_DIR="+dir)
	for k, v := range env {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	return cmd
}

func startSecretsHelper(t *testing.T, dir string, env map[string]string) *exec.Cmd {
	t.Helper()
	cmd := runSecretsHelper(t, dir, env)
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_, _ = out.Read(make([]byte, 1))
		_ = cmd.Wait()
	})
	return cmd
}

func waitHelper(t *testing.T, cmd *exec.Cmd) int {
	t.Helper()
	err := cmd.Wait()
	if err == nil {
		return 0
	}
	if exit, ok := err.(*exec.ExitError); ok {
		return exit.ExitCode()
	}
	t.Fatal(err)
	return -1
}

// runHelperCode — запустить незапущенную команду и вернуть код выхода.
func runHelperCode(t *testing.T, cmd *exec.Cmd) int {
	t.Helper()
	err := cmd.Run()
	if err == nil {
		return 0
	}
	if exit, ok := err.(*exec.ExitError); ok {
		return exit.ExitCode()
	}
	t.Fatal(err)
	return -1
}

// TestSecretsTwoProcesses — два экземпляра бинарника с общим профилем:
// конкурентные записи, тайм-аут, смерть владельца, недоступный каталог,
// старый формат, удаление; маркер не попадает в публичные выходы.
func TestSecretsTwoProcesses(t *testing.T) {
	dir := t.TempDir()
	// Конкурентные записи: два процесса пишут разные ID одновременно.
	first := startSecretsHelper(t, dir, map[string]string{
		"BYPASS_SECRETS_OP": "set", "BYPASS_SECRETS_ID": "node-a", "BYPASS_SECRETS_VALUE": secretsMarker + "-A",
	})
	second := startSecretsHelper(t, dir, map[string]string{
		"BYPASS_SECRETS_OP": "set", "BYPASS_SECRETS_ID": "node-b", "BYPASS_SECRETS_VALUE": secretsMarker + "-B",
	})
	if code := waitHelper(t, first); code != 0 {
		t.Errorf("первый писатель: код %d", code)
	}
	if code := waitHelper(t, second); code != 0 {
		t.Errorf("второй писатель: код %d", code)
	}
	// Обе записи на месте (чтение через третий экземпляр).
	for id, value := range map[string]string{"node-a": secretsMarker + "-A", "node-b": secretsMarker + "-B"} {
		cmd := runSecretsHelper(t, dir, map[string]string{
			"BYPASS_SECRETS_OP": "get", "BYPASS_SECRETS_ID": id, "BYPASS_SECRETS_EXPECT": value,
		})
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Errorf("чтение %s: %v (выход не печатает значение)", id, err)
			_ = out
		}
	}
	// Тайм-аут: владелец блокировки удерживает её; второй получает отказ.
	holder := startSecretsHelper(t, dir, map[string]string{"BYPASS_SECRETS_OP": "hold"})
	time.Sleep(300 * time.Millisecond) // владелец захватил блокировку
	waiter := runSecretsHelper(t, dir, map[string]string{
		"BYPASS_SECRETS_OP": "set", "BYPASS_SECRETS_ID": "node-c", "BYPASS_SECRETS_VALUE": "x",
		"BYPASS_SECRETS_WAIT_MS": "300",
	})
	if out, err := waiter.CombinedOutput(); err == nil || waiter.ProcessState.ExitCode() != 2 {
		t.Errorf("ожидание при занятой блокировке: %v (код %d)", err, waiter.ProcessState.ExitCode())
		_ = out
	}
	// Смерть владельца блокировки: блокировка освобождается ядром.
	if err := holder.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)
	afterDeath := runSecretsHelper(t, dir, map[string]string{
		"BYPASS_SECRETS_OP": "set", "BYPASS_SECRETS_ID": "node-c", "BYPASS_SECRETS_VALUE": secretsMarker + "-C",
	})
	if out, err := afterDeath.CombinedOutput(); err != nil {
		t.Errorf("запись после смерти владельца: %v", err)
		_ = out
	}
	// Недоступный каталог: файл вместо каталога секретов — диагностируемый отказ.
	badDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(badDir, "secrets"), []byte("не каталог"), 0o600); err != nil {
		t.Fatal(err)
	}
	insecure := runSecretsHelper(t, badDir, map[string]string{
		"BYPASS_SECRETS_OP": "set", "BYPASS_SECRETS_ID": "x", "BYPASS_SECRETS_VALUE": "y",
	})
	if out, err := insecure.CombinedOutput(); err == nil || insecure.ProcessState.ExitCode() != 1 {
		t.Errorf("небезопасный каталог: %v (код %d)", err, insecure.ProcessState.ExitCode())
		_ = out
	}
	// Старый формат: версия 2 — отказ чтения (повреждённые данные не подменяются).
	oldDir := t.TempDir()
	corrupt := runSecretsHelper(t, oldDir, map[string]string{"BYPASS_SECRETS_OP": "corrupt"})
	if code := runHelperCode(t, corrupt); code != 0 {
		t.Fatalf("подготовка старого формата: %d", code)
	}
	readOld := runSecretsHelper(t, oldDir, map[string]string{
		"BYPASS_SECRETS_OP": "get", "BYPASS_SECRETS_ID": "x", "BYPASS_SECRETS_EXPECT": "y",
	})
	if err := readOld.Run(); err == nil || readOld.ProcessState.ExitCode() != 1 {
		t.Errorf("чтение старого формата: %v", err)
	}
	// Удаление: запись исчезает, повтор идемпотентен.
	del := runSecretsHelper(t, dir, map[string]string{"BYPASS_SECRETS_OP": "delete", "BYPASS_SECRETS_ID": "node-a"})
	if code := runHelperCode(t, del); code != 0 {
		t.Errorf("удаление: код %d", code)
	}
	del2 := runSecretsHelper(t, dir, map[string]string{"BYPASS_SECRETS_OP": "delete", "BYPASS_SECRETS_ID": "node-a"})
	if code := runHelperCode(t, del2); code != 0 {
		t.Errorf("повторное удаление: код %d", code)
	}
	// Маркер отсутствует в публичных выходах тестового каталога (state/журнал
	// здесь не создаются — проверяем только каталог данных профиля).
	assertNoSecretsMarker(t, dir)
}

func assertNoSecretsMarker(t *testing.T, dir string) {
	t.Helper()
	err := filepath.Walk(dir, func(path string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() {
			return err
		}
		// Каталог секретов и его защищённые снимки — легальное место значения;
		// публичные выходы (state.json, журнал, дампы) маркера не содержат.
		rel, relErr := filepath.Rel(dir, path)
		if relErr != nil {
			return relErr
		}
		if strings.HasPrefix(rel, "secrets") {
			return nil
		}
		raw, readErr := os.ReadFile(path)
		if readErr != nil {
			return readErr
		}
		if strings.Contains(string(raw), secretsMarker) {
			t.Errorf("маркер секрета в публичном выходе %s", rel)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
