package helper

import (
	"bufio"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"time"
)

// randomToken — случайный токен канала (ограничивает подключение хэлпера).
func randomToken() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// Канал связи демона с elevated-хэлпером (W2). Демон (непривилегированный)
// слушает локальный сокет 127.0.0.1 с токеном; хэлпер (запущенный повышенным
// через UAC "runas") подключается, аутентифицируется токеном и обслуживает
// операции (Serve: запрос операции → результат). Демон шлёт запросы, хэлпер —
// результаты. Токен ограничивает подключение (чужой процесс не подключится).
//
// UAC "runas" запускает detached-процесс (stdin/stdout к демону не
// подключаются), поэтому канал — сокет, адрес и токен передаются хэлперу
// аргументами запуска.

// authTimeout — предел аутентификации подключения.
const authTimeout = 5 * time.Second

// opTimeout — предел ожидания результата операции после аутентификации
// (R07.3): зависший хэлпер не держит запрос демона бесконечно. Бюджет
// покрывает фиксированные операции (TUN/служба); время на решение
// пользователя (UAC-prompt) расходуется до подключения и здесь не учитывается.
const opTimeout = 30 * time.Second

// ChannelServer — сторона демона: сокет-слушатель + токен + запросы операций.
type ChannelServer struct {
	ln     net.Listener
	token  string
	conn   net.Conn
	br     *bufio.Reader
	bw     *bufio.Writer
	closed bool
}

// NewChannelServer — слушает 127.0.0.1:0, генерирует токен.
func NewChannelServer() (*ChannelServer, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	token, err := randomToken()
	if err != nil {
		ln.Close()
		return nil, err
	}
	return &ChannelServer{ln: ln, token: token}, nil
}

// Addr — адрес сокета канала (для аргументов запуска хэлпера).
func (s *ChannelServer) Addr() string { return s.ln.Addr().String() }

// Token — токен аутентификации хэлпера.
func (s *ChannelServer) Token() string { return s.token }

// Accept ждёт подключения хэлпера и аутентифицирует токен. Один хэлпер на
// канал (повторное подключение отклоняется).
func (s *ChannelServer) Accept() error {
	s.ln.(*net.TCPListener).SetDeadline(time.Now().Add(authTimeout))
	conn, err := s.ln.Accept()
	if err != nil {
		return err
	}
	s.ln.(*net.TCPListener).SetDeadline(time.Time{})
	conn.SetDeadline(time.Now().Add(authTimeout))
	var auth struct {
		Type  string `json:"type"`
		Token string `json:"token"`
	}
	dec := json.NewDecoder(conn)
	if err := dec.Decode(&auth); err != nil {
		conn.Close()
		return fmt.Errorf("кадр аутентификации: %w", err)
	}
	if auth.Type != "auth" || auth.Token != s.token {
		conn.Close()
		return errors.New("неверный токен хэлпера")
	}
	conn.SetDeadline(time.Time{})
	s.conn = conn
	s.br = bufio.NewReader(conn)
	s.bw = bufio.NewWriter(conn)
	return nil
}

// Request отправляет запрос операции и читает результат (после Accept).
// Ожидание результата ограничено opTimeout (R07.3).
func (s *ChannelServer) Request(req Request) (Result, error) {
	if s.conn == nil {
		return Result{}, errors.New("канал не подключён")
	}
	s.conn.SetDeadline(time.Now().Add(opTimeout))
	defer s.conn.SetDeadline(time.Time{})
	req.V = ProtocolVersion
	if err := json.NewEncoder(s.bw).Encode(req); err != nil {
		return Result{}, err
	}
	if err := s.bw.Flush(); err != nil {
		return Result{}, err
	}
	var res Result
	if err := json.NewDecoder(s.br).Decode(&res); err != nil {
		return Result{}, err
	}
	return res, nil
}

// Close закрывает канал.
func (s *ChannelServer) Close() error {
	s.closed = true
	if s.conn != nil {
		s.conn.Close()
	}
	return s.ln.Close()
}

// ChannelClient — сторона хэлпера: подключение к сокету демона, аутентификация
// и обслуживание операций (Serve). Вызывается ролью helper после UAC-запуска;
// b — бэкенд операций хэлпера (Windows: SCM/wintun).
func ChannelClient(addr, token string, b Backend) error {
	conn, err := net.DialTimeout("tcp", addr, authTimeout)
	if err != nil {
		return err
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(authTimeout))
	auth := struct {
		Type  string `json:"type"`
		Token string `json:"token"`
	}{Type: "auth", Token: token}
	if err := json.NewEncoder(conn).Encode(auth); err != nil {
		return err
	}
	// Демон принимает аутентификацию и снимает предел (канал постоянный).
	conn.SetDeadline(time.Time{})
	// Обслуживание операций: запросы демона → результаты хэлпера.
	_, err = Serve(b, conn, conn)
	return err
}
