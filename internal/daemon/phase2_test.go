package daemon

import (
	"context"
	"errors"
	"net"
	"net/http"
	"testing"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/storage"
)

// Приёмка 2: A быстрее по RTT, B быстрее по goodput, затем условия
// меняются. Победитель подтверждается фактическими байтами приёмника.
func TestPhase2SelectsFasterReceiver(t *testing.T) {
	ts, tlsConfig := qFixture(t, func(w http.ResponseWriter, r *http.Request) { w.Write(make([]byte, 128<<10)) })
	clk := newFakeQualityClock(time.Unix(degradeBaseUnix, 0).UTC())
	s, a := degradeSession(t, degradeSwitchAuto(t), clk.now, false)
	s.SetQualityTestAdapter(QualityTestAdapter{AllowLoopback: true, TLSConfig: tlsConfig})
	if _, err := s.store.Save(func(st *storage.State) {
		st.Data[settingQualityTestTargets] = []any{ts.URL + "/probe.bin"}
	}); err != nil {
		t.Fatal(err)
	}
	// A медленный (200 мс до соединения), B быстрый.
	a.ConfigureExits([]AlternateExit{{ID: "B", Tag: "alt-b"}}, func(ctx context.Context, tag, addr string) (net.Conn, error) {
		if tag == "proxy" {
			time.Sleep(200 * time.Millisecond)
		}
		return (&net.Dialer{}).DialContext(ctx, "tcp", addr)
	})
	k, ok := a.qualityKey("cdn.example:443", "proxy", false)
	if !ok {
		t.Fatal("key")
	}
	a.compareExits(context.Background(), k)
	if got := a.selectedExit("cdn.example:443", false); got != "alt-b" {
		t.Fatalf("быстрый по RTT/goodput выход не выбран: %q", got)
	}
	// Условия поменялись: теперь A быстрый, B медленный — текущий выход A
	// (тег proxy) остаётся, смены нет.
	a.stopComparison()
	a.ConfigureExits([]AlternateExit{{ID: "B", Tag: "alt-b"}}, func(ctx context.Context, tag, addr string) (net.Conn, error) {
		if tag == "alt-b" {
			time.Sleep(200 * time.Millisecond)
		}
		return (&net.Dialer{}).DialContext(ctx, "tcp", addr)
	})
	a.compareExits(context.Background(), k)
	if got := a.selectedExit("cdn.example:443", false); got != "" {
		t.Fatalf("медленный выход выбран вопреки RTT/goodput: %q", got)
	}
}

// Приёмка 2: недоступный альтернативный выход не меняет выбор.
func TestPhase2UnavailableAlternative(t *testing.T) {
	ts, tlsConfig := qFixture(t, func(w http.ResponseWriter, r *http.Request) { w.Write(make([]byte, 128<<10)) })
	clk := newFakeQualityClock(time.Unix(degradeBaseUnix, 0).UTC())
	s, a := degradeSession(t, degradeSwitchAuto(t), clk.now, false)
	s.SetQualityTestAdapter(QualityTestAdapter{AllowLoopback: true, TLSConfig: tlsConfig})
	if _, err := s.store.Save(func(st *storage.State) {
		st.Data[settingQualityTestTargets] = []any{ts.URL + "/probe.bin"}
	}); err != nil {
		t.Fatal(err)
	}
	a.ConfigureExits([]AlternateExit{{ID: "B", Tag: "alt-b"}}, func(ctx context.Context, tag, addr string) (net.Conn, error) {
		if tag == "alt-b" {
			return nil, errors.New("exit down")
		}
		return (&net.Dialer{}).DialContext(ctx, "tcp", addr)
	})
	k, _ := a.qualityKey("cdn.example:443", "proxy", false)
	a.compareExits(context.Background(), k)
	if got := a.selectedExit("cdn.example:443", false); got != "" {
		t.Fatalf("недоступный выход выбран: %q", got)
	}
	// Разрешённые пути для PlanFlow не содержат упавший выход как primary.
	p, allowed, _ := a.PlanFlow(1, "cdn.example:443", false)
	if p != "direct" || len(allowed) < 1 || allowed[0] == "alt-b" {
		t.Fatalf("PlanFlow: %s %v", p, allowed)
	}
}
