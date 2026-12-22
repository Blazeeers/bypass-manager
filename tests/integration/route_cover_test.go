package integration

import (
	"fmt"
	"net/netip"
	"strings"
	"testing"
)

// Windows auto_route may represent a default minus loopback by many
// prefixes. Fold sibling networks, requiring complete coverage of both
// address spaces outside the explicit exclusions in SplitBridgeConfig.
func checkSplitRoutes(raw string) error {
	seen := make(map[netip.Prefix]bool)
	for _, s := range strings.Fields(raw + " 127.0.0.0/8 ::1/128") {
		p, err := netip.ParsePrefix(s)
		if err != nil {
			return err
		}
		p = p.Masked()
		for {
			seen[p] = true
			if p.Bits() == 0 {
				break
			}
			n := p.Bits() - 1
			b := p.Addr().As16()
			i := n / 8
			if p.Addr().Is4() {
				i += 12
			}
			b[i] ^= 128 >> uint(n%8)
			a := netip.AddrFrom16(b)
			if p.Addr().Is4() {
				a = a.Unmap()
			}
			if !seen[netip.PrefixFrom(a, n+1)] {
				break
			}
			p = netip.PrefixFrom(p.Addr(), n).Masked()
		}
	}
	for _, s := range []string{"0.0.0.0/0", "::/0"} {
		if !seen[netip.MustParsePrefix(s)] {
			return fmt.Errorf("incomplete TUN coverage of %s", s)
		}
	}
	return nil
}
func TestSplitRouteCoverage(t *testing.T) {
	for raw, want := range map[string]bool{"": false, "0.0.0.0/0 ::/0": true, "0.0.0.0/1 128.0.0.0/1 ::/1 8000::/1": true, "0.0.0.0/0 ::/1": false, "0.0.0.0/1 ::/0": false, "bad ::/0": false, "0.0.0.0/2 64.0.0.0/3 96.0.0.0/4 112.0.0.0/5 120.0.0.0/6 124.0.0.0/7 126.0.0.0/8 128.0.0.0/1 ::/0": true} {
		if (checkSplitRoutes(raw) == nil) != want {
			t.Errorf("invalid result for %q", raw)
		}
	}
}
