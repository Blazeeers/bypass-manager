package tgwsproxy

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Blazeeers/bypass-manager/internal/storage"
)

func newTestAdapter(t *testing.T) (*Adapter, string) {
	t.Helper()
	dir := t.TempDir()
	secrets := storage.NewFileSecretsStore(filepath.Join(dir, "secrets"))
	a := New(nil, secrets)
	a.SetWorkDir(filepath.Join(dir, "work"))
	if err := os.MkdirAll(a.WorkDirForTest(), 0700); err != nil {
		t.Fatal(err)
	}
	return a, dir
}

// WorkDirForTest — доступ к приватному рабочему каталогу (тесты).
func (a *Adapter) WorkDirForTest() string {
	return a.workDir
}

func TestEnsureSecret(t *testing.T) {
	a, _ := newTestAdapter(t)
	secret, err := a.EnsureSecret(context.Background())
	if err != nil {
		t.Fatalf("EnsureSecret: %v", err)
	}
	if len(secret) != 32 {
		t.Fatalf("длина секрета = %d, хотим 32 (16 байт, формат снимка 22e3bb1)", len(secret))
	}
	// Повтор — тот же секрет (создан один раз).
	again, err := a.EnsureSecret(context.Background())
	if err != nil || again != secret {
		t.Fatalf("повтор: %q %v", again, err)
	}
	// Формат: 32 hex.
	for _, c := range secret {
		if !strings.ContainsRune("0123456789abcdef", c) {
			t.Fatalf("секрет не hex: %q", secret)
		}
	}
}

func TestEnsureSecretNoStore(t *testing.T) {
	a := New(nil, nil)
	if _, err := a.EnsureSecret(context.Background()); err == nil {
		t.Fatal("без хранилища секретов должен быть отказ")
	}
}

func TestValidateSettings(t *testing.T) {
	ok := map[string]any{"host": "127.0.0.1", "port": 1443, "launch_policy": "off"}
	if err := ValidateSettings(ok); err != nil {
		t.Fatalf("валидные настройки отклонены: %v", err)
	}
	cases := []struct {
		name   string
		fields map[string]any
	}{
		{"внешний адрес", map[string]any{"host": "10.0.0.1"}},
		{"wildcard", map[string]any{"host": "0.0.0.0"}},
		{"порт 0", map[string]any{"port": 0}},
		{"порт 65536", map[string]any{"port": 65536}},
		{"неизвестное поле", map[string]any{"secret": "x"}},
		{"политика", map[string]any{"launch_policy": "maybe"}},
	}
	for _, c := range cases {
		if err := ValidateSettings(c.fields); err == nil {
			t.Errorf("%s: некорректные настройки приняты", c.name)
		}
	}
	// localhost — допустимый loopback.
	if err := ValidateSettings(map[string]any{"host": "localhost"}); err != nil {
		t.Errorf("localhost должен приниматься: %v", err)
	}
}

// TestToPort — порт из IPC: json.Number (декодер UseNumber), строка, мусор.
func TestToPort(t *testing.T) {
	if n, err := toPort(json.Number("1444")); err != nil || n != 1444 {
		t.Errorf("json.Number: n=%d err=%v", n, err)
	}
	if n, err := toPort("1445"); err != nil || n != 1445 {
		t.Errorf("string: n=%d err=%v", n, err)
	}
	if _, err := toPort(json.Number("abc")); err == nil {
		t.Error("json.Number с мусором: хотим ошибку")
	}
	if _, err := toPort(json.Number("1444.5")); err == nil {
		t.Error("нецелый json.Number: хотим ошибку")
	}
}

func TestPortConflict(t *testing.T) {
	a, _ := newTestAdapter(t)
	// Шов: порт «занят» (соединение успешно).
	a.SetDialSeam(func(network, addr string) (net.Conn, error) {
		return net.Dial("tcp", "127.0.0.1:1") // заведомо закрыт → ошибка
	})
	if a.PortConflict("127.0.0.1", 1) {
		t.Error("закрытый порт не должен считаться занятым")
	}
	// Реальный слушатель: занимаем порт и проверяем конфликт.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	a.SetDialSeam(nil)
	port := ln.Addr().(*net.TCPAddr).Port
	if !a.PortConflict("127.0.0.1", port) {
		t.Error("активный слушатель должен считаться конфликтом")
	}
}

func TestReadinessStates(t *testing.T) {
	ctx := context.Background()
	// Не установлен — unavailable.
	a, _ := newTestAdapter(t)
	rd := a.Readiness(ctx)
	if rd.State != "unavailable" {
		t.Errorf("без пакета: %q (%s)", rd.State, rd.Reason)
	}
	// Готовность: сигнал + порт отвечает (шов детекта managed).
	a2, work := newTestAdapter(t)
	a2.SetDetectOverride("managed")
	a2.SetDialSeam(func(network, addr string) (net.Conn, error) {
		return net.Dial("tcp", "127.0.0.1:1")
	})
	// Нет сигнала готовности — degraded (не final: может подтвердить позже).
	rd = a2.Readiness(ctx)
	if rd.State != "degraded" || rd.Final {
		t.Errorf("без сигнала: %q final=%v (%s)", rd.State, rd.Final, rd.Reason)
	}
	// Сигнал есть, порт не отвечает — degraded.
	if err := os.WriteFile(filepath.Join(work, "ready"), []byte("ok\n"), 0600); err != nil {
		t.Fatal(err)
	}
	rd = a2.Readiness(ctx)
	if rd.State != "degraded" {
		t.Errorf("сигнал без порта: %q (%s)", rd.State, rd.Reason)
	}
}

func TestConnectionParams(t *testing.T) {
	ctx := context.Background()
	a, _ := newTestAdapter(t)
	a.SetDetectOverride("managed")
	creds, err := a.ConnectionParams(ctx)
	if err != nil {
		t.Fatalf("ConnectionParams: %v", err)
	}
	link, _ := creds["link"].(string)
	if !strings.HasPrefix(link, "tg://proxy?server=127.0.0.1&port=1443&secret=") {
		t.Errorf("link = %q", link)
	}
	if creds["secret"] == nil || len(creds["secret"].(string)) != 32 {
		t.Errorf("secret = %v", creds["secret"])
	}
	// Не установлен — отказ.
	a2, _ := newTestAdapter(t)
	if _, err := a2.ConnectionParams(ctx); err == nil {
		t.Error("без пакета выдача параметров должна отклоняться")
	}
}

func TestDetectAlias(t *testing.T) {
	// Канонический ID и health-ключ: адаптер объявляет tg-ws-proxy;
	// отображение tgwsproxy → tg-ws-proxy проверяется в service.CanonicalID.
	a, _ := newTestAdapter(t)
	if a.ID() != ID || ID != "tg-ws-proxy" {
		t.Errorf("ID = %q", a.ID())
	}
	if AliasID != "tgwsproxy" {
		t.Errorf("AliasID = %q", AliasID)
	}
}
