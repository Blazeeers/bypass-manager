// Package transport — транспорт IPC: прослушивание эндпоинта и приём
// соединений (Python-эталон daemon/transport.py).
//
// Платформенная абстракция:
//   - Linux — Unix-сокет в каталоге данных профиля (файл с правами 0600);
//   - Windows — TCP-loopback (127.0.0.1) со случайным портом; порт и токен
//     записываются в файл эндпоинта.
//
// Транспорт не знает о протоколе: он только принимает соединения и отдаёт
// их диспетчеру как Connection. Файл эндпоинта (endpoint.json) — точка
// входа клиента.
package transport

import (
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
)

// Connection — минимальный двусторонний канал, который отдаёт диспетчеру
// транспорт (Python-эталон: recv/send/close).
type Connection interface {
	// Recv читает до n байт; пустой срез без ошибки — соединение закрыто.
	Recv(n int) ([]byte, error)
	// Send отправляет байты (одно сообщение с завершающим LF).
	Send(data []byte) error
	Close() error
}

// Transport — прослушивание эндпоинта и приём соединений профиля.
type Transport interface {
	Start() error
	Accept() (Connection, error)
	Stop() error
	// EndpointInfo — описание эндпоинта для файла endpoint.json.
	EndpointInfo() map[string]any
}

type socketConn struct {
	conn net.Conn
}

func (c *socketConn) Recv(n int) ([]byte, error) {
	buf := make([]byte, n)
	for {
		nr, err := c.conn.Read(buf)
		if err != nil {
			if nr > 0 {
				return buf[:nr], nil
			}
			if ne, ok := err.(net.Error); ok && ne.Timeout() {
				continue
			}
			return nil, nil // закрыто
		}
		if nr > 0 {
			return buf[:nr], nil
		}
	}
}

func (c *socketConn) Send(data []byte) error {
	_, err := c.conn.Write(data)
	return err
}

func (c *socketConn) Close() error { return c.conn.Close() }

// UnixTransport — Unix-сокет (Linux): эндпоинт — файл в каталоге профиля.
type UnixTransport struct {
	dir      string
	path     string
	listener net.Listener
}

// NewUnixTransport создаёт транспорт Unix-сокета в каталоге dataDir.
func NewUnixTransport(dataDir string) *UnixTransport {
	return &UnixTransport{
		dir:  dataDir,
		path: filepath.Join(dataDir, "bypass-manager.sock"),
	}
}

func (t *UnixTransport) Start() error {
	if err := os.MkdirAll(t.dir, 0o700); err != nil {
		return err
	}
	os.Remove(t.path) // старый сокет после аварии
	ln, err := net.Listen("unix", t.path)
	if err != nil {
		return err
	}
	t.listener = ln
	// Файл сокета — только владелец (локальный IPC без чужих).
	os.Chmod(t.path, 0o600)
	return nil
}

func (t *UnixTransport) Accept() (Connection, error) {
	if t.listener == nil {
		return nil, fmt.Errorf("транспорт не запущен")
	}
	conn, err := t.listener.Accept()
	if err != nil {
		return nil, err
	}
	return &socketConn{conn: conn}, nil
}

func (t *UnixTransport) Stop() error {
	var err error
	if t.listener != nil {
		err = t.listener.Close()
		// Accept может ещё читать указатель. Закрываем сам listener.
	}
	os.Remove(t.path)
	return err
}

func (t *UnixTransport) EndpointInfo() map[string]any {
	return map[string]any{"transport": "unix", "path": t.path}
}

// TcpLoopbackTransport — TCP-loopback (Windows): случайный порт + токен.
type TcpLoopbackTransport struct {
	dir      string
	host     string
	listener net.Listener
	token    string
}

// NewTcpLoopbackTransport создаёт TCP-loopback транспорт с новым токеном.
func NewTcpLoopbackTransport(dataDir string) (*TcpLoopbackTransport, error) {
	token, err := randomToken()
	if err != nil {
		return nil, err
	}
	return &TcpLoopbackTransport{dir: dataDir, host: "127.0.0.1", token: token}, nil
}

func (t *TcpLoopbackTransport) Start() error {
	if err := os.MkdirAll(t.dir, 0o700); err != nil {
		return err
	}
	ln, err := net.Listen("tcp", t.host+":0") // случайный свободный порт
	if err != nil {
		return err
	}
	t.listener = ln
	return nil
}

func (t *TcpLoopbackTransport) Accept() (Connection, error) {
	if t.listener == nil {
		return nil, fmt.Errorf("транспорт не запущен")
	}
	conn, err := t.listener.Accept()
	if err != nil {
		return nil, err
	}
	return &socketConn{conn: conn}, nil
}

func (t *TcpLoopbackTransport) Stop() error {
	if t.listener == nil {
		return nil
	}
	err := t.listener.Close()
	// Accept может ещё читать указатель. Закрываем сам listener.
	return err
}

func (t *TcpLoopbackTransport) Port() int {
	if t.listener == nil {
		return 0
	}
	return t.listener.Addr().(*net.TCPAddr).Port
}

// Token — токен локального сеанса (клиент предъявляет его в hello).
func (t *TcpLoopbackTransport) Token() string { return t.token }

func (t *TcpLoopbackTransport) EndpointInfo() map[string]any {
	return map[string]any{
		"transport": "tcp",
		"host":      t.host,
		"port":      t.Port(),
		"token":     t.token,
	}
}

// CreateTransport выбирает транспорт под платформу: Unix-сокет (Linux)
// либо TCP-loopback (Windows).
func CreateTransport(dataDir string) (Transport, error) {
	if runtime.GOOS == "windows" {
		return NewTcpLoopbackTransport(dataDir)
	}
	return NewUnixTransport(dataDir), nil
}

// WriteEndpointFile записывает endpoint.json атомарно (временный файл +
// замена) с правами владельца — в файле есть токен TCP-loopback.
func WriteEndpointFile(dataDir string, info map[string]any) (string, error) {
	path := filepath.Join(dataDir, "endpoint.json")
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return "", err
	}
	data, err := json.MarshalIndent(info, "", "  ")
	if err != nil {
		return "", err
	}
	tmp, err := os.CreateTemp(dataDir, "endpoint.json.tmp-*.part")
	if err != nil {
		return "", err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName) // если замена не состоялась
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return "", err
	}
	if err := tmp.Close(); err != nil {
		return "", err
	}
	os.Chmod(tmpName, 0o600)
	if err := os.Rename(tmpName, path); err != nil {
		return "", err
	}
	return path, nil
}

// ReadEndpointFile читает endpoint.json; nil — демон не запущен.
func ReadEndpointFile(dataDir string) map[string]any {
	path := filepath.Join(dataDir, "endpoint.json")
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var info map[string]any
	if err := json.Unmarshal(data, &info); err != nil {
		return nil
	}
	return info
}
