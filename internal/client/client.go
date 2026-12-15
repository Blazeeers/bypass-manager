// Package client реализует подключение к локальному API через endpoint.json.
package client

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"sync"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/protocol"
	"github.com/Blazeeers/bypass-manager/internal/transport"
)

// Client — соединение с демоном.
type Client struct {
	conn    net.Conn
	reader  *protocol.MessageReader
	pending [][]byte
	mu      sync.Mutex
	nextID  int64
}

// Dial читает endpoint.json каталога данных профиля и соединяется с демоном.
// Ошибка CORE_OFFLINE-семантики: endpoint.json отсутствует → демон не запущен.
func Dial(dataDir string) (*Client, error) {
	return dialContext(context.Background(), dataDir)
}
func dialContext(ctx context.Context, dataDir string) (*Client, error) {
	var d net.Dialer
	info := transport.ReadEndpointFile(dataDir)
	if info == nil {
		return nil, fmt.Errorf("демон не запущен: нет %s",
			protocol.EndpointFilename)
	}
	var c net.Conn
	var err error
	switch info["transport"] {
	case "unix":
		path, ok := info["path"].(string)
		if !ok || path == "" {
			return nil, fmt.Errorf("нет пути Unix-сокета")
		}
		c, err = d.DialContext(ctx, "unix", path)
	case "tcp":
		host, _ := info["host"].(string)
		// JSON-разбор endpoint.json даёт port как float64.
		portF, _ := info["port"].(float64)
		c, err = d.DialContext(ctx, "tcp", net.JoinHostPort(host, fmt.Sprint(int(portF))))
	default:
		return nil, fmt.Errorf("неизвестный транспорт: %v", info["transport"])
	}
	if err != nil {
		return nil, fmt.Errorf("соединение с демоном: %w", err)
	}
	return &Client{conn: c, reader: protocol.NewMessageReader()}, nil
}

// Token — токен локального сеанса из endpoint.json (для hello), "" — нет.
func (c *Client) Token(dataDir string) string {
	info := transport.ReadEndpointFile(dataDir)
	if info == nil {
		return ""
	}
	token, _ := info["token"].(string)
	return token
}

// Close закрывает соединение.
func (c *Client) Close() error { return c.conn.Close() }

// SetDeadline устанавливает предел на чтение и запись соединения (C03.1:
// deadline на чтение и запись; истечение — ошибка в пределах вызова).
func (c *Client) SetDeadline(t time.Time) error { return c.conn.SetDeadline(t) }

// Call отправляет запрос и ждёт ответ с тем же id (однопоточное
// использование соединения).
func (c *Client) Call(method string, params map[string]any) (map[string]any, *protocol.Error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.nextID++
	id := fmt.Sprintf("%d", c.nextID)
	req := map[string]any{
		"jsonrpc": "2.0",
		"method":  method,
		"id":      id,
	}
	if params != nil {
		req["params"] = params
	}
	raw, perr := protocol.EncodeMessage(req)
	if perr != nil {
		return nil, perr
	}
	if _, err := c.conn.Write(raw); err != nil {
		return nil, transportError(err, "отправка запроса")
	}
	for {
		buf := make([]byte, 4096)
		n, err := c.conn.Read(buf)
		if err != nil || n == 0 {
			return nil, transportError(err, "соединение закрыто")
		}
		messages := c.reader.Feed(buf[:n])
		if c.reader.Overflowed() {
			return nil, protocol.NewError(protocol.KindResponseTooLarge, "ответ превышает лимит")
		}
		for i, msg := range messages {
			resp, perr := protocol.ParseMessage(msg)
			if perr != nil {
				return nil, perr
			}
			if rid, _ := resp["id"].(string); rid != id {
				continue // чужой ответ (в однопоточном режиме не ожидается)
			}
			if e, ok := resp["error"].(map[string]any); ok {
				return nil, decodeError(e)
			}
			result, _ := resp["result"].(map[string]any)
			if result == nil {
				result = map[string]any{}
			}
			if method == "events.subscribe" {
				c.pending = messages[i+1:]
			}
			return result, nil
		}
	}
}

// Hello — согласование core.hello с параметрами клиента.
func (c *Client) Hello(clientName, clientVersion, channel string, token string) (map[string]any, *protocol.Error) {
	params := map[string]any{
		"client":         clientName,
		"client_version": clientVersion,
		"api_versions":   []any{json.Number(fmt.Sprint(protocol.APIVersion))},
		"required":       []any{},
		"channel":        channel,
	}
	if token != "" {
		params["token"] = token
	}
	return c.Call("core.hello", params)
}

// transportError — транспортная ошибка соединения: истечение предела
// помечается Data{"timeout": true} (отличимо от отказа демона и от чистого
// обрыва; Q4-G05).
func transportError(err error, context string) *protocol.Error {
	if err != nil && isTimeout(err) {
		return &protocol.Error{
			Kind:    protocol.KindInternalError,
			Message: "предел времени истёк: " + context,
			Data:    map[string]any{"timeout": true},
		}
	}
	return protocol.NewError(protocol.KindInternalError, context+": "+err.Error())
}

func isTimeout(err error) bool {
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var netErr net.Error
	return errors.As(err, &netErr) && netErr.Timeout()
}

// IsTimeout — ошибка является истечением предела соединения (тайм-аут
// отличим от отказа сервера; Q4-G05).
func IsTimeout(perr *protocol.Error) bool {
	if perr == nil || perr.Data == nil {
		return false
	}
	data, ok := perr.Data.(map[string]any)
	return ok && data["timeout"] == true
}

func decodeError(e map[string]any) *protocol.Error {
	message, _ := e["message"].(string)
	kind := protocol.KindInternalError
	if data, ok := e["data"].(map[string]any); ok {
		if k, ok := data["kind"].(string); ok {
			kind = protocol.ErrorKind(k)
		}
	}
	return &protocol.Error{Kind: kind, Message: message, Data: e["data"]}
}
