package daemon

import (
	"context"
	"encoding/json"
	"github.com/Blazeeers/bypass-manager/internal/domain/routing"
	"github.com/Blazeeers/bypass-manager/internal/storage"
	"strconv"
	"testing"
	"time"
)

func TestRoutingProfilePatchAndPersistence(t *testing.T) {
	dir := t.TempDir()
	s, err := NewServer(dir)
	if err != nil {
		t.Fatal(err)
	}
	var patch map[string]any
	if err = json.Unmarshal([]byte(`{"routing_catalog":{"newgame":["arena.example","203.0.113.0/24"]},"routing_profiles":{"custom":{"name":"Игры","rules":[{"service":"newgame","path":"auto","game_port":10830,"process":"arena.exe"},{"service":"youtube","path":"vpn","server":"B"},{"service":"telegram","path":"tgws"}]}},"routing_active":"custom"}`), &patch); err != nil {
		t.Fatal(err)
	}
	apply := func(id string, rev int, fields map[string]any) bool {
		_, e := s.dispatch("settings.patch", map[string]any{"operation_id": id, "expected_config_rev": json.Number(strconv.Itoa(rev)), "patch": fields})
		if e != nil {
			t.Log(e.Message)
		}
		return e == nil
	}
	if !apply("create", 0, patch) {
		t.Fatal("valid profile rejected")
	}
	if apply("missing", 1, map[string]any{"routing_active": "absent"}) || apply("erase", 1, map[string]any{"routing_catalog": map[string]any{}}) {
		t.Fatal("broken references accepted")
	}
	s, err = NewServer(dir)
	if err != nil {
		t.Fatal(err)
	}
	st, err := s.store.Load()
	if err != nil {
		t.Fatal(err)
	}
	settings := routing.SettingsFrom(st.Data)
	if settings.Selection.ID != "custom" || settings.TelegramMode != "tgws" || !settings.YouTubeViaVPN {
		t.Fatal(settings)
	}
	for _, vpn := range []bool{false, true} {
		if vpn {
			s.saveLayers(routing.Layers{Audit: []routing.Override{{Domain: "arena.example", Path: routing.PathProxy, Source: routing.SourceAudit}}})
		}
		in, err := s.buildRoutingInput(st, initialRouting(st))
		if err != nil {
			t.Fatal(err)
		}
		matched := 0
		for _, r := range in.ProfileRoutes {
			if r.Target == "youtube.com" && r.Server == "B" && r.Path == "proxy" {
				matched++
			}
			if r.GamePort == 10830 || r.Process == "arena.exe" {
				if (r.Path == "proxy") != vpn {
					t.Fatal(r)
				}
				matched++
			}
		}
		if matched != 3 {
			t.Fatal(in.ProfileRoutes)
		}
	}
	if !apply("reset", 1, map[string]any{"routing_active": ""}) {
		t.Fatal("reset failed")
	}
}
func TestRoutingManagedLifecycle(t *testing.T) {
	s := newTestServer(t, "sleep")
	m := &managedService{s: s, id: testSvcID}
	ctx := context.Background()
	if err := m.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if err := m.Restart(ctx); err != nil {
		t.Fatal(err)
	}
	if !s.moduleRT.moduleRunning(testSvcID) {
		t.Fatal("not running")
	}
	if err := m.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	if s.moduleRT.moduleRunning(testSvcID) {
		t.Fatal("still running")
	}
}
func TestRoutingTGPortAndMissingModule(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s.wireRoutingModules(nil)
	if _, err = s.store.Save(func(st *storage.State) { st.Data["tgws_port"] = json.Number("15443") }); err != nil {
		t.Fatal(err)
	}
	if s.tgSettings()["port"] != 15443 {
		t.Fatal(s.tgSettings())
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err = s.tgwsController().Start(ctx); err == nil {
		t.Fatal("absent module started")
	}
	if s.servicesForPlan().Tgws {
		t.Fatal("missing service advertised")
	}
}
