//go:build system && linux

package component

// Живой прогон двухцельной пробы наблюдателя: реальная транспортная кодовая
// база проб (headPath/DataProbePath) с двумя независимыми локальными целями и
// потоковой пробой данных через TUN-путь (socks="", источник 198.18.0.1 на
// loopback). Инфраструктурный прогон этапа 6 (стенд): движок не требуется —
// проверяется транспорт двух независимых целей и критерий данных.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func setupTunLoopback(t *testing.T) {
	t.Helper()
	added := false
	if err := exec.Command("ip", "addr", "add", "198.18.0.1/32", "dev", "lo").Run(); err == nil {
		added = true
	} else if !tunLoopbackPresent() {
		t.Skipf("не удалось добавить 198.18.0.1 на lo: %v", err)
	}
	if added {
		t.Cleanup(func() {
			_ = exec.Command("ip", "addr", "del", "198.18.0.1/32", "dev", "lo").Run()
		})
	}
}

func tunLoopbackPresent() bool {
	out, err := exec.Command("ip", "addr", "show", "lo").Output()
	return err == nil && strings.Contains(string(out), "198.18.0.1")
}

func okServer(body string) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(body))
	}))
}

// TestTwoTargetProbeTransportLive — обе независимые цели и потоковая проба
// данных отвечают через TUN-путь; обрыв одной цели и остановка данных
// обнаруживаются.
func TestTwoTargetProbeTransportLive(t *testing.T) {
	setupTunLoopback(t)
	srvA := okServer("A")
	defer srvA.Close()
	srvB := okServer("B")
	defer srvB.Close()
	srvData := okServer("payload")
	defer srvData.Close()

	n := Node{Probe: srvA.URL, Probe2: srvB.URL, DataProbe: srvData.URL}
	ctx := context.Background()
	// Обе независимые цели отвечают (HEAD через TUN-путь).
	if err := n.ProbePath(ctx, ""); err != nil {
		t.Errorf("probe A: %v", err)
	}
	if err := n.Probe2Path(ctx, ""); err != nil {
		t.Errorf("probe B: %v", err)
	}
	// Потоковая проба данных: данные текут.
	if err := n.DataProbePath(ctx, ""); err != nil {
		t.Errorf("data probe: %v", err)
	}
}

// TestTwoTargetProbeTransportFailure — обрыв одной цели и остановка потока
// данных обнаруживаются реальной транспортной кодовой базой.
func TestTwoTargetProbeTransportFailure(t *testing.T) {
	setupTunLoopback(t)
	// Цель A жива, цель B «мертва» (сервер закрыт), данные «остановлены».
	srvA := okServer("A")
	defer srvA.Close()
	deadB := okServer("B")
	deadBURL := deadB.URL
	deadB.Close() // цель B недоступна
	stallData := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		<-r.Context().Done() // обрыв потока до дедлайна пробы
	}))
	defer stallData.Close()

	n := Node{Probe: srvA.URL, Probe2: deadBURL, DataProbe: stallData.URL}
	ctx := context.Background()
	// Цель A отвечает.
	if err := n.ProbePath(ctx, ""); err != nil {
		t.Errorf("probe A (жива): %v", err)
	}
	// Цель B мертва — проба второй цели даёт ошибку (одна цель не доказывает
	// общий отказ, но её недоступность видна).
	if err := n.Probe2Path(ctx, ""); err == nil {
		t.Error("probe B (мертва): хотим ошибку")
	}
	// Поток данных остановлен — потоковая проба даёт ошибку (INC-0001-B).
	if err := n.DataProbePath(ctx, ""); err == nil {
		t.Error("data probe (обрыв): хотим ошибку")
	}
}

// TestTwoTargetProbeTransportTimeout — дедлайн пробы ограничен (2.5 с):
// зависшая цель не блокирует наблюдателя сверх лимита.
func TestTwoTargetProbeTransportTimeout(t *testing.T) {
	setupTunLoopback(t)
	hang := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(5 * time.Second) // дольше дедлайна пробы
	}))
	defer hang.Close()
	n := Node{Probe: hang.URL}
	start := time.Now()
	_ = n.ProbePath(context.Background(), "")
	if elapsed := time.Since(start); elapsed > 4*time.Second {
		t.Errorf("проба зависла на %v, хотим отказ по дедлайну ~2.5 с", elapsed)
	}
}
