package engine

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type echoTransport struct{}

func (echoTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	io.Copy(io.Discard, r.Body)
	r.Body.Close()
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("answer"))}, nil
}
func TestPrivateTraffic(t *testing.T) {
	m := &meteredTransport{base: echoTransport{}}
	resp, e := m.RoundTrip(httptest.NewRequest("POST", "/", strings.NewReader("ask")))
	if e != nil {
		t.Fatal(e)
	}
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	h := m.handler(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Fatal("forwarded local stats") }), "key", 7)
	for _, key := range []string{"", "wrong", "key"} {
		r := httptest.NewRequest("GET", MetricsPath, nil)
		r.Header.Set(MetricsHeader, key)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if key != "key" && w.Code != 404 {
			t.Fatal("stats without key")
		}
		if key == "key" && strings.TrimSpace(w.Body.String()) != "{\"Generation\":7,\"RX\":6,\"TX\":3}" {
			t.Fatal(w.Body.String())
		}
	}
}
