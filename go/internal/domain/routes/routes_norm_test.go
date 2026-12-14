package routes

import "testing"

func TestNormaliseRoutes_V1V2(t *testing.T) {
	got := NormaliseRoutes(map[string]any{
		"example.com": "direct",
		"test.com":    map[string]any{"route": "PROXY", "server": " srv1 "},
	})
	if len(got) != 2 {
		t.Fatalf("entries = %d, хотим 2: %v", len(got), got)
	}
	byDomain := map[string]RouteEntry{}
	for _, e := range got {
		byDomain[e.Domain] = e
	}
	if e := byDomain["example.com"]; e.Route != "direct" || e.Server != "" {
		t.Errorf("example.com: %+v", e)
	}
	if e := byDomain["test.com"]; e.Route != "proxy" || e.Server != "srv1" {
		t.Errorf("test.com: %+v", e)
	}
}

func TestNormaliseRoutes_ConflictDirectWins(t *testing.T) {
	// Оба имени нормализуются в a.com: direct сильнее.
	got := NormaliseRoutes(map[string]any{
		"a.com":      "proxy",
		"www.a.com.": "direct",
	})
	if len(got) != 1 {
		t.Fatalf("entries = %d, хотим 1: %v", len(got), got)
	}
	if got[0].Route != "direct" {
		t.Errorf("route = %q, хотим direct", got[0].Route)
	}
	// Обратный порядок: direct записан первым — proxy не заменяет.
	got = NormaliseRoutes(map[string]any{
		"a.com":      "direct",
		"www.a.com.": "proxy",
	})
	if len(got) != 1 || got[0].Route != "direct" {
		t.Errorf("direct должен побеждать в любом порядке: %v", got)
	}
}

func TestNormaliseRoutes_JunkAndWrapper(t *testing.T) {
	got := NormaliseRoutes(map[string]any{
		"a.com": "block",  // неизвестный маршрут — пропуск
		"b.com": 42,       // мусор — пропуск
		"c.com": "",       // пустая строка — пропуск
	})
	if len(got) != 0 {
		t.Errorf("мусор не должен становиться правилом: %v", got)
	}
	got = NormaliseRoutes(map[string]any{
		"xray_routes": map[string]any{"a.com": "direct"},
	})
	if len(got) != 1 || got[0].Domain != "a.com" || got[0].Route != "direct" {
		t.Errorf("обёртка xray_routes: %v", got)
	}
	if NormaliseRoutes(nil) != nil {
		t.Error("nil — пустой результат")
	}
}

func TestNormaliseRoutes_ServerDroppedForDirect(t *testing.T) {
	got := NormaliseRoutes(map[string]any{
		"a.com": map[string]any{"route": "direct", "server": "srv"},
		"b.com": map[string]any{"route": "proxy", "server": 42},
	})
	byDomain := map[string]RouteEntry{}
	for _, e := range got {
		byDomain[e.Domain] = e
	}
	if e := byDomain["a.com"]; e.Server != "" {
		t.Errorf("у direct сервер отбрасывается: %+v", e)
	}
	if e := byDomain["b.com"]; e.Server != "" {
		t.Errorf("не-строка server = отсутствие сервера: %+v", e)
	}
}