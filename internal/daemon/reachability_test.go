package daemon

import (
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
