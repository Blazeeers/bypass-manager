package routing

import (
	"testing"

	"github.com/Blazeeers/bypass-manager/internal/domain/servicecatalog"
)

func threePathCatalog(t *testing.T, id string) servicecatalog.Catalog {
	t.Helper()
	cat, err := servicecatalog.Compile(map[string]any{
		"version": 1,
		"groups": []any{
			map[string]any{
				"id":            id,
				"name":          "Three",
				"class":         "stream",
				"matchers":      map[string]any{"domains": []any{"three.example"}},
				"ordered_paths": []any{"zapret", "tgws", "vpn"},
				"fallback":      "vpn",
			},
		},
	})
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	return cat
}

func TestThreePathChainEvaluation(t *testing.T) {
	cat := threePathCatalog(t, "stream_three")
	cases := []struct {
		name     string
		services Services
		settings Settings
		want     string
		wantErr  string
	}{
		{"zapret_on", Services{Zapret: true, Tgws: true, VPN: true}, Settings{StreamFallback: true}, "zapret", "ok"},
		{"zapret_down_tgws_on", Services{Zapret: false, Tgws: true, VPN: true}, Settings{StreamFallback: true}, "tgws", "zapret_off"},
		{"zapret_tgws_down_vpn", Services{Zapret: false, Tgws: false, VPN: true}, Settings{StreamFallback: true}, "vpn", "zapret_off"},
		{"fallback_disabled_no_direct", Services{Zapret: false, Tgws: false, VPN: true}, Settings{StreamFallback: false}, "none", "zapret_off"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := Plan(Input{Settings: tc.settings, Services: tc.services, Catalog: cat})
			if got := d.Groups["stream_three"]; got != tc.want {
				t.Fatalf("path = %q, хотим %q (reasons=%v)", got, tc.want, d.Reasons)
			}
			if got := d.Reasons["stream_three"]; got != tc.wantErr {
				t.Fatalf("reason = %q, хотим %q", got, tc.wantErr)
			}
		})
	}
}

func TestRenameGroupDoesNotChangeDecision(t *testing.T) {
	for _, id := range []string{"stream_alpha", "stream_beta"} {
		cat := threePathCatalog(t, id)
		d := Plan(Input{Settings: Settings{StreamFallback: true}, Services: Services{Zapret: false, Tgws: false, VPN: true}, Catalog: cat})
		if d.Groups[id] != "vpn" || d.Reasons[id] != "zapret_off" {
			t.Errorf("%s: groups=%v reasons=%v", id, d.Groups, d.Reasons)
		}
	}
}
