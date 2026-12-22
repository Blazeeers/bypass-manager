//go:build windows && integration && components

package integration

import "testing"

// TestLabTunModeMatch — mode-aware проверка готовности TUN без админа/TUN:
// имена и адреса, которые реально создают продукт-мосты. split —
// bypass-tun-<4hex> и оба адреса (IPv4 198.18.0.1 + IPv6 fdfe:dcba:9876::1);
// full на Windows — bypass-tun-<12 hex> (fmt.Sprintf("bypass-tun-%x",
// [6]byte) в tunnel_windows.go) и только IPv4 198.18.0.1/30
// (FullBridgeConfig). Раньше общий labWaitTun ждал split-имя/оба адреса и
// гарантированно валил все full-сабтесты §6.
func TestLabTunModeMatch(t *testing.T) {
	nameCases := []struct {
		mode, name string
		want       bool
	}{
		{"split", "bypass-tun-ab12", true},
		{"split", "bypass-tun-a1b2c3d4e5f6", false},
		{"split", "bypass-tun-ABC1", false},
		{"full", "bypass-tun-a1b2c3d4e5f6", true},
		{"full", "bypass-tun-0123456789ab", true},
		{"full", "bypass-tun-ab12", true}, // regex full: префикс + hex-суффикс
		{"full", "bypass-tun-XYZ1", false},
		{"full", "other-a1b2c3d4e5f6", false},
		{"", "bypass-tun-ab12", false},
	}
	for _, tc := range nameCases {
		if got := labTunNameMatches(tc.mode, tc.name); got != tc.want {
			t.Errorf("labTunNameMatches(%q, %q) = %v, хотим %v", tc.mode, tc.name, got, tc.want)
		}
	}

	splitBoth := []string{"198.18.0.1", "fdfe:dcba:9876::1", "fe80::1"}
	splitV4Only := []string{"198.18.0.1", "fe80::1"}
	splitV6Only := []string{"fdfe:dcba:9876::1"}
	fullV4Only := []string{"198.18.0.1", "fe80::1"}
	fullWithSplitV6 := []string{"198.18.0.1", "fdfe:dcba:9876::1"}
	none := []string{"fe80::1"}
	addrCases := []struct {
		mode string
		ips  []string
		want bool
	}{
		{"split", splitBoth, true},
		{"split", splitV4Only, false},
		{"split", splitV6Only, false},
		{"full", fullV4Only, true},
		{"full", fullWithSplitV6, false}, // full не должен нести split-адрес IPv6
		{"full", none, false},
		{"", splitBoth, false},
	}
	for _, tc := range addrCases {
		if got := labTunAddrsMatches(tc.mode, tc.ips); got != tc.want {
			t.Errorf("labTunAddrsMatches(%q, %v) = %v, хотим %v", tc.mode, tc.ips, got, tc.want)
		}
	}
}
