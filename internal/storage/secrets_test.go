package storage

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

// F02: FileSecretsStore —round-trip, персистентность, отказные пути.

func TestSecretsRoundTrip(t *testing.T) {
	dir := t.TempDir()
	store := NewFileSecretsStore(dir)
	if err := store.Set("node-a", "value-a"); err != nil {
		t.Fatal(err)
	}
	if err := store.Set("node-b", "value-b"); err != nil {
		t.Fatal(err)
	}
	got, err := store.Get("node-a")
	if err != nil || got != "value-a" {
		t.Fatalf("Get = %q, %v", got, err)
	}
	ids, err := store.IDs()
	if err != nil || len(ids) != 2 || ids[0] != "node-a" || ids[1] != "node-b" {
		t.Fatalf("IDs = %v, %v", ids, err)
	}
	if err := store.Delete("node-a"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Get("node-a"); !errors.Is(err, ErrSecretsNotFound) {
		t.Fatalf("Get после Delete = %v", err)
	}
	// Удаление отсутствующей записи — идемпотентно.
	if err := store.Delete("node-a"); err != nil {
		t.Fatalf("повторный Delete = %v", err)
	}
	// Пустой ID — отказ.
	if err := store.Set("", "x"); err == nil {
		t.Fatal("пустой ID должен отклоняться")
	}
}

func TestSecretsPersistAcrossInstances(t *testing.T) {
	dir := t.TempDir()
	first := NewFileSecretsStore(dir)
	if err := first.Set("k", "v"); err != nil {
		t.Fatal(err)
	}
	second := NewFileSecretsStore(dir)
	got, err := second.Get("k")
	if err != nil || got != "v" {
		t.Fatalf("чтение другим экземпляром = %q, %v", got, err)
	}
}

func TestSecretsReplaceAll(t *testing.T) {
	dir := t.TempDir()
	store := NewFileSecretsStore(dir)
	_ = store.Set("old-1", "x")
	_ = store.Set("old-2", "y")
	if err := store.ReplaceAll(map[string]string{"new-1": "a", "new-2": "b"}); err != nil {
		t.Fatal(err)
	}
	ids, _ := store.IDs()
	if len(ids) != 2 || ids[0] != "new-1" || ids[1] != "new-2" {
		t.Fatalf("IDs после ReplaceAll = %v", ids)
	}
	if _, err := store.Get("old-1"); !errors.Is(err, ErrSecretsNotFound) {
		t.Fatalf("старая запись выжила: %v", err)
	}
}

func TestSecretsCorruptNotReplaced(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	// Битый JSON — явный отказ, пустым хранилищем не подменяется.
	if err := os.WriteFile(filepath.Join(dir, "secrets.json"), []byte("{битый"), 0o600); err != nil {
		t.Fatal(err)
	}
	store := NewFileSecretsStore(dir)
	if _, err := store.Get("k"); !errors.Is(err, ErrSecretsCorrupt) {
		t.Fatalf("битые данные = %v, хотим ErrSecretsCorrupt", err)
	}
	// Чужая версия формата — тоже отказ.
	if err := os.WriteFile(filepath.Join(dir, "secrets.json"), []byte(`{"version":2,"values":{}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Get("k"); !errors.Is(err, ErrSecretsCorrupt) {
		t.Fatalf("чужая версия = %v, хотим ErrSecretsCorrupt", err)
	}
}

func TestSecretsWriteFailureKeepsPrevious(t *testing.T) {
	dir := t.TempDir()
	store := NewFileSecretsStore(dir)
	if err := store.Set("k", "first"); err != nil {
		t.Fatal(err)
	}
	// Сбой атомарной замены: прежняя версия сохраняется.
	store.SetFailureSeams(nil, func(string, string) error { return errors.New("сбой замены") })
	if err := store.Set("k", "second"); err == nil {
		t.Fatal("ожидался отказ записи")
	}
	store.SetFailureSeams(nil, nil)
	got, err := store.Get("k")
	if err != nil || got != "first" {
		t.Fatalf("после сбоя записи = %q, %v (хотим first)", got, err)
	}
	// Сбой синхронизации — то же поведение.
	store.SetFailureSeams(func(f *os.File) error { return errors.New("сбой sync") }, nil)
	if err := store.Set("k", "third"); err == nil {
		t.Fatal("ожидался отказ синхронизации")
	}
	store.SetFailureSeams(nil, nil)
	if got, _ := store.Get("k"); got != "first" {
		t.Fatalf("после сбоя sync = %q", got)
	}
}

func TestSecretsLockBusyAndCancel(t *testing.T) {
	dir := t.TempDir()
	first := NewFileSecretsStore(dir)
	// Блокировка удерживается первым экземпляром (тот же процесс: flock
	// связка с открытым описанием файла — два дескриптора конфликтуют).
	release, err := first.acquireLockContext(context.Background(), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	second := NewFileSecretsStore(dir)
	second.WaitLimit = 100 * time.Millisecond
	start := time.Now()
	err = second.Set("k", "v")
	if !errors.Is(err, ErrSecretsBusy) {
		t.Fatalf("занятая блокировка = %v, хотим ErrSecretsBusy", err)
	}
	if time.Since(start) < 50*time.Millisecond {
		t.Errorf("ожидание не выдержано: %v", time.Since(start))
	}
	// Отмена по контексту.
	ctx, cancel := context.WithCancel(context.Background())
	go func() { time.Sleep(30 * time.Millisecond); cancel() }()
	second.WaitLimit = 5 * time.Second
	cstart := time.Now()
	err = second.SetContext(ctx, "k", "v")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("отмена = %v, хотим context.Canceled", err)
	}
	if time.Since(cstart) > 2*time.Second {
		t.Errorf("отмена не сработала быстро: %v", time.Since(cstart))
	}
	release()
	// После освобождения запись проходит.
	if err := second.Set("k", "v"); err != nil {
		t.Fatalf("после освобождения = %v", err)
	}
}

func TestSecretsConcurrentWriters(t *testing.T) {
	dir := t.TempDir()
	store := NewFileSecretsStore(dir)
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			id := strings.Repeat("k", 1) + string(rune('a'+i))
			if err := store.Set(id, "v"); err != nil {
				t.Errorf("конкурентная запись %s = %v", id, err)
			}
		}(i)
	}
	wg.Wait()
	ids, err := store.IDs()
	if err != nil || len(ids) != 8 {
		t.Fatalf("IDs после конкурентных записей = %v, %v", ids, err)
	}
}

func TestSecretsSymlinkRejected(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("симлинки на Windows требуют привилегий")
	}
	real := t.TempDir()
	link := filepath.Join(t.TempDir(), "secrets-link")
	if err := os.Symlink(real, link); err != nil {
		t.Skipf("симлинк недоступен: %v", err)
	}
	store := NewFileSecretsStore(link)
	if err := store.Set("k", "v"); !errors.Is(err, ErrSecretsInsecure) {
		t.Fatalf("симлинк-каталог = %v, хотим ErrSecretsInsecure", err)
	}
}

func TestSecretsFileFormat(t *testing.T) {
	dir := t.TempDir()
	store := NewFileSecretsStore(dir)
	if err := store.Set("k", "v"); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "secrets.json"))
	if err != nil {
		t.Fatal(err)
	}
	var parsed secretsFile
	if err := json.Unmarshal(raw, &parsed); err != nil {
		t.Fatal(err)
	}
	if parsed.Version != 1 || parsed.Values["k"] != "v" {
		t.Fatalf("формат файла = %s", raw)
	}
	// Каталог и файл — только владелец.
	if runtime.GOOS != "windows" {
		info, err := os.Stat(filepath.Join(dir, "secrets.json"))
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Errorf("права файла = %o, хотим 0600", info.Mode().Perm())
		}
		dinfo, err := os.Stat(dir)
		if err != nil {
			t.Fatal(err)
		}
		if dinfo.Mode().Perm()&0o077 != 0 {
			t.Errorf("права каталога = %o, хотим без группы/остальных", dinfo.Mode().Perm())
		}
	}
}
