package daemon

import (
	"encoding/json"
	"sync"
	"testing"

	"github.com/Blazeeers/bypass-manager/internal/protocol"
)

// fakeConn — соединение с очередью кадров и захватом ответов (F1-05).
type fakeConn struct {
	mu     sync.Mutex
	frames [][]byte
	sent   [][]byte
}

func (c *fakeConn) Recv(n int) ([]byte, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.frames) == 0 {
		return nil, nil // соединение закрыто
	}
	f := c.frames[0]
	c.frames = c.frames[1:]
	return f, nil
}

func (c *fakeConn) Send(data []byte) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.sent = append(c.sent, data)
	return nil
}

func (c *fakeConn) Close() error { return nil }

func (c *fakeConn) responses() [][]byte {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([][]byte, len(c.sent))
	copy(out, c.sent)
	return out
}

func subscribeFrame(instanceID string) []byte {
	raw, _ := protocol.EncodeMessage(map[string]any{
		"jsonrpc": "2.0", "id": json.Number("1"),
		"method": "events.subscribe",
		"params": map[string]any{"instance_id": instanceID, "after_seq": json.Number("0")},
	})
	return raw
}

func respCode(t *testing.T, raw []byte) int {
	t.Helper()
	var resp struct {
		Error struct {
			Code int `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		t.Fatalf("разбор ответа: %v", raw)
	}
	return resp.Error.Code
}

// F1-05: endpoint обновления не рекламирует события ядра — events.subscribe
// отклоняется METHOD_NOT_FOUND; обычный демон подписку принимает.
func TestUpdaterEndpointRejectsEvents(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s.updaterOnly = true
	fc := &fakeConn{frames: [][]byte{subscribeFrame(s.instanceID)}}
	s.serveEvents(fc, protocol.NewMessageReader())
	responses := fc.responses()
	if len(responses) != 1 {
		t.Fatalf("ответов = %d, хотим 1", len(responses))
	}
	if code := respCode(t, responses[0]); code != -32601 {
		t.Errorf("код = %d, хотим -32601 (METHOD_NOT_FOUND): %s", code, responses[0])
	}
}

func TestCoreEndpointAcceptsEvents(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	fc := &fakeConn{frames: [][]byte{subscribeFrame(s.instanceID)}}
	s.serveEvents(fc, protocol.NewMessageReader())
	responses := fc.responses()
	if len(responses) != 1 {
		t.Fatalf("ответов = %d, хотим 1", len(responses))
	}
	var resp struct {
		Result map[string]any  `json:"result"`
		Error  json.RawMessage `json:"error"`
	}
	if err := json.Unmarshal(responses[0], &resp); err != nil {
		t.Fatal(err)
	}
	if len(resp.Error) > 0 {
		t.Fatalf("подписка отклонена: %s", responses[0])
	}
	if resp.Result["accepted"] != true {
		t.Errorf("accepted = %v", resp.Result["accepted"])
	}
}
