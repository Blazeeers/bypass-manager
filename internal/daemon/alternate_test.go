package daemon

import (
	"context"
	"net"
	"net/http"
	"testing"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/storage"
)

func TestAlternateMeasuredVPN(t *testing.T) {
	ts, tlsConfig := qFixture(t, func(w http.ResponseWriter, r *http.Request) { w.Write(make([]byte, 128<<10)) })
	clk := newFakeQualityClock(time.Unix(degradeBaseUnix, 0).UTC())
	s, a := degradeSession(t, degradeSwitchAuto(t), clk.now, false)
	s.SetQualityTestAdapter(QualityTestAdapter{AllowLoopback: true, TLSConfig: tlsConfig})
	_, err := s.store.Save(func(st *storage.State) { st.Data[settingQualityTestTargets] = []any{ts.URL + "/probe.bin"} })
	if err != nil {
		t.Fatal(err)
	}
	var tags []string
	a.ConfigureExits([]AlternateExit{{ID: "B", Tag: "alt-b"}}, func(ctx context.Context, tag, addr string) (net.Conn, error) {
		tags = append(tags, tag)
		if tag == "proxy" {
			time.Sleep(150 * time.Millisecond)
		}
		return (&net.Dialer{}).DialContext(ctx, "tcp", addr)
	})
	k, ok := a.qualityKey("cdn.example:443", "proxy", false)
	if !ok {
		t.Fatal("key")
	}
	a.compareExits(context.Background(), k)
	if len(tags) != 2 || tags[0] != "proxy" || tags[1] != "alt-b" {
		t.Fatalf("probe order %v", tags)
	}
	if got := a.selectedExit("cdn.example:443", false); got != "alt-b" {
		t.Fatalf("selected %q", got)
	}
	if a.selectedExit("cdn.example:443", true) != "" || a.selectedExit("other.example:443", false) != "" {
		t.Fatal("escaped scope")
	}
	p, allowed, _ := a.PlanFlow(1, "cdn.example:443", false)
	// primary=direct: подтверждённый alt-b — первый резерв, исходный proxy
	// остаётся последним резервом (не заменяется).
	if p != "direct" || len(allowed) != 3 || allowed[0] != "direct" || allowed[1] != "alt-b" || allowed[2] != "proxy" {
		t.Fatalf("relay %s %v", p, allowed)
	}
	if p, _, _ := a.PlanFlow(2, "forced.example:443", false); p != "proxy" {
		t.Fatal(p)
	}
	a.stopComparison()
	if a.selectedExit("cdn.example:443", false) != "" {
		t.Fatal("stale comparison")
	}
	s.SetQualityTestMetered(func() bool { return true })
	a.compareExits(context.Background(), k)
	if len(tags) != 2 {
		t.Fatal("probed metered network")
	}
}
