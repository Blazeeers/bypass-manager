package routing

import "testing"

// Фаза 3: способ захвата — отдельное явное поле; старые tun_enabled и all
// не превращаются в split; full сохраняет строгий запрет direct.
func TestCaptureModeExplicitAndBackwardCompatible(t *testing.T) {
	cases := []struct {
		name   string
		data   map[string]any
		mode   string
		tun    bool
		full   bool
		split  bool
	}{
		{"default", nil, CaptureExistingProxy, false, false, false},
		{"legacy_tun_full", map[string]any{"tun_enabled": true}, CaptureTunFull, true, true, false},
		{"legacy_all_not_split", map[string]any{"routing_mode": "all"}, CaptureExistingProxy, false, false, false},
		{"explicit_split", map[string]any{"capture_mode": "tun_split"}, CaptureTunSplit, true, false, true},
		{"explicit_full", map[string]any{"capture_mode": "tun_full"}, CaptureTunFull, true, true, false},
		{"explicit_existing_over_legacy", map[string]any{"tun_enabled": true, "capture_mode": "existing_proxy"}, CaptureExistingProxy, false, false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := SettingsFrom(tc.data)
			if s.CaptureMode != tc.mode || s.TunEnabled != tc.tun || s.TunFull() != tc.full || s.TunSplit() != tc.split {
				t.Fatalf("mode=%q tun=%v full=%v split=%v", s.CaptureMode, s.TunEnabled, s.TunFull(), s.TunSplit())
			}
		})
	}
	if err := ValidateKey("capture_mode", "tun_split"); err != nil {
		t.Fatalf("валидный capture_mode отклонён: %v", err)
	}
	if err := ValidateKey("capture_mode", "split"); err == nil {
		t.Fatal("неизвестный capture_mode принят")
	}
	if err := ValidateKey("capture_mode", 1); err == nil {
		t.Fatal("нестроковый capture_mode принят")
	}
}
