//go:build windows && integration && components

package integration

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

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

// TestLabTailLines — хвост daemon-лога для labStartDiagnostics: последние n
// строк, отсутствующий/пустой файл — пусто, лишние строки не печатаются.
func TestLabTailLines(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "daemon.log")
	var b strings.Builder
	for i := 1; i <= 60; i++ {
		b.WriteString("line-")
		b.WriteString(strings.Repeat("x", i%3))
		b.WriteString("-")
		b.WriteString(string(rune('0' + i/10)))
		b.WriteString(string(rune('0' + i%10)))
		b.WriteString("\r\n")
	}
	if err := os.WriteFile(path, []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	tail := labTailLines(path, 5)
	lines := strings.Split(tail, "\n")
	if len(lines) != 5 || !strings.Contains(lines[0], "-56") || !strings.Contains(lines[4], "-60") {
		t.Fatalf("labTailLines(5) = %q", tail)
	}
	for _, l := range lines {
		if strings.HasSuffix(l, "\r") {
			t.Fatalf("CR не срезан: %q", l)
		}
	}
	if got := labTailLines(path, 0); got != "" {
		t.Fatalf("labTailLines(0) = %q", got)
	}
	if got := labTailLines(filepath.Join(dir, "missing.log"), 5); got != "" {
		t.Fatalf("отсутствующий файл = %q", got)
	}
	empty := filepath.Join(dir, "empty.log")
	if err := os.WriteFile(empty, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := labTailLines(empty, 5); got != "" {
		t.Fatalf("пустой файл = %q", got)
	}
}
