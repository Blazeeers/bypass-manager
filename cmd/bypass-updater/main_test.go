package main

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/update/kit"
	"github.com/Blazeeers/bypass-manager/internal/update/verify"
)

func TestUpdaterStatusEmpty(t *testing.T) {
	dir := t.TempDir()
	var stdout, stderr bytes.Buffer
	code := run([]string{"status", "-simulate", "-data-dir", dir}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("код = %d, stderr = %s", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), `"journal_empty":true`) {
		t.Errorf("status = %s", stdout.String())
	}
}

func TestUpdaterInstallAndReplay(t *testing.T) {
	dir := t.TempDir()
	var stdout, stderr bytes.Buffer
	code := run([]string{"install", "-simulate", "-data-dir", dir, "-install-id", "inst-1", "-version", "2.0.0"}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("install: код = %d, stderr = %s", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), `"phase":"committed"`) {
		t.Errorf("install = %s", stdout.String())
	}
	// Повтор старой операции: идемпотентность по install_id — без повторного запуска.
	stdout.Reset()
	stderr.Reset()
	code = run([]string{"install", "-simulate", "-data-dir", dir, "-install-id", "inst-1", "-version", "2.0.0"}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("replay: код = %d, stderr = %s", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), `"replayed":true`) {
		t.Errorf("replay = %s", stdout.String())
	}
	// Status отражает журнал.
	stdout.Reset()
	run([]string{"status", "-simulate", "-data-dir", dir}, &stdout, &stderr)
	if !strings.Contains(stdout.String(), `"phase":"committed"`) {
		t.Errorf("status после установки = %s", stdout.String())
	}
}

func TestUpdaterRollback(t *testing.T) {
	dir := t.TempDir()
	var stdout, stderr bytes.Buffer
	run([]string{"install", "-simulate", "-data-dir", dir, "-install-id", "inst-9", "-version", "3.0.0"}, &stdout, &stderr)
	stdout.Reset()
	stderr.Reset()
	code := run([]string{"rollback", "-simulate", "-data-dir", dir, "-install-id", "inst-9"}, &stdout, &stderr)
	if code != 0 || !strings.Contains(stdout.String(), `"record_found":true`) {
		t.Errorf("rollback = %d %s %s", code, stdout.String(), stderr.String())
	}
	// Возврат неизвестной установки — отказ.
	stdout.Reset()
	stderr.Reset()
	code = run([]string{"rollback", "-simulate", "-data-dir", dir, "-install-id", "нет-такой"}, &stdout, &stderr)
	if code != 1 {
		t.Errorf("неизвестная установка: код = %d", code)
	}
}

func TestUpdaterLockBusy(t *testing.T) {
	dir := t.TempDir()
	updDir := filepath.Join(dir, "updates-simulation")
	os.MkdirAll(updDir, 0o755)
	// Живой владелец блокировки — этот процесс.
	unlock, err := acquireLock(updDir)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	var stdout, stderr bytes.Buffer
	code := run([]string{"install", "-simulate", "-data-dir", dir, "-install-id", "inst-1", "-version", "2.0.0"}, &stdout, &stderr)
	if code != 1 {
		t.Errorf("занятая блокировка: код = %d, stderr = %s", code, stderr.String())
	}
	if !strings.Contains(stderr.String(), "блокировк") {
		t.Errorf("отказ про блокировку: %s", stderr.String())
	}
}

func TestUpdaterArgs(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := run(nil, &stdout, &stderr); code != 2 {
		t.Errorf("без аргументов: код = %d", code)
	}
	if code := run([]string{"нет-такой"}, &stdout, &stderr); code != 2 {
		t.Errorf("неизвестная команда: код = %d", code)
	}
	dir := t.TempDir()
	if code := run([]string{"install", "-simulate", "-data-dir", dir}, &stdout, &stderr); code != 2 {
		t.Errorf("install без id/version: код = %d", code)
	}
}
func TestJournalIntegrity(t *testing.T) {
	d := t.TempDir()
	var out, err bytes.Buffer
	args := []string{"install", "-simulate", "-data-dir", d, "-install-id", "a", "-version", "1"}
	if run(args, &out, &err) != 0 {
		t.Fatal(err.String())
	}
	out.Reset()
	if run(args, &out, &err) != 0 || !strings.Contains(out.String(), `"phase":"committed"`) {
		t.Error("wrong replay", out.String())
	}
	args[7] = "2"
	if run(args, &out, &err) == 0 {
		t.Error("accepted conflicting version")
	}
	if e := os.WriteFile(filepath.Join(d, "updates-simulation", "journal.jsonl"), []byte("{"), 0600); e != nil {
		t.Fatal(e)
	}
	if run([]string{"status", "-simulate", "-data-dir", d}, &out, &err) == 0 {
		t.Error("corrupt journal reported as empty")
	}
}

// TestUpdaterInstallVerifyMeta — проверка доверия до изменений (Q4-U02):
// валидные метаданные пропускают установку; отказ (битые/чужой ключ)
// оставляет журнал и рабочую версию неизменными.
func TestUpdaterInstallVerifyMeta(t *testing.T) {
	dir := t.TempDir()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	rootDir := filepath.Join(dir, "updates")
	if err := os.MkdirAll(rootDir, 0o755); err != nil {
		t.Fatal(err)
	}
	rootRaw, _ := json.Marshal(map[string]string{
		verify.KeyID(pub): base64.StdEncoding.EncodeToString(pub),
	})
	if err := os.WriteFile(filepath.Join(rootDir, "root.json"), rootRaw, 0o600); err != nil {
		t.Fatal(err)
	}
	md := verify.Metadata{
		Version: "2.0.0", PayloadHash: "0000000000000000000000000000000000000000000000000000000000000000",
		PayloadSize: 4, MinAPI: 1, Timestamp: time.Now().Unix(), Nonce: "nonce-1",
		KeyID: verify.KeyID(pub), Files: []string{"bin/app.exe"},
	}
	metaRaw, err := verify.Sign(priv, md)
	if err != nil {
		t.Fatal(err)
	}
	metaPath := filepath.Join(dir, "meta.json")
	if err := os.WriteFile(metaPath, metaRaw, 0o600); err != nil {
		t.Fatal(err)
	}
	var out, errb bytes.Buffer
	// Валидные метаданные: установка проходит.
	if code := run([]string{"install", "-simulate", "-data-dir", dir, "-install-id", "inst-v", "-version", "2.0.0", "-meta", metaPath}, &out, &errb); code != 0 {
		t.Fatalf("валидные метаданные: код = %d, stderr = %s", code, errb.String())
	}
	// Битые метаданные: отказ до записи; журнал не меняется.
	out.Reset()
	errb.Reset()
	if err := os.WriteFile(metaPath, []byte("{битые"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code := run([]string{"install", "-simulate", "-data-dir", dir, "-install-id", "inst-v2", "-version", "2.0.0", "-meta", metaPath}, &out, &errb); code != 1 {
		t.Errorf("битые метаданные: код = %d, хотим 1", code)
	}
	if out.Len() != 0 {
		t.Errorf("отказ не должен печатать результат: %s", out.String())
	}
	// Журнал: только inst-v (отказ не создал inst-v2).
	out.Reset()
	errb.Reset()
	run([]string{"status", "-simulate", "-data-dir", dir}, &out, &errb)
	if !strings.Contains(out.String(), `"install_id":"inst-v"`) || strings.Contains(out.String(), "inst-v2") {
		t.Errorf("журнал после отказа: %s", out.String())
	}
}

// TestPhaseHInstallRollback — фаза H end-to-end: реальная смена бинарников
// комплекта (cmdInstallReal: backup→switch→verify) и возврат (cmdRollbackReal)
// на временном каталоге; A → B → A.
func TestPhaseHInstallRollback(t *testing.T) {
	suffix := kit.Suffix(runtime.GOOS)
	kitDir := t.TempDir()
	candDir := t.TempDir()
	dataDir := t.TempDir()
	writeBin := func(dir, name, content string) {
		if err := os.WriteFile(filepath.Join(dir, name+suffix), []byte(content), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// A: текущий комплект.
	for _, name := range kit.Programs {
		writeBin(kitDir, name, "old-"+name)
	}
	// B: кандидат.
	for _, name := range kit.Programs {
		writeBin(candDir, name, "new-"+name)
	}
	// Тестовая цепочка ключей + подписанные метаданные.
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	rootDir := filepath.Join(dataDir, "updates")
	if err := os.MkdirAll(rootDir, 0o755); err != nil {
		t.Fatal(err)
	}
	rootRaw, _ := json.Marshal(map[string]string{verify.KeyID(pub): base64.StdEncoding.EncodeToString(pub)})
	if err := os.WriteFile(filepath.Join(rootDir, "root.json"), rootRaw, 0o600); err != nil {
		t.Fatal(err)
	}
	md := verify.Metadata{
		Version: "2.0.0", PayloadHash: "0000000000000000000000000000000000000000000000000000000000000000",
		PayloadSize: 4, MinAPI: 1, Timestamp: time.Now().Unix(), Nonce: "nonce-h",
		KeyID: verify.KeyID(pub), Files: []string{"bin/app"},
	}
	metaRaw, err := verify.Sign(priv, md)
	if err != nil {
		t.Fatal(err)
	}
	metaPath := filepath.Join(dataDir, "meta.json")
	if err := os.WriteFile(metaPath, metaRaw, 0o600); err != nil {
		t.Fatal(err)
	}
	readBin := func(dir, name string) string {
		data, err := os.ReadFile(filepath.Join(dir, name+suffix))
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	// Установка B (фаза H, не simulate).
	var out, errb bytes.Buffer
	code := run([]string{"install", "-data-dir", dataDir, "-install-id", "inst-h", "-version", "2.0.0",
		"-kit-dir", kitDir, "-candidate-dir", candDir, "-meta", metaPath}, &out, &errb)
	if code != 0 {
		t.Fatalf("install (фаза H): код = %d, stderr = %s", code, errb.String())
	}
	if !strings.Contains(out.String(), `"phase":"committed"`) {
		t.Fatalf("install = %s", out.String())
	}
	for _, name := range kit.Programs {
		if got := readBin(kitDir, name); got != "new-"+name {
			t.Errorf("комплект %s = %q, хотим new-%s", name, got, name)
		}
	}
	// Возврат к A (фаза H).
	out.Reset()
	errb.Reset()
	code = run([]string{"rollback", "-data-dir", dataDir, "-install-id", "inst-h", "-kit-dir", kitDir}, &out, &errb)
	if code != 0 || !strings.Contains(out.String(), `"rolled_back":true`) {
		t.Fatalf("rollback (фаза H): код = %d, out = %s, stderr = %s", code, out.String(), errb.String())
	}
	for _, name := range kit.Programs {
		if got := readBin(kitDir, name); got != "old-"+name {
			t.Errorf("после возврата %s = %q, хотим old-%s", name, got, name)
		}
	}
}

func TestNoFalseInstallation(t *testing.T) {
	// Фаза H: install/rollback без -kit-dir — ошибка аргументов (код 2),
	// без ложной установки и без изменений профиля.
	d := t.TempDir()
	for _, verb := range []string{"install", "rollback"} {
		var out, err bytes.Buffer
		if run([]string{verb, "-data-dir", d, "-install-id", "a", "-version", "1"}, &out, &err) != 2 || out.Len() != 0 {
			t.Fatalf("unexpected success: %s", out.String())
		}
	}
	if entries, err := os.ReadDir(d); err != nil || len(entries) != 0 {
		t.Fatal("unexpected profile changes")
	}
}
