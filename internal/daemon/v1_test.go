package daemon

import (
	"context"
	"net"
	"net/http"
	"testing"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/storage"
)

// V1: решение по TCP (HTTPS) не переносится на UDP того же IP/порта.
// UDP-выход не выбирается по результату HTTPS; UDP-only узел не участвует
// в TCP-сравнении, а TCP-узел остаётся кандидатом.
func TestV1UDPNotChosenByHTTPSTTBF(t *testing.T) {
	ts, tlsConfig := qFixture(t, func(w http.ResponseWriter, r *http.Request) { w.Write(make([]byte, 128<<10)) })
	clk := newFakeQualityClock(time.Unix(degradeBaseUnix, 0).UTC())
	s, a := degradeSession(t, degradeSwitchAuto(t), clk.now, false)
	s.SetQualityTestAdapter(QualityTestAdapter{AllowLoopback: true, TLSConfig: tlsConfig})
	if _, err := s.store.Save(func(st *storage.State) {
		st.Data[settingQualityTestTargets] = []any{ts.URL + "/probe.bin"}
	}); err != nil {
		t.Fatal(err)
	}
	a.ConfigureExits([]AlternateExit{{ID: "B", Tag: "alt-b", Protocols: []string{"tcp"}}}, func(ctx context.Context, tag, addr string) (net.Conn, error) {
		if tag == "proxy" {
			time.Sleep(200 * time.Millisecond)
		}
		return (&net.Dialer{}).DialContext(ctx, "tcp", addr)
	})
	tcpKey, ok := a.qualityKey("cdn.example:443", "proxy", false)
	if !ok {
		t.Fatal("tcp key")
	}
	a.compareExits(context.Background(), tcpKey)
	if got := a.selectedExit("cdn.example:443", false); got != "alt-b" {
		t.Fatalf("TCP-выбор не состоялся: %q", got)
	}
	if got := a.selectedExit("cdn.example:443", true); got != "" {
		t.Fatalf("UDP выбран по HTTPS-результату: %q", got)
	}
	udpKey, ok := a.qualityKey("cdn.example:443", "proxy", true)
	if !ok {
		t.Fatal("udp key")
	}
	a.stopComparison()
	a.compareVPN(udpKey)
	a.alt.mu.Lock()
	_, hasUDPChoice := a.alt.choices[udpKey]
	a.alt.mu.Unlock()
	if hasUDPChoice {
		t.Fatal("compareVPN запустил HTTPS-сравнение для UDP-ключа")
	}
}
