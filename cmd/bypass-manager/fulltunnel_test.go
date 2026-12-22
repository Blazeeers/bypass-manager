package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/Blazeeers/bypass-manager/internal/component"
)

func TestLinuxFullBridgeConfig(t *testing.T) {
	wantExclude := []string{"127.0.0.0/8", "198.18.0.0/30"}
	if got := linuxFullExclude(); !reflect.DeepEqual(got, wantExclude) {
		t.Fatalf("linuxFullExclude = %v, want %v", got, wantExclude)
	}
	cfg, err := linuxFullBridgeConfig("bypass-tun-12ab", 1080)
	if err != nil {
		t.Fatal(err)
	}
	in := cfg["inbounds"].([]any)[0].(map[string]any)
	addr, ok := in["address"].([]string)
	if !ok || len(addr) != 1 || addr[0] != component.TunnelIP+"/30" {
		t.Fatalf("address = %v, want IPv4-only bridge subnet", in["address"])
	}
	ex, ok := in["route_exclude_address"].([]string)
	if !ok || !reflect.DeepEqual(ex, wantExclude) {
		t.Fatalf("route_exclude_address = %v, want %v", in["route_exclude_address"], wantExclude)
	}
	if in["auto_route"] != true {
		t.Fatalf("auto_route = %v, want true", in["auto_route"])
	}
	out := cfg["outbounds"].([]any)[0].(map[string]any)
	if out["type"] != "socks" || out["server"] != "127.0.0.1" || out["server_port"] != 1080 {
		t.Fatalf("outbound = %v", out)
	}
	raw, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{"10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "203.0.113.7"} {
		if strings.Contains(string(raw), forbidden) {
			t.Fatalf("unexpected exclusion %q in %s", forbidden, raw)
		}
	}
	if strings.Contains(string(raw), `"::`) || strings.Contains(string(raw), "::1") {
		t.Fatalf("IPv6 address in IPv4-only full bridge config: %s", raw)
	}
}

func TestIPv6BeyondLoopback(t *testing.T) {
	zeros := strings.Repeat("0", 32)
	ifLine := func(addr, name string) string { return addr + " 02 40 20 80 " + name + "\n" }
	routeLine := func(dest, plen, flags, name string) string {
		return dest + " " + plen + " " + zeros + " 00 " + zeros + " 00000400 00000001 00000000 " + flags + " " + name + "\n"
	}
	loopback := ifLine("00000000000000000000000000000001", "lo")
	linkLocal := ifLine("fe800000000000000000000000000001", "eth0")
	global := ifLine("20010db8000000000000000000000001", "eth0")
	ula := ifLine("fd000000000000000000000000000001", "eth0")
	unreachable := routeLine(zeros, "00", "00200200", "lo")
	defaultRoute := routeLine(zeros, "00", "00000003", "eth0")
	defaultOnlyUp := routeLine(zeros, "00", "00000001", "eth0")
	rejectEth := routeLine(zeros, "00", "00000201", "eth0")
	nonDefault := routeLine("20010db8000000000000000000000000", "40", "00000003", "eth0")

	cases := []struct {
		name      string
		ifInet6   string
		ipv6Route string
		want      bool
	}{
		{"empty", "", "", false},
		{"loopback only", loopback, "", false},
		{"link-local without default", linkLocal, unreachable, false},
		{"link-local with default route", linkLocal, defaultRoute, true},
		{"global address", global, unreachable, true},
		{"ULA address", ula, unreachable, true},
		{"default route up", "", defaultRoute, true},
		{"default route up only flag", "", defaultOnlyUp, true},
		{"reject default route", "", rejectEth, false},
		{"non-default route", "", nonDefault, false},
		{"malformed lines ignored", "garbage\n", "garbage\n", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ipv6BeyondLoopback(tc.ifInet6, tc.ipv6Route); got != tc.want {
				t.Fatalf("ipv6BeyondLoopback = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestLinuxFullPreflightRefusals(t *testing.T) {
	ok := linuxFullPreflight{Euid: 0, TunDevice: true, OutboundInterface: "eth0"}
	if err := checkFullTunnelPreflight(ok); err != nil {
		t.Fatalf("valid preflight refused: %v", err)
	}
	cases := []struct {
		name   string
		mutate func(*linuxFullPreflight)
		want   string
	}{
		{"non-root", func(p *linuxFullPreflight) { p.Euid = 1000 }, "requires root"},
		{"no tun device", func(p *linuxFullPreflight) { p.TunDevice = false }, "/dev/net/tun unavailable"},
		{"IPv6 enabled", func(p *linuxFullPreflight) { p.IPv6Enabled = true }, "Linux full tunnel requires IPv4-only outbound (IPv6 is enabled)"},
		{"no outbound interface", func(p *linuxFullPreflight) { p.OutboundInterface = "" }, "outbound interface"},
		{"bridge name taken", func(p *linuxFullPreflight) { p.BridgeNameTaken = true }, "interface name is already in use"},
		{"TunnelIP in use", func(p *linuxFullPreflight) { p.TunnelIPInUse = true }, "already in use"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := ok
			tc.mutate(&p)
			err := checkFullTunnelPreflight(p)
			if err == nil || !strings.Contains(err.Error(), "capability_missing") || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want capability_missing with %q", err, tc.want)
			}
		})
	}
}

func TestFullExitsPinSingBox(t *testing.T) {
	local := map[string]any{"type": "socks", "tag": "local-relay", "server": "127.0.0.1", "server_port": 1081}
	remote := map[string]any{"type": "vless", "tag": "vpn", "server": "203.0.113.7", "server_port": 443}
	direct := map[string]any{"type": "direct", "tag": "direct"}
	block := map[string]any{"type": "block", "tag": "block"}
	dns := map[string]any{"type": "dns", "tag": "dns"}
	adaptive := map[string]any{"type": "socks", "tag": "adaptive", "server": "127.0.0.1", "server_port": 1082}
	cfg := map[string]any{"outbounds": []any{local, remote, direct, block, dns, adaptive}}
	if err := pinFullExits(cfg, "sing-box", "wan"); err != nil {
		t.Fatal(err)
	}
	if _, bound := local["bind_interface"]; bound {
		t.Fatalf("local relay outbound was bound: %v", local)
	}
	if _, bound := adaptive["bind_interface"]; bound {
		t.Fatalf("adaptive outbound was bound: %v", adaptive)
	}
	for _, out := range []map[string]any{remote, direct} {
		if out["bind_interface"] != "wan" {
			t.Fatalf("external outbound not pinned: %v", out)
		}
	}
	for _, out := range []map[string]any{block, dns} {
		if _, bound := out["bind_interface"]; bound {
			t.Fatalf("special outbound was bound: %v", out)
		}
	}
}

func TestFullExitsPinXray(t *testing.T) {
	local := map[string]any{"protocol": "socks", "tag": "local-relay", "settings": map[string]any{
		"servers": []any{map[string]any{"address": "127.0.0.1", "port": 1081}},
	}}
	remote := map[string]any{"protocol": "vless", "tag": "vpn", "settings": map[string]any{
		"vnext": []any{map[string]any{"address": "203.0.113.7", "port": 443}},
	}}
	direct := map[string]any{"protocol": "freedom", "tag": "direct"}
	block := map[string]any{"protocol": "blackhole", "tag": "block"}
	dns := map[string]any{"protocol": "dns", "tag": "dns"}
	cfg := map[string]any{"outbounds": []map[string]any{local, remote, direct, block, dns}}
	if err := pinFullExits(cfg, "xray", "wan"); err != nil {
		t.Fatal(err)
	}
	if local["streamSettings"] != nil {
		t.Fatalf("local relay outbound was pinned: %v", local)
	}
	for _, out := range []map[string]any{remote, direct} {
		sockopt := out["streamSettings"].(map[string]any)["sockopt"].(map[string]any)
		if sockopt["interface"] != "wan" {
			t.Fatalf("external outbound not pinned: %v", out)
		}
	}
	for _, out := range []map[string]any{block, dns} {
		if out["streamSettings"] != nil {
			t.Fatalf("special outbound was pinned: %v", out)
		}
	}
}

func testPinSingBoxDNSConfig(server string, dnsServers []any) map[string]any {
	outbounds := []any{map[string]any{"type": "socks", "tag": "proxy", "server": server, "server_port": 1080}}
	if dnsServers != nil {
		return map[string]any{
			"outbounds": outbounds,
			"dns":       map[string]any{"servers": dnsServers},
		}
	}
	return map[string]any{"outbounds": outbounds}
}

func testOutboundByTag(cfg map[string]any, tag string) map[string]any {
	for _, raw := range cfg["outbounds"].([]any) {
		out, ok := raw.(map[string]any)
		if ok && out["tag"] == tag {
			return out
		}
	}
	return nil
}

func TestFullTunnelPinSingBoxDNS(t *testing.T) {
	t.Run("servers without detour", func(t *testing.T) {
		udp := map[string]any{"type": "udp", "tag": "plain", "server": "10.200.0.1", "server_port": 53}
		https := map[string]any{"type": "https", "tag": "proxied", "server": "dns.example.com", "detour": "proxy"}
		local := map[string]any{"type": "local", "tag": "system"}
		legacy := map[string]any{"address": "8.8.8.8", "tag": "old"}
		cfg := testPinSingBoxDNSConfig("203.0.113.7", []any{udp, https, local, legacy})
		if err := pinFullExits(cfg, "sing-box", "wan"); err != nil {
			t.Fatal(err)
		}
		if udp["detour"] != pinnedDNSOutboundTag {
			t.Fatalf("plain UDP DNS server was not pinned: %v", udp)
		}
		if legacy["detour"] != pinnedDNSOutboundTag {
			t.Fatalf("legacy DNS server was not pinned: %v", legacy)
		}
		if https["detour"] != "proxy" {
			t.Fatalf("existing proxy detour changed: %v", https)
		}
		if _, ok := local["detour"]; ok {
			t.Fatalf("local DNS transport should not be detoured: %v", local)
		}
		dnsOut := testOutboundByTag(cfg, pinnedDNSOutboundTag)
		if dnsOut == nil || dnsOut["type"] != "direct" || dnsOut["bind_interface"] != "wan" {
			t.Fatalf("pinned DNS outbound = %v", dnsOut)
		}
		proxy := testOutboundByTag(cfg, "proxy")
		if proxy == nil || proxy["bind_interface"] != "wan" {
			t.Fatalf("proxy outbound not pinned: %v", proxy)
		}
	})
	t.Run("system resolv.conf for domain server", func(t *testing.T) {
		resolv := filepath.Join(t.TempDir(), "resolv.conf")
		content := "# comment\nnameserver 127.0.0.53\nnameserver 10.200.0.1\nnameserver 2001:db8::1\nnameserver 10.200.0.1\n"
		if err := os.WriteFile(resolv, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
		old := systemResolvConfPath
		systemResolvConfPath = resolv
		t.Cleanup(func() { systemResolvConfPath = old })
		cfg := testPinSingBoxDNSConfig("vpn.example.com", nil)
		if err := pinFullExits(cfg, "sing-box", "wan"); err != nil {
			t.Fatal(err)
		}
		dns, ok := cfg["dns"].(map[string]any)
		if !ok {
			t.Fatalf("dns section was not added: %v", cfg)
		}
		servers := dns["servers"].([]any)
		if len(servers) != 1 {
			t.Fatalf("expected one IPv4 non-loopback resolver, got %v", servers)
		}
		server := servers[0].(map[string]any)
		if server["type"] != "udp" || server["server"] != "10.200.0.1" || server["server_port"] != 53 || server["detour"] != pinnedDNSOutboundTag {
			t.Fatalf("pinned DNS server = %v", server)
		}
		tag, _ := server["tag"].(string)
		if tag == "" || dns["final"] != tag {
			t.Fatalf("dns.final = %v, server tag = %q", dns["final"], tag)
		}
		proxy := testOutboundByTag(cfg, "proxy")
		if proxy["domain_resolver"] != tag || proxy["bind_interface"] != "wan" {
			t.Fatalf("domain outbound = %v", proxy)
		}
		if out := testOutboundByTag(cfg, pinnedDNSOutboundTag); out == nil || out["type"] != "direct" || out["bind_interface"] != "wan" {
			t.Fatalf("pinned DNS outbound = %v", out)
		}
	})
	t.Run("loopback stub only leaves config untouched", func(t *testing.T) {
		resolv := filepath.Join(t.TempDir(), "resolv.conf")
		if err := os.WriteFile(resolv, []byte("nameserver 127.0.0.53\n"), 0600); err != nil {
			t.Fatal(err)
		}
		old := systemResolvConfPath
		systemResolvConfPath = resolv
		t.Cleanup(func() { systemResolvConfPath = old })
		cfg := testPinSingBoxDNSConfig("vpn.example.com", nil)
		if err := pinFullExits(cfg, "sing-box", "wan"); err != nil {
			t.Fatal(err)
		}
		if _, ok := cfg["dns"]; ok {
			t.Fatalf("dns section added for loopback stub: %v", cfg["dns"])
		}
		if out := testOutboundByTag(cfg, pinnedDNSOutboundTag); out != nil {
			t.Fatalf("unexpected pinned DNS outbound: %v", out)
		}
		if proxy := testOutboundByTag(cfg, "proxy"); proxy["domain_resolver"] != nil {
			t.Fatalf("domain_resolver set without pinned DNS: %v", proxy)
		}
	})
	t.Run("ip literal server keeps system resolver", func(t *testing.T) {
		resolv := filepath.Join(t.TempDir(), "resolv.conf")
		if err := os.WriteFile(resolv, []byte("nameserver 10.200.0.1\n"), 0600); err != nil {
			t.Fatal(err)
		}
		old := systemResolvConfPath
		systemResolvConfPath = resolv
		t.Cleanup(func() { systemResolvConfPath = old })
		cfg := testPinSingBoxDNSConfig("203.0.113.7", nil)
		if err := pinFullExits(cfg, "sing-box", "wan"); err != nil {
			t.Fatal(err)
		}
		if _, ok := cfg["dns"]; ok {
			t.Fatalf("dns section added for IP literal server: %v", cfg["dns"])
		}
		if out := testOutboundByTag(cfg, pinnedDNSOutboundTag); out != nil {
			t.Fatalf("unexpected pinned DNS outbound: %v", out)
		}
	})
}

func TestParseResolvNameservers(t *testing.T) {
	raw := "search example.test ; comment\nnameserver 127.0.0.53\nnameserver 10.200.0.1 # primary\nnameserver 2001:db8::1\nnameserver 10.200.0.1\noptions edns0\n"
	got := parseResolvNameservers(raw)
	if !reflect.DeepEqual(got, []string{"10.200.0.1"}) {
		t.Fatalf("parseResolvNameservers = %v", got)
	}
}

const testIPRuleOutput = `0:	from all lookup local
100:	from all lookup 777
9000:	from all to 198.18.0.0/30 lookup 2022
9001:	from all lookup 2022 suppress_prefixlength 0
9002:	not from all dport 53 lookup main suppress_prefixlength 0
9002:	from all iif bypass-tun-abcd goto 9010
9003:	not from all iif lo lookup 2022
9003:	from 0.0.0.0 iif lo lookup 2022
9003:	from 198.18.0.0/30 iif lo lookup 2022
9010:	from all nop
32766:	from all lookup main
32767:	from all lookup default
`

func TestBridgeRuleParserAndDiff(t *testing.T) {
	all := parseIPRules("-4", testIPRuleOutput)
	if len(all) != 12 {
		t.Fatalf("parsed %d rules, want 12: %v", len(all), all)
	}
	byPref := map[int][]ipRule{}
	for _, rule := range all {
		byPref[rule.Priority] = append(byPref[rule.Priority], rule)
	}
	if rules := byPref[9000]; len(rules) != 1 || rules[0].Table != "2022" || rules[0].Spec != "from all to 198.18.0.0/30 lookup 2022" {
		t.Fatalf("9000 rule = %v", rules)
	}
	if rules := byPref[9002]; len(rules) != 2 || rules[0].Table != "main" || rules[1].Table != "" {
		t.Fatalf("9002 rules = %v", rules)
	}
	if rules := byPref[9010]; len(rules) != 1 || rules[0].Table != "" || rules[0].Spec != "from all nop" {
		t.Fatalf("9010 rule = %v", rules)
	}
	before := parseIPRules("-4", "0:\tfrom all lookup local\n100:\tfrom all lookup 777\n9002:\tfrom all lookup 999\n32766:\tfrom all lookup main\n")
	after := parseIPRules("-4", testIPRuleOutput+"5000:\tfrom all lookup 5000\n")
	added := addedBridgeRules(before, after)
	if len(added) != 8 {
		t.Fatalf("added %d rules, want 8 sing-box rules: %v", len(added), added)
	}
	for _, rule := range added {
		if rule.Priority == 100 || rule.Priority == 5000 {
			t.Fatalf("foreign rule selected for removal: %v", rule)
		}
		if _, existed := byPref[rule.Priority]; existed && rule.Priority == 9002 && rule.Spec == "from all lookup 999" {
			t.Fatalf("baseline rule selected for removal: %v", rule)
		}
	}
	var dport ipRule
	for _, rule := range added {
		if rule.Priority == 9002 && strings.Contains(rule.Spec, "dport 53") {
			dport = rule
		}
	}
	wantArgs := []string{"-4", "rule", "del", "pref", "9002", "not", "from", "all", "dport", "53", "lookup", "main", "suppress_prefixlength", "0"}
	if got := bridgeRuleDeleteArgs(dport); !reflect.DeepEqual(got, wantArgs) {
		t.Fatalf("delete args = %v, want %v", got, wantArgs)
	}
	if !hasRuleAtPriority(before, "-4", 9002) || hasRuleAtPriority(before, "-4", 9000) {
		t.Fatal("hasRuleAtPriority mismatch")
	}
	// A rule that was already present before the bridge started is never added.
	same := addedBridgeRules(all, all)
	if len(same) != 0 {
		t.Fatalf("identical snapshots produced additions: %v", same)
	}
}

func TestWaitBridgeContextCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	released := false
	err := waitBridge(ctx, func() bool { return false }, func() bool { return true }, func() error {
		released = true
		return nil
	}, "full")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("waitBridge error = %v, want context.Canceled", err)
	}
	if !released {
		t.Fatal("waitBridge did not release the bridge on cancellation")
	}
}

func TestLoopbackHost(t *testing.T) {
	for _, host := range []string{"127.0.0.1", "127.1.2.3", "::1", "[::1]", "localhost", "LOCALHOST."} {
		if !loopbackHost(host) {
			t.Fatalf("%q should be loopback", host)
		}
	}
	for _, host := range []string{"", "203.0.113.7", "example.com", "127.0.0.1.example.com"} {
		if loopbackHost(host) {
			t.Fatalf("%q should not be loopback", host)
		}
	}
}
