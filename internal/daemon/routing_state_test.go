package daemon

import (
	"encoding/json"
	"testing"

	"github.com/Blazeeers/bypass-manager/internal/storage"
)

// TestRoutingStateEmpty — P0.2.3: пустой профиль → форма P0 (дефолты,
// наблюдаемые «unavailable»/«unknown», группы/автоматика — пустые).
func TestRoutingStateEmpty(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	out, e := s.dispatch("routing.state", map[string]any{})
	if e != nil {
		t.Fatal(e)
	}
	if out["mode"] != "blocked" {
		t.Errorf("mode = %v, хотим blocked", out["mode"])
	}
	tun, _ := out["tun"].(map[string]any)
	if tun["desired"] != false || tun["observed"] != "unavailable" {
		t.Errorf("tun = %v", tun)
	}
	sysProxy, _ := out["system_proxy"].(map[string]any)
	if sysProxy["desired"] != true || sysProxy["observed"] != "unknown" {
		t.Errorf("system_proxy = %v", sysProxy)
	}
	services, _ := out["services"].(map[string]any)
	vpn, _ := services["vpn"].(map[string]any)
	if vpn["desired"] != "stopped" || vpn["observed"] != "stopped" {
		t.Errorf("services.vpn = %v", vpn)
	}
	for _, name := range []string{"tgws", "droute"} {
		svc, _ := services[name].(map[string]any)
		if svc["desired"] != "off" || svc["observed"] != "unavailable" {
			t.Errorf("services.%s = %v", name, svc)
		}
	}
	// Тумблер zapret (P1.2.1): desired on по умолчанию.
	if svc, _ := services["zapret"].(map[string]any); svc["desired"] != "on" {
		t.Errorf("services.zapret = %v, хотим desired=on", svc)
	}
	groups, _ := out["groups"].(map[string]any)
	for _, name := range []string{"youtube", "discord", "telegram"} {
		if groups[name] != "unknown" {
			t.Errorf("groups.%s = %v", name, groups[name])
		}
	}
	overrides, _ := out["overrides"].(map[string]any)
	for _, name := range []string{"user", "audit", "escalation", "zapret_off"} {
		if overrides[name] != 0 {
			t.Errorf("overrides.%s = %v", name, overrides[name])
		}
	}
	automation, _ := out["automation"].(map[string]any)
	if automation["state"] != "idle" {
		t.Errorf("automation = %v", automation)
	}
	if _, ok := out["event_seq"]; !ok {
		t.Errorf("event_seq отсутствует: %v", out)
	}
}

// TestRoutingStateAfterPatch — после settings.patch mode и
// system_proxy.desired меняются; vpn.desired зависит от статуса сеанса.
func TestRoutingStateAfterPatch(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, e := s.dispatch("settings.patch", map[string]any{
		"operation_id":        "op-routing-state-1",
		"patch":               map[string]any{"routing_mode": "all", "xray_system_proxy": false},
		"expected_config_rev": json.Number("0"),
	}); e != nil {
		t.Fatal(e)
	}
	out, e := s.dispatch("routing.state", map[string]any{})
	if e != nil {
		t.Fatal(e)
	}
	if out["mode"] != "all" {
		t.Errorf("mode = %v, хотим all", out["mode"])
	}
	sysProxy, _ := out["system_proxy"].(map[string]any)
	if sysProxy["desired"] != false {
		t.Errorf("system_proxy.desired = %v, хотим false", sysProxy["desired"])
	}
	// Сеанс running → vpn desired «up».
	if _, err := s.store.Save(func(st *storage.State) {
		st.Data["connection"] = map[string]any{"status": SessionRunning, "generation": 1}
	}); err != nil {
		t.Fatal(err)
	}
	out, e = s.dispatch("routing.state", map[string]any{})
	if e != nil {
		t.Fatal(e)
	}
	services, _ := out["services"].(map[string]any)
	vpn, _ := services["vpn"].(map[string]any)
	if vpn["desired"] != "up" {
		t.Errorf("services.vpn.desired = %v, хотим up", vpn["desired"])
	}
}

// TestStateGetShowsRoutingKeys — state.get показывает маршрутные ключи
// (белый список settingKey): xray_routes виден; чужие ключи — нет.
func TestStateGetShowsRoutingKeys(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, e := s.dispatch("settings.patch", map[string]any{
		"operation_id":        "op-routing-state-2",
		"patch":               map[string]any{"routing_mode": "all", "xray_routes": map[string]any{"youtube.com": "proxy"}},
		"expected_config_rev": json.Number("0"),
	}); e != nil {
		t.Fatal(e)
	}
	out, e := s.dispatch("state.get", map[string]any{})
	if e != nil {
		t.Fatal(e)
	}
	data, _ := out["data"].(map[string]any)
	if data["routing_mode"] != "all" {
		t.Errorf("state.get routing_mode = %v", data["routing_mode"])
	}
	if _, ok := data["xray_routes"]; !ok {
		t.Errorf("state.get: xray_routes не показан: %v", data)
	}
	if _, ok := data["foreign_key"]; ok {
		t.Errorf("state.get: чужой ключ просочился: %v", data)
	}
}
