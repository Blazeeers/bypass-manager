package routing

import (
	"testing"

	"github.com/Blazeeers/bypass-manager/internal/domain/servicecatalog"
)

func mustCatalog(t *testing.T, raw any) servicecatalog.Catalog {
	t.Helper()
	cat, err := servicecatalog.Compile(raw)
	if err != nil {
		t.Fatal(err)
	}
	return cat
}

func TestPlanCatalogBuiltinDemoAndStreams(t *testing.T) {
	d := Plan(Input{Services: Services{Zapret: true}})
	if d.Groups["youtube"] != "zapret" || d.Groups["discord"] != "zapret" || d.Groups["demo_media"] != "zapret" {
		t.Fatalf("groups = %v, хотим zapret/zapret/zapret", d.Groups)
	}
	if d.YouTubeViaVPN || d.DiscordViaVPN {
		t.Fatalf("legacy flags не должны включаться: %+v", d)
	}
}

func TestPlanCatalogDemoChainOverride(t *testing.T) {
	vpn := mustCatalog(t, map[string]any{
		"version": 1,
		"groups":  []any{map[string]any{"id": "demo_media", "ordered_paths": []any{"vpn"}}},
	})
	d := Plan(Input{Services: Services{Zapret: true}, Catalog: vpn, Settings: Settings{StreamFallback: true}})
	if d.Groups["demo_media"] != "vpn" {
		t.Errorf("demo_media = %q, хотим vpn", d.Groups["demo_media"])
	}
	if d.Groups["youtube"] != "zapret" || d.Groups["discord"] != "zapret" {
		t.Errorf("старые группы изменились: %v", d.Groups)
	}
	if d.YouTubeViaVPN || d.DiscordViaVPN {
		t.Errorf("legacy flags изменились: %+v", d)
	}
	direct := mustCatalog(t, map[string]any{
		"version": 1,
		"groups":  []any{map[string]any{"id": "demo_media", "ordered_paths": []any{"direct"}}},
	})
	d = Plan(Input{Services: Services{Zapret: true}, Catalog: direct})
	if d.Groups["demo_media"] != "direct" {
		t.Errorf("demo_media = %q, хотим direct", d.Groups["demo_media"])
	}
	back := Plan(Input{Services: Services{Zapret: true}, Catalog: mustCatalog(t, nil)})
	if back.Groups["demo_media"] != "zapret" {
		t.Errorf("demo_media после возврата = %q, хотим zapret", back.Groups["demo_media"])
	}
}

func TestPlanCatalogCustomGroup(t *testing.T) {
	cat := mustCatalog(t, map[string]any{
		"version": 1,
		"groups": []any{
			map[string]any{
				"id":            "custom",
				"class":         "stream",
				"matchers":      map[string]any{"domains": []any{"custom.example"}},
				"ordered_paths": []any{"vpn"},
			},
		},
	})
	d := Plan(Input{Services: Services{Zapret: true}, Catalog: cat})
	if d.Groups["custom"] != "vpn" {
		t.Errorf("custom = %q, хотим vpn", d.Groups["custom"])
	}
	if d.Groups["youtube"] != "zapret" || d.Groups["discord"] != "zapret" {
		t.Errorf("старые группы изменились: %v", d.Groups)
	}
}

func TestPlanCatalogFallbackForDemo(t *testing.T) {
	d := Plan(Input{Services: Services{Zapret: false}, Settings: Settings{StreamFallback: true}})
	if d.Groups["demo_media"] != "vpn" {
		t.Errorf("demo_media при выключенном zapret = %q, хотим vpn", d.Groups["demo_media"])
	}
	d = Plan(Input{Services: Services{Zapret: false}, Settings: Settings{StreamFallback: false}})
	if d.Groups["demo_media"] != "none" {
		t.Errorf("demo_media без fallback = %q, хотим none", d.Groups["demo_media"])
	}
}

func TestPlanCatalogLegacyKeysUnchanged(t *testing.T) {
	d := Plan(Input{
		Services: Services{Zapret: true},
		Settings: Settings{YouTubeViaVPN: true, DiscordVia: "vpn"},
		Catalog:  mustCatalog(t, nil),
	})
	if d.Groups["youtube"] != "vpn" || d.Groups["discord"] != "vpn" || !d.YouTubeViaVPN || !d.DiscordViaVPN {
		t.Fatalf("legacy vpn: %+v", d)
	}
	d = Plan(Input{
		Services: Services{Zapret: true, Tgws: true},
		Settings: Settings{TelegramMode: "tgws"},
	})
	if d.Groups["telegram"] != "tgws" {
		t.Errorf("telegram tgws = %q", d.Groups["telegram"])
	}
	d = Plan(Input{
		Services: Services{Zapret: true, VPN: true},
		Settings: Settings{TelegramMode: "xray"},
	})
	if d.Groups["telegram"] != "xray" {
		t.Errorf("telegram xray = %q", d.Groups["telegram"])
	}
}
