package daemon

import (
	"encoding/json"
	"testing"

	"github.com/Blazeeers/bypass-manager/internal/protocol"
	"github.com/Blazeeers/bypass-manager/internal/storage"
)

func TestValidateParams(t *testing.T) {
	tests := []struct {
		name   string
		method string
		params map[string]any
		ok     bool
	}{
		{
			"hello полный", "core.hello",
			map[string]any{
				"client": "t", "client_version": "1",
				"api_versions": []any{json.Number("1")},
				"required":     []any{}, "channel": "commands",
			}, true,
		},
		{
			"hello без обязательного", "core.hello",
			map[string]any{"client": "t"}, false,
		},
		{
			"hello неизвестное поле", "core.hello",
			map[string]any{
				"client": "t", "client_version": "1",
				"api_versions": []any{json.Number("1")},
				"required":     []any{}, "channel": "commands", "extra": 1,
			}, false,
		},
		{
			"hello enum channel", "core.hello",
			map[string]any{
				"client": "t", "client_version": "1",
				"api_versions": []any{json.Number("1")},
				"required":     []any{}, "channel": "other",
			}, false,
		},
		{
			"hello api_versions не массив чисел", "core.hello",
			map[string]any{
				"client": "t", "client_version": "1",
				"api_versions": []any{"x"},
				"required":     []any{}, "channel": "commands",
			}, false,
		},
		{"health без параметров", "core.health", map[string]any{}, true},
		{"state.get без параметров", "state.get", map[string]any{}, true},
		{"неизвестный метод", "nope", map[string]any{}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := ValidateParams(tt.method, tt.params)
			if tt.ok && err != nil {
				t.Errorf("ожидали успех, получили %v", err)
			}
			if !tt.ok && err == nil {
				t.Error("ожидали ошибку")
			}
		})
	}
}

func TestCapabilitiesFor(t *testing.T) {
	// Доступные возможности (FEATURE_UNAVAILABLE не объявляются — фаза H).
	caps := CapabilitiesFor("core")
	want := []string{"catalog", "checks", "connection.control", "connection.read", "connection.select", "droute", "events", "health", "jobs", "migration", "modules", "networks", "panic", "profiles", "routes", "routing", "settings", "state.read", "subscription", "tgws", "transfer", "update", "zapret"}
	if len(caps) != len(want) {
		t.Fatalf("capabilities = %v, хотим %v", caps, want)
	}
	for i := range want {
		if caps[i] != want[i] {
			t.Errorf("capabilities[%d] = %s, хотим %s", i, caps[i], want[i])
		}
	}
	if caps := CapabilitiesFor("updater"); len(caps) != 0 {
		t.Errorf("updater capabilities = %v", caps)
	}
}

// Фаза H: updater.install/rollback подключены к kit-адаптеру (больше не
// FEATURE_UNAVAILABLE). Пустые параметры — валидация контракта (INVALID_PARAMS),
// метод доступен. Управление сеансом подключено в Q4-H04/H05.
func TestFeatureUnavailable(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatalf("server: %v", err)
	}
	for _, m := range []string{"updater.install", "updater.rollback"} {
		_, perr := s.dispatch(m, map[string]any{})
		if perr == nil || perr.Kind != protocol.KindInvalidParams {
			t.Errorf("%s с пустыми параметрами = %v, хотим INVALID_PARAMS (метод доступен)", m, perr)
		}
	}
}

func TestHandleHelloToken(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatalf("server: %v", err)
	}
	s.token = "секрет"
	params := map[string]any{
		"client": "t", "client_version": "1",
		"api_versions": []any{json.Number("1")},
		"required":     []any{}, "channel": "commands",
	}
	_, perr := s.handleHello(params)
	if perr == nil || perr.Kind != protocol.KindPermissionDenied {
		t.Errorf("без токена = %v, хотим PERMISSION_DENIED", perr)
	}
	params["token"] = "секрет"
	res, perr := s.handleHello(params)
	if perr != nil {
		t.Fatalf("с токеном: %v", perr)
	}
	if res["mode"] != "ready" || res["api_version"] != 1 {
		t.Errorf("ответ = %v", res)
	}
}

// TestHelloCapabilitiesReadiness — capabilities в hello отражают готовность
// исполнителей: объявляются только возможности реализованных методов
// (гейт IsFeatureUnavailable), требуемая клиентом возможность сверяется
// (Q4-G06).
func TestHelloCapabilitiesReadiness(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	params := map[string]any{
		"client": "t", "client_version": "1",
		"api_versions": []any{json.Number("1")},
		"required":     []any{}, "channel": "commands",
	}
	res, perr := s.handleHello(params)
	if perr != nil {
		t.Fatal(perr)
	}
	caps, _ := res["capabilities"].([]string)
	want := []string{}
	for _, c := range CapabilitiesFor("core") {
		if c != "connection.control" && c != "panic" {
			want = append(want, c)
		}
	}
	if len(caps) != len(want) {
		t.Fatalf("capabilities = %v, хотим %v", caps, want)
	}
	for i := range want {
		if caps[i] != want[i] {
			t.Errorf("capabilities[%d] = %s, хотим %s", i, caps[i], want[i])
		}
	}
	// Требуемая готовая возможность согласуется.
	params["required"] = []any{"checks"}
	if _, perr := s.handleHello(params); perr != nil {
		t.Errorf("required=[checks]: %v", perr)
	}
	// Требуемая неподключённая возможность — API_INCOMPATIBLE.
	params["required"] = []any{"connection.control", "ghost.capability"}
	_, perr = s.handleHello(params)
	if perr == nil || perr.Kind != protocol.KindAPIIncompatible {
		t.Errorf("required без исполнителя = %v, хотим API_INCOMPATIBLE", perr)
	}
}

func TestHandleHelloApiIncompatible(t *testing.T) {
	s, _ := NewServer(t.TempDir())
	params := map[string]any{
		"client": "t", "client_version": "1",
		"api_versions": []any{json.Number("2")},
		"required":     []any{}, "channel": "commands",
	}
	_, perr := s.handleHello(params)
	if perr == nil || perr.Kind != protocol.KindAPIIncompatible {
		t.Errorf("api_versions=[2] = %v, хотим API_INCOMPATIBLE", perr)
	}
	// Недостающая возможность (не объявлена реестром).
	params["api_versions"] = []any{json.Number("1")}
	params["required"] = []any{"ghost.capability"}
	_, perr = s.handleHello(params)
	if perr == nil || perr.Kind != protocol.KindAPIIncompatible {
		t.Errorf("required без исполнителя = %v, хотим API_INCOMPATIBLE", perr)
	}
}

func TestHandleHealthAndState(t *testing.T) {
	dir := t.TempDir()
	s, _ := NewServer(dir)
	// Надзор не запущен (Start не вызывался): worker не готов — честный
	// degraded; готовность хранилища при этом истинна.
	res, perr := s.handleHealth()
	if perr != nil || res["status"] != "degraded" {
		t.Fatalf("health = %v, %v", res, perr)
	}
	readiness, _ := res["readiness"].(map[string]any)
	if readiness["storage"] != true || readiness["worker"] != false {
		t.Errorf("readiness = %v", readiness)
	}
	// Состояние пусто: ревизия 0.
	res, perr = s.handleStateGet()
	if perr != nil || res["revision"] != 0 {
		t.Fatalf("state.get = %v, %v", res, perr)
	}
	// Сохраняем состояние и читаем обратно.
	if _, err := s.store.Save(func(st *storage.State) {
		st.Data["profile"] = "main"
	}); err != nil {
		t.Fatalf("save: %v", err)
	}
	res, perr = s.handleStateGet()
	if perr != nil || res["revision"] != 1 || res["data"].(map[string]any)["profile"] != "main" {
		t.Errorf("state.get после save = %v, %v", res, perr)
	}
}

func TestDispatchUnknown(t *testing.T) {
	s, _ := NewServer(t.TempDir())
	_, perr := s.dispatch("core.nope", map[string]any{})
	if perr == nil || perr.Kind != protocol.KindMethodNotFound {
		t.Errorf("dispatch = %v, хотим METHOD_NOT_FOUND", perr)
	}
}
