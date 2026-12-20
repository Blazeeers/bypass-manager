package engine

import (
	"crypto/subtle"
	"encoding/json"
	"io"
	"net/http"
	"sync/atomic"
)

// Body counters cover the embedded HTTP forwarder only. Never count the
// health HEAD request, headers or traffic to the local metrics endpoint.
type Traffic struct {
	Generation int64
	RX, TX     uint64
}

const MetricsPath = "/.well-known/bypass-manager/traffic"
const MetricsHeader = "X-Bypass-Local-Stats"

type meteredTransport struct {
	base   http.RoundTripper
	rx, tx atomic.Uint64
}
type counterBody struct {
	io.ReadCloser
	counter *atomic.Uint64
}

func (b counterBody) Read(p []byte) (int, error) {
	n, e := b.ReadCloser.Read(p)
	b.counter.Add(uint64(n))
	return n, e
}
func (m *meteredTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Body != nil && r.Body != http.NoBody {
		r = r.Clone(r.Context())
		r.Body = counterBody{r.Body, &m.tx}
	}
	out, e := m.base.RoundTrip(r)
	if e == nil && out.Body != nil && out.Body != http.NoBody && out.StatusCode != http.StatusSwitchingProtocols {
		out.Body = counterBody{out.Body, &m.rx}
	}
	return out, e
}
func (m *meteredTransport) handler(next http.Handler, key string, gen int64) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token := r.Header.Get(MetricsHeader)
		r.Header.Del(MetricsHeader)
		if r.URL.Path != MetricsPath {
			next.ServeHTTP(w, r)
			return
		}
		if r.Method != "GET" || key == "" || subtle.ConstantTimeCompare([]byte(token), []byte(key)) != 1 {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(Traffic{gen, m.rx.Load(), m.tx.Load()})
	})
}
