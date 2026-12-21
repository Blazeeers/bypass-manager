package daemon

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	domainreach "github.com/Blazeeers/bypass-manager/internal/domain/reachability"
	"github.com/Blazeeers/bypass-manager/internal/storage"
)

// setReachabilitySettings — запись объекта reachability в состояние теста.
func setReachabilitySettings(t *testing.T, s *Server, mode string) {
	t.Helper()
	_, err := s.store.Save(func(st *storage.State) {
		st.Data["reachability"] = map[string]any{
			"mode": mode, "persist": true, "active_checks": "configured",
			"max_entries": 8192, "probe_workers": 2, "probes_per_minute": 12,
			"udp_idle_seconds": 120, "prefer_direct": true,
		}
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestReachabilityStatusEmptyIsOff(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	out, e := s.dispatch("reachability.status", map[string]any{})
	if e != nil {
		t.Fatal(e)
	}
	if out["mode"] != "off" || out["effective_mode"] != "off" {
		t.Errorf("пустой профиль должен давать off, получено mode=%v effective=%v", out["mode"], out["effective_mode"])
	}
	caps, _ := out["capabilities"].(map[string]any)
	if caps["tcp"] != false {
		t.Error("в режиме off capabilities.tcp должен быть false")
	}
}

func TestReachabilityStatusProfiles(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	setReachabilitySettings(t, s, "profiles")
	out, e := s.dispatch("reachability.status", map[string]any{})
	if e != nil {
		t.Fatal(e)
	}
	if out["mode"] != "profiles" || out["effective_mode"] != "off" {
		t.Errorf("ожидался profiles/off до запуска, получено %v/%v", out["mode"], out["effective_mode"])
	}
	caps, _ := out["capabilities"].(map[string]any)
	if caps["udp"] != false {
		t.Error("UDP не реализован в этой версии — capabilities.udp должен быть false")
	}
}

func TestReachabilityExplain(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	setReachabilitySettings(t, s, "profiles")
	out, e := s.dispatch("reachability.explain", map[string]any{
		"host": "game.example", "port": json.Number("10830"), "transport": "tcp",
	})
	if e != nil {
		t.Fatal(e)
	}
	if out["host"] != "game.example" {
		t.Errorf("host = %v", out["host"])
	}
	// Чистое чтение: reason присутствует (unknown без координатора).
	if _, ok := out["reason"].(string); !ok {
		t.Error("reason должен быть строкой")
	}
}

func TestReachabilityExplainBadTransport(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	_, e := s.dispatch("reachability.explain", map[string]any{
		"host": "game.example", "port": json.Number("10830"), "transport": "icmp",
	})
	if e == nil {
		t.Error("невалидный transport должен отклоняться")
	}
}

func TestReachabilityExplainUnknownHostNoFabrication(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	// Невалидный хост — unknown без выдуманной диагностики.
	out, e := s.dispatch("reachability.explain", map[string]any{
		"host": "", "port": json.Number("443"), "transport": "tcp",
	})
	if e != nil {
		t.Fatal(e)
	}
	if out["reason"] != "unknown" {
		t.Errorf("неизвестный контекст должен давать unknown, получено %v", out["reason"])
	}
}

func TestReachabilityResetIdempotent(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	out, e := s.dispatch("reachability.reset", map[string]any{
		"operation_id": "reset-1", "scope": "all",
	})
	if e != nil {
		t.Fatal(e)
	}
	if out["operation_id"] != "reset-1" {
		t.Errorf("operation_id = %v", out["operation_id"])
	}
	// Повтор с тем же operation_id — идемпотентен (тот же результат).
	out2, e := s.dispatch("reachability.reset", map[string]any{
		"operation_id": "reset-1", "scope": "all",
	})
	if e != nil {
		t.Fatal(e)
	}
	if out2["operation_id"] != "reset-1" {
		t.Error("повтор должен возвращать тот же результат")
	}
}

func TestReachabilityResetRequiresOperationID(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, e := s.dispatch("reachability.reset", map[string]any{}); e == nil {
		t.Error("reset без operation_id должен отклоняться")
	}
}

func TestReachabilityCacheWriteThrough(t *testing.T) {
	dir := t.TempDir()
	s, err := NewServer(dir)
	if err != nil {
		t.Fatal(err)
	}
	key, kerr := domainreach.NewEndpointKey("n", "p", "s", domainreach.TransportTCP, "game.example", 10830)
	if kerr != nil {
		t.Fatal(kerr)
	}
	s.reachCoord.RecordEvent(key, domainreach.Event{
		Type: domainreach.EventFirstReply, Path: domainreach.PathDirect,
		Now: time.Now(), Quality: domainreach.QualityStrong,
	})
	// Подтверждённая запись → write-through в кеш (флаш при изменении).
	if _, serr := os.Stat(s.reachCache.Path()); serr != nil {
		t.Errorf("кеш должен быть записан при подтверждённом решении: %v", serr)
	}
	// Открытый адрес не должен попадать в файл кеша.
	raw, rerr := os.ReadFile(s.reachCache.Path())
	if rerr != nil {
		t.Fatal(rerr)
	}
	if len(raw) > 0 && strings.Contains(string(raw), "game.example") {
		t.Error("открытый адрес не должен сериализоваться в кеш")
	}
}

func TestReachabilityCacheLookupByKey(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	key, kerr := domainreach.NewEndpointKey("n", "p", "s", domainreach.TransportTCP, "game.example", 10830)
	if kerr != nil {
		t.Fatal(kerr)
	}
	s.reachCoord.RecordEvent(key, domainreach.Event{
		Type: domainreach.EventFirstReply, Path: domainreach.PathDirect,
		Now: time.Now(), Quality: domainreach.QualityStrong,
	})
	// Поиск по известному ключу (HMAC) возвращает подтверждённое состояние.
	state, lastGoodMS, ok := s.reachCachedRecord(key)
	if !ok || state != "direct_ok" || lastGoodMS == 0 {
		t.Errorf("поиск по ключу: ok=%v state=%q lastGood=%d", ok, state, lastGoodMS)
	}
	// Неизвестный ключ — промах.
	other, _ := domainreach.NewEndpointKey("n", "p", "s", domainreach.TransportTCP, "other.example", 443)
	if _, _, ok := s.reachCachedRecord(other); ok {
		t.Error("неизвестный ключ не должен находиться в кеше")
	}
}

func TestAdaptiveSessionDestinationsAndRestart(t *testing.T) {
	dir := t.TempDir()
	s, err := NewServer(dir)
	if err != nil {
		t.Fatal(err)
	}
	s.SetNetworkDetector(&fakeNetDetector{ssid: "test"})
	s.networkTick()
	st, err := s.store.Save(func(st *storage.State) {
		st.Data["reachability"] = map[string]any{"mode": "profiles", "active_checks": "off", "persist": true}
		st.Data["routing_profiles"] = map[string]any{"games": map[string]any{"rules": []any{map[string]any{"path": "auto", "game_port": 10830}, map[string]any{"path": "vpn", "domains": []string{"private.example"}}}}}
		st.Data["routing_active"] = "games"
	})
	if err != nil {
		t.Fatal(err)
	}
	start := func(s *Server) *AdaptiveSession {
		in, err := s.buildRoutingInput(st, initialRouting(st))
		if err != nil {
			t.Fatal(err)
		}
		a := s.newAdaptive(st, "A", in)
		if a == nil || a.sched != nil {
			t.Fatal("expected passive relay")
		}
		a.Counts = func() (int64, int64) { return 0, 0 }
		a.Ready()
		if a.match("private.example", "", 10830) != "proxy" || a.match("other.example", "", 10830) != "adaptive" {
			t.Fatal("incorrect precedence")
		}
		return a
	}
	a := start(s)
	check := func(a *AdaptiveSession, host string, udp bool, want string) {
		t.Helper()
		got, err := a.Route(host, udp)
		if err != nil || got != want {
			t.Fatalf("%s udp=%t got %q want %q err=%v", host, udp, got, want, err)
		}
	}
	const dst = "auth.example:443"
	check(a, dst, false, "direct")
	for i := 0; i < 2; i++ {
		a.ObserveAt(a.Epoch(), dst, "direct", false, false)
		a.ObserveAt(a.Epoch(), dst, "proxy", false, true)
	}
	check(a, dst, false, "proxy")
	check(a, dst, true, "direct")
	check(a, "cdn.example:443", false, "direct")
	a.Retire()
	s.reachCoord.SaveOnStop()
	other, err := NewServer(dir)
	if err != nil {
		t.Fatal(err)
	}
	other.SetNetworkDetector(&fakeNetDetector{ssid: "test"})
	next := start(other)
	defer next.Retire()
	check(next, dst, false, "proxy")
	epoch := next.Epoch()
	other.SetNetworkDetector(&fakeNetDetector{ssid: "other"})
	other.networkTick()
	next.ObserveAt(epoch, dst, "proxy", false, true)
	if other.reachCoord.Status("", 0, 0, 0).CacheSize != 1 {
		t.Fatal("old session updated new network")
	}
	check(next, dst, false, "direct")
	other.SetNetworkDetector(&fakeNetDetector{ssid: "test"})
	other.networkTick()
	if _, e := other.dispatch("reachability.reset", map[string]any{"scope": "network", "operation_id": "network-reset"}); e != nil {
		t.Fatal(e)
	}
	check(next, dst, false, "direct")
}

func TestAdaptiveSessionConfiguredOnly(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	st := &storage.State{Data: map[string]any{"reachability": map[string]any{"mode": "profiles", "persist": false}, "routing_active": "p", "routing_profiles": map[string]any{"p": map[string]any{"rules": []any{map[string]any{"path": "auto", "domains": []string{"cdn.example"}}}}}}}
	in, err := s.buildRoutingInput(st, initialRouting(st))
	if err != nil {
		t.Fatal(err)
	}
	a := s.newAdaptive(st, "A", in)
	if a == nil {
		t.Fatal("missing adaptive session")
	}
	got := make(chan string, 4)
	a.Check = func(ctx context.Context, h, p string) (bool, bool) { got <- h + "/" + p; return p == "proxy", true }
	a.Ready()
	defer a.Retire()
	a.Route("cdn.example:443", true)
	a.Route("unknown.example:443", false)
	a.Route("cdn.example:8443", false)
	for i := 0; i < 20; i++ {
		a.Route("cdn.example:443", false)
	}
	for _, expected := range []string{"cdn.example/direct", "cdn.example/proxy"} {
		select {
		case v := <-got:
			if v != expected {
				t.Fatalf("%s != %s", v, expected)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("probe timeout")
		}
	}
}
