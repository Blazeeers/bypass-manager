//go:build integration

package integration

import (
	"sync"
	"testing"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/client"
	"github.com/Blazeeers/bypass-manager/internal/kernel/stats"
)

// fakeStatsSource — источник измерений с монотонно растущими счётчиками.
type fakeStatsSource struct {
	mu  sync.Mutex
	seq int64
	rx  uint64
}

func (f *fakeStatsSource) ReadStats() (stats.Measurement, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.seq++
	f.rx += 1000
	return stats.Measurement{
		Source: "linux_tun", Scope: stats.ScopeInterface, Generation: 1,
		Seq: f.seq, TimeMS: time.Now().UnixMilli(), DurationMS: 1000,
		RX: f.rx, TX: f.rx / 2,
	}, true
}

// TestStatsStreamPush — клиент подписывается через настоящий API событий и
// получает изменение показаний без постоянного опроса core.health.
func TestStatsStreamPush(t *testing.T) {
	srv, dir := startServer(t)
	srv.SetStatsSource(&fakeStatsSource{})
	es, err := client.ResumeStats(dir, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	defer es.Close()
	// Событие статистики приходит без вызова core.health.
	deadline := time.After(4 * time.Second)
	for {
		select {
		case params, ok := <-es.Events():
			if !ok {
				t.Fatal("поток событий закрыт")
			}
			if topic, _ := params["topic"].(string); topic == "stats.updated" {
				data, _ := params["data"].(map[string]any)
				if data["source"] != "linux_tun" || data["scope"] != "interface" {
					t.Errorf("источник/область = %v", data)
				}
				if data["seq"] == nil || data["rx_bytes"] == nil {
					t.Errorf("метрики отсутствуют: %v", data)
				}
				if data["valid"] == false && data["seq"] != nil {
					// Первая точка может быть с неизвестной дельтой — допустимо.
					_ = data
				}
				return
			}
		case <-deadline:
			t.Fatal("событие stats.updated не получено без опроса core.health")
		}
	}
}

// TestStatsStreamTwoSubscribers — два подписчика получают поток статистики.
func TestStatsStreamTwoSubscribers(t *testing.T) {
	srv, dir := startServer(t)
	srv.SetStatsSource(&fakeStatsSource{})
	es1, err := client.ResumeStats(dir, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	defer es1.Close()
	es2, err := client.ResumeStats(dir, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	defer es2.Close()
	for _, es := range []*client.EventStream{es1, es2} {
		deadline := time.After(4 * time.Second)
		got := false
		for !got {
			select {
			case params, ok := <-es.Events():
				if !ok {
					t.Fatal("поток закрыт")
				}
				if topic, _ := params["topic"].(string); topic == "stats.updated" {
					got = true
				}
			case <-deadline:
				t.Fatal("stats.updated не получен")
			}
		}
	}
}

// TestStatsStreamNoSourceNoPolling — минимальный профиль без источника:
// подписка не запускает активный опрос (событий статистики нет).
func TestStatsStreamNoSourceNoPolling(t *testing.T) {
	_, dir := startServer(t)
	// Источник не задан — сборщик не запускается.
	es, err := client.ResumeStats(dir, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	defer es.Close()
	deadline := time.After(2500 * time.Millisecond)
	for {
		select {
		case params, ok := <-es.Events():
			if !ok {
				return
			}
			if topic, _ := params["topic"].(string); topic == "stats.updated" {
				t.Fatal("событие статистики без источника (активный опрос)")
			}
		case <-deadline:
			return // событий статистики нет — опроса нет
		}
	}
}

func TestStatsDoesNotPollLegacySubscribers(t *testing.T) {
	srv, dir := startServer(t)
	src := &fakeStatsSource{}
	srv.SetStatsSource(src)
	legacy, err := client.DialEvents(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer legacy.Close()
	time.Sleep(1100 * time.Millisecond)
	src.mu.Lock()
	seq := src.seq
	src.mu.Unlock()
	if seq != 0 {
		t.Fatal("legacy stream started collector")
	}
	statsClient, err := client.ResumeStats(dir, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	defer statsClient.Close()
	select {
	case msg := <-statsClient.Events():
		if msg["topic"] != "stats.updated" {
			t.Fatal("missing initial measurement")
		}
	case <-time.After(4 * time.Second):
		t.Fatal("missing statistics")
	}
	select {
	case msg := <-legacy.Events():
		if msg["topic"] == "stats.updated" {
			t.Fatal("legacy subscriber received statistics")
		}
	case <-time.After(200 * time.Millisecond):
	}
}
