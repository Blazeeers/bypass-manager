package component

// Схемное решение (этап 6): вторая независимая цель Probe2 (INC-0001-A) и
// потоковая проба данных DataProbe (INC-0001-B).

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func writeNodes(t *testing.T, dir, raw string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "nodes.json"), []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
}

// TestNodeProbe2Validation — Probe2: валидный независимый хост принимается;
// тот же хост (нет независимости) и невалидный URL — отказ; без Probe2 —
// обратная совместимость.
func TestNodeProbe2Validation(t *testing.T) {
	dir := t.TempDir()
	cases := []struct {
		raw    string
		wantOK bool
	}{
		{`{"a":{"engine":"xray","probe":"http://192.0.2.1","probe2":"http://192.0.2.2","outbound":{"protocol":"freedom"}}}`, true},
		{`{"a":{"engine":"xray","probe":"http://192.0.2.1","probe2":"http://192.0.2.1","outbound":{"protocol":"freedom"}}}`, false},
		{`{"a":{"engine":"xray","probe":"http://192.0.2.1","probe2":"ftp://192.0.2.2","outbound":{"protocol":"freedom"}}}`, false},
		{`{"a":{"engine":"xray","probe":"http://192.0.2.1","outbound":{"protocol":"freedom"}}}`, true},
	}
	for _, c := range cases {
		writeNodes(t, dir, c.raw)
		_, err := Load(dir, "a")
		if (err == nil) != c.wantOK {
			t.Errorf("%s: err=%v, хотим ok=%v", c.raw, err, c.wantOK)
		}
	}
}

// TestNodeDataProbeValidation — DataProbe: валидный URL принимается,
// невалидный — отказ.
func TestNodeDataProbeValidation(t *testing.T) {
	dir := t.TempDir()
	cases := []struct {
		raw    string
		wantOK bool
	}{
		{`{"a":{"engine":"xray","probe":"http://192.0.2.1","data_probe":"http://192.0.2.3/stream","outbound":{"protocol":"freedom"}}}`, true},
		{`{"a":{"engine":"xray","probe":"http://192.0.2.1","data_probe":"ftp://192.0.2.3","outbound":{"protocol":"freedom"}}}`, false},
		{`{"a":{"engine":"xray","probe":"http://192.0.2.1","outbound":{"protocol":"freedom"}}}`, true},
	}
	for _, c := range cases {
		writeNodes(t, dir, c.raw)
		_, err := Load(dir, "a")
		if (err == nil) != c.wantOK {
			t.Errorf("%s: err=%v, хотим ok=%v", c.raw, err, c.wantOK)
		}
	}
}

// TestNodeProbe2Target — Probe2 не меняет Target() (основная цель) и
// валидируется для TUN (IPv4 назначения).
func TestNodeProbe2Target(t *testing.T) {
	dir := t.TempDir()
	writeNodes(t, dir, `{"a":{"engine":"xray","probe":"http://192.0.2.1","probe2":"http://192.0.2.2","outbound":{"protocol":"freedom"}}}`)
	n, err := Load(dir, "a")
	if err != nil {
		t.Fatal(err)
	}
	if n.Target() != "192.0.2.1" {
		t.Errorf("Target = %q, хотим основную цель 192.0.2.1", n.Target())
	}
	// TUN: probe2 должен быть IPv4 назначения.
	writeNodes(t, dir, `{"a":{"engine":"xray","probe":"http://192.0.2.1","probe2":"http://example.com","tun":true,"outbound":{"protocol":"freedom"}}}`)
	if _, err := Load(dir, "a"); err == nil {
		t.Error("TUN probe2 не-IPv4: хотим отказ")
	}
}

// M01: тот же вариант наблюдателя с настоящим разбором Node — без probe2,
// но с data_probe: одиночная цель привязана, вторая нет, критерий данных
// настроен (наблюдатель обязан опрашивать его в обоих режимах).
func TestNodeSingleTargetWithDataProbe(t *testing.T) {
	dir := t.TempDir()
	writeNodes(t, dir, `{"a":{"engine":"sing-box","probe":"http://192.0.2.1","data_probe":"http://192.0.2.3/stream","outbound":{"type":"direct"}}}`)
	n, err := Load(dir, "a")
	if err != nil {
		t.Fatal(err)
	}
	if n.Probe2 != "" {
		t.Errorf("Probe2 = %q, хотим пустую (вторая цель не привязана)", n.Probe2)
	}
	if n.DataProbe == "" {
		t.Error("DataProbe пуст: критерий данных не разобран")
	}
	if n.Target() != "192.0.2.1" {
		t.Errorf("Target = %q, хотим основную цель", n.Target())
	}
}

// TestReadExpectedData — потоковая проба: данные текут → ok; пустое тело и
// обрыв потока (дедлайн) → ошибка.
func TestReadExpectedData(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	client := &http.Client{Timeout: 0}

	// Данные текут.
	srvOK := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("payload"))
	}))
	defer srvOK.Close()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srvOK.URL, nil)
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if err := readExpectedData(resp); err != nil {
		t.Errorf("данные текут: %v", err)
	}
	resp.Body.Close()

	// Пустое тело.
	srvEmpty := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer srvEmpty.Close()
	req, _ = http.NewRequestWithContext(ctx, http.MethodGet, srvEmpty.URL, nil)
	resp, err = client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if err := readExpectedData(resp); err == nil {
		t.Error("пустое тело: хотим ошибку")
	}
	resp.Body.Close()

	// Обрыв потока: заголовки получены, тело молчит дольше дедлайна.
	srvStall := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		<-r.Context().Done() // ждём отмены клиента (дедлайн)
	}))
	defer srvStall.Close()
	req, _ = http.NewRequestWithContext(ctx, http.MethodGet, srvStall.URL, nil)
	resp, err = client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if err := readExpectedData(resp); err == nil {
		t.Error("обрыв потока: хотим ошибку")
	}
	resp.Body.Close()
}
