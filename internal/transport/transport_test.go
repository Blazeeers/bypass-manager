package transport

import (
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"testing"
)

func TestEndpointFileRoundTrip(t *testing.T) {
	dir := t.TempDir()
	info := map[string]any{"transport": "tcp", "host": "127.0.0.1", "port": 1234, "token": "abc"}
	path, err := WriteEndpointFile(dir, info)
	if err != nil {
		t.Fatalf("write: %v", err)
	}
	if filepath.Base(path) != "endpoint.json" {
		t.Errorf("имя файла = %q", path)
	}
	got := ReadEndpointFile(dir)
	if got == nil {
		t.Fatal("read вернул nil")
	}
	if got["token"] != "abc" {
		t.Errorf("token = %v", got["token"])
	}
	// Нет файла — демон не запущен.
	if ReadEndpointFile(t.TempDir()) != nil {
		t.Error("пустой каталог должен давать nil")
	}
	// Битый JSON — nil.
	os.WriteFile(filepath.Join(dir, "endpoint.json"), []byte("{"), 0o600)
	if ReadEndpointFile(dir) != nil {
		t.Error("битый JSON должен давать nil")
	}
}

// TestEndpointFilePermissionsPOSIX — токен endpoint.json доступен только
// владельцу (модель прав POSIX; Q4-D06). На Windows права ACL не
// эмулируются chmod'ом — проверка пропускается.
func TestEndpointFilePermissionsPOSIX(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("модель прав POSIX не применима к Windows")
	}
	dir := t.TempDir()
	if _, err := WriteEndpointFile(dir, map[string]any{
		"transport": "tcp", "host": "127.0.0.1", "port": 1, "token": "t",
	}); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(filepath.Join(dir, "endpoint.json"))
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Errorf("права endpoint.json = %v, хотим 0600", fi.Mode().Perm())
	}
}

func TestCreateTransportPlatform(t *testing.T) {
	dir := t.TempDir()
	tr, err := CreateTransport(dir)
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if err := tr.Start(); err != nil {
		t.Fatalf("start: %v", err)
	}
	defer tr.Stop()
	info := tr.EndpointInfo()
	switch info["transport"] {
	case "unix":
		if _, err := os.Stat(info["path"].(string)); err != nil {
			t.Errorf("файл сокета отсутствует: %v", err)
		}
	case "tcp":
		port, ok := info["port"].(int)
		if !ok || port == 0 {
			t.Errorf("порт = %v", info["port"])
		}
		if info["token"] == nil || info["token"] == "" {
			t.Error("токен пуст")
		}
	default:
		t.Errorf("неизвестный транспорт: %v", info)
	}
}

func TestTransportExchange(t *testing.T) {
	dir := t.TempDir()
	tr, err := CreateTransport(dir)
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if err := tr.Start(); err != nil {
		t.Fatalf("start: %v", err)
	}
	defer tr.Stop()

	done := make(chan error, 1)
	go func() {
		conn, err := tr.Accept()
		if err != nil {
			done <- err
			return
		}
		defer conn.Close()
		buf, err := conn.Recv(4096)
		if err != nil {
			done <- err
			return
		}
		if string(buf) != "ping\n" {
			done <- errBadMsg(string(buf))
			return
		}
		done <- conn.Send([]byte("pong\n"))
	}()

	conn, err := dialTransport(tr, dir)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.Close()
	if err := conn.Send([]byte("ping\n")); err != nil {
		t.Fatalf("send: %v", err)
	}
	buf, err := conn.Recv(4096)
	if err != nil {
		t.Fatalf("recv: %v", err)
	}
	if string(buf) != "pong\n" {
		t.Errorf("ответ = %q", buf)
	}
	if err := <-done; err != nil {
		t.Errorf("серверная сторона: %v", err)
	}
}

type errBadMsg string

func (e errBadMsg) Error() string { return "неожиданное сообщение: " + string(e) }

func TestProfileLock(t *testing.T) {
	dir := t.TempDir()
	first := NewProfileLock(dir)
	if err := first.Acquire(); err != nil {
		t.Fatalf("первый захват: %v", err)
	}
	defer first.Release()
	if !first.Acquired() {
		t.Error("блокировка не помечена захваченной")
	}
	second := NewProfileLock(dir)
	if err := second.Acquire(); err != ErrProfileBusy {
		t.Errorf("второй захват = %v, хотим ErrProfileBusy", err)
	}
	first.Release()
	if err := second.Acquire(); err != nil {
		t.Errorf("захват после освобождения: %v", err)
	}
	second.Release()
	if second.Acquired() {
		t.Error("после Release блокировка должна быть свободна")
	}
}

func dialTransport(tr Transport, dir string) (Connection, error) {
	info := tr.EndpointInfo()
	var c net.Conn
	var err error
	switch info["transport"] {
	case "unix":
		c, err = net.Dial("unix", info["path"].(string))
	default:
		host := info["host"].(string)
		port := info["port"].(int)
		c, err = net.Dial("tcp", net.JoinHostPort(host, strconv.Itoa(port)))
	}
	if err != nil {
		return nil, err
	}
	return &socketConn{conn: c}, nil
}
