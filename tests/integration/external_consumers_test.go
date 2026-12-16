package integration

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/client"
	"github.com/Blazeeers/bypass-manager/internal/protocol"
)

// TestExternalConsumers — F7-01: два минимальных внешних потребителя API
// (только SDK; без пакетов демона и без чтения state.json для управления).
// Потребитель A (Omarchy-подобный): рукопожатие → снимок с подпиской →
// смена профиля → задание → отмена → обрыв связи → повторный вход.
// Потребитель B (Tray-подобный): рукопожатие → узлы → настройки, параллельно.
func TestExternalConsumers(t *testing.T) {
	srv, dir := startServer(t)
	// Проба уважает отмену: задание не висит после cancel.
	srv.SetChecksRun(func(ctx context.Context, id string, task map[string]any) (map[string]any, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	})

	var wg sync.WaitGroup
	errs := make([]error, 2)

	wg.Add(1)
	go func() {
		defer wg.Done()
		c, err := client.Dial(dir)
		if err != nil {
			errs[0] = err
			return
		}
		defer c.Close()
		c.SetDeadline(time.Now().Add(15 * time.Second))
		hello, e := c.Hello("omarchy-agent", "1.0", protocol.ChannelCommands, c.Token(dir))
		if e != nil {
			errs[0] = e
			return
		}
		if hello["instance_id"] == nil {
			errs[0] = fmt.Errorf("hello без instance_id")
			return
		}
		if _, e := c.Call("state.get", nil); e != nil {
			errs[0] = e
			return
		}
		// Снимок с подпиской: событийный поток отдельным соединением.
		es, eerr := client.DialEvents(dir, 0)
		if eerr != nil {
			errs[0] = eerr
			return
		}
		defer es.Close()
		// Смена профиля.
		if _, e := c.Call("settings.patch", map[string]any{
			"operation_id":        "ext-profile",
			"expected_config_rev": json.Number("0"),
			"patch":               map[string]any{"mode": "all"},
		}); e != nil {
			errs[0] = e
			return
		}
		// Запуск задания и отмена.
		job, e := c.Call("checks.run", map[string]any{
			"operation_id": "ext-job",
			"targets":      []any{"http://127.0.0.1:1/"},
		})
		if e != nil {
			errs[0] = e
			return
		}
		jobID, _ := job["job_id"].(string)
		if jobID == "" {
			errs[0] = fmt.Errorf("checks.run без job_id")
			return
		}
		if _, e := c.Call("jobs.cancel", map[string]any{
			"operation_id": "ext-cancel",
			"job_id":       jobID,
		}); e != nil {
			errs[0] = e
			return
		}
		// Обрыв связи и повторный вход.
		c.Close()
		c2, err := client.Dial(dir)
		if err != nil {
			errs[0] = err
			return
		}
		defer c2.Close()
		c2.SetDeadline(time.Now().Add(5 * time.Second))
		if _, e := c2.Hello("omarchy-agent", "1.0", protocol.ChannelCommands, c2.Token(dir)); e != nil {
			errs[0] = e
		}
	}()

	wg.Add(1)
	go func() {
		defer wg.Done()
		c, err := client.Dial(dir)
		if err != nil {
			errs[1] = err
			return
		}
		defer c.Close()
		c.SetDeadline(time.Now().Add(15 * time.Second))
		if _, e := c.Hello("tray", "1.0", protocol.ChannelCommands, c.Token(dir)); e != nil {
			errs[1] = e
			return
		}
		if _, e := c.Call("connection.nodes", nil); e != nil {
			errs[1] = e
			return
		}
		if _, e := c.Call("settings.get", nil); e != nil {
			errs[1] = e
		}
	}()

	wg.Wait()
	for i, e := range errs {
		if e != nil {
			t.Errorf("потребитель %d: %v", i, e)
		}
	}
}

// TestExternalConsumersCompatibility — F7-01: несовместимость видна
// управляемой ошибкой; отсутствующий updater — ошибка соединения, а не демона.
func TestExternalConsumersCompatibility(t *testing.T) {
	_, dir := startServer(t)
	// Старый клиент (иная версия API) + новое ядро: API_INCOMPATIBLE.
	old, err := client.Dial(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer old.Close()
	old.SetDeadline(time.Now().Add(5 * time.Second))
	if _, e := old.Call("core.hello", map[string]any{
		"client":         "old-agent",
		"client_version": "0.1",
		"api_versions":   []any{json.Number("999")},
		"required":       []any{},
		"channel":        protocol.ChannelCommands,
		"token":          old.Token(dir),
	}); e == nil || e.Kind != protocol.KindAPIIncompatible {
		t.Errorf("старый клиент = %v, хотим API_INCOMPATIBLE", e)
	}
	// Updater отсутствует: endpoint не существует — ошибка соединения.
	if _, err := client.Dial(filepath.Join(dir, "updater")); err == nil {
		t.Error("подключение к отсутствующему updater не дало ошибки")
	}
}
