package daemon

import (
	"testing"

	"github.com/Blazeeers/bypass-manager/internal/storage"
)

func TestPOL170RoutingStateAppliesSelectedOutboundTransformRegression32(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.store.Save(func(st *storage.State) {
		st.Data["automation"] = degradeSwitchAuto(t).ToMap()
		st.Data["reachability"] = map[string]any{"mode": "off"}
		st.Data["routing_profiles"] = map[string]any{"p": map[string]any{
			"policy": map[string]any{"strategies": []any{"vpn", "direct"}},
			"rules": []any{
				map[string]any{"domains": []any{"fixed-domain.example"}, "path": "vpn"},
				map[string]any{"process": "fixed.exe", "path": "vpn"},
				map[string]any{"game_port": 24901, "path": "vpn"},
				map[string]any{"domains": []any{"named.example"}, "path": "vpn", "server": "B"},
				map[string]any{"domains": []any{"fallback-domain.example"}, "path": "auto"},
				map[string]any{"domains": []any{"fallback-proc.example"}, "process": "fallback.exe", "path": "auto"},
				map[string]any{"domains": []any{"fallback-game.example"}, "game_port": 24902, "path": "auto"},
			},
		}}
		st.Data["routing_active"] = "p"
	}); err != nil {
		t.Fatal(err)
	}

	check := func(t *testing.T, mainDirect, bDirect bool) {
		t.Helper()
		s.publishExecutorOutboundCapabilities(mainDirect, map[string]bool{"B": bDirect})
		out, perr := s.dispatch("routing.state", map[string]any{})
		if perr != nil {
			t.Fatal(perr)
		}
		paths, _ := out["profile_routes"].(map[string]any)
		games, _ := out["game_routes"].(map[string]any)
		wantMainProxy := func(fixed bool) string {
			if mainDirect {
				if fixed {
					return "block"
				}
				return "direct"
			}
			return "proxy"
		}
		wantNamed := "proxy"
		if bDirect {
			wantNamed = "block"
		}
		for host, want := range map[string]string{
			"fixed-domain.example":    wantMainProxy(true),
			"named.example":           wantNamed,
			"fallback-domain.example": wantMainProxy(false),
			"fallback-proc.example":   wantMainProxy(false),
			"fallback-game.example":   wantMainProxy(false),
		} {
			if got := paths[host]; got != want {
				t.Fatalf("mainDirect=%v bDirect=%v profile_routes[%s]=%v want %s all=%v",
					mainDirect, bDirect, host, got, want, paths)
			}
		}
		for key, want := range map[string]string{
			"fixed.exe":    wantMainProxy(true),
			"24901":        wantMainProxy(true),
			"fallback.exe": wantMainProxy(false),
			"24902":        wantMainProxy(false),
		} {
			if got := games[key]; got != want {
				t.Fatalf("mainDirect=%v bDirect=%v game_routes[%s]=%v want %s all=%v",
					mainDirect, bDirect, key, got, want, games)
			}
		}
	}
	for _, tc := range []struct {
		name       string
		mainDirect bool
		bDirect    bool
	}{
		{"main-vpn/b-vpn", false, false},
		{"main-vpn/b-direct", false, true},
		{"main-direct/b-vpn", true, false},
		{"main-direct/b-direct", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) { check(t, tc.mainDirect, tc.bDirect) })
	}
	t.Run("offline-capabilities-cleared", func(t *testing.T) {
		s.publishExecutorOutboundCapabilities(false, nil)
		out, perr := s.dispatch("routing.state", map[string]any{})
		if perr != nil {
			t.Fatal(perr)
		}
		paths, _ := out["profile_routes"].(map[string]any)
		games, _ := out["game_routes"].(map[string]any)
		for host, want := range map[string]string{
			"fixed-domain.example":    "proxy",
			"named.example":           "proxy",
			"fallback-domain.example": "proxy",
			"fallback-proc.example":   "proxy",
			"fallback-game.example":   "proxy",
		} {
			if got := paths[host]; got != want {
				t.Fatalf("offline profile_routes[%s]=%v want %s", host, got, want)
			}
		}
		for _, key := range []string{"fixed.exe", "24901", "fallback.exe", "24902"} {
			if got := games[key]; got != "proxy" {
				t.Fatalf("offline game_routes[%s]=%v want proxy", key, got)
			}
		}
	})
}
