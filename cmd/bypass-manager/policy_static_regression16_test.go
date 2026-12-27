package main

import (
	"encoding/json"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Blazeeers/bypass-manager/internal/component"
	"github.com/Blazeeers/bypass-manager/internal/daemon"
	"github.com/Blazeeers/bypass-manager/internal/domain/config"
	"github.com/Blazeeers/bypass-manager/internal/domain/routes"
	"github.com/Blazeeers/bypass-manager/internal/domain/routing"
)

func effectiveFirstOutbound(cfg map[string]any, engine, host string) string {
	var rules []map[string]any
	if engine == "xray" {
		rules = cfg["routing"].(map[string]any)["rules"].([]map[string]any)
	} else {
		rules = cfg["route"].(map[string]any)["rules"].([]map[string]any)
	}
	matchesDomain := func(raw string, suffixDefault bool) bool {
		d := strings.ToLower(strings.TrimSuffix(raw, "."))
		exact := !suffixDefault
		if strings.HasPrefix(d, "full:") {
			d, exact = strings.TrimPrefix(d, "full:"), true
		} else if strings.HasPrefix(d, "domain:") {
			d, exact = strings.TrimPrefix(d, "domain:"), false
		} else if strings.HasPrefix(d, "geosite:") || strings.HasPrefix(d, "geoip:") {
			return false
		}
		d = strings.TrimPrefix(d, ".")
		if exact {
			return host == d
		}
		return d != "" && (host == d || strings.HasSuffix(host, "."+d))
	}
	for _, rule := range rules {
		if tags, ok := rule["inboundTag"].([]string); ok && len(tags) == 1 && tags[0] == "droute" {
			continue
		}
		if _, hasSource := rule["sourceIP"].([]string); hasSource {
			continue
		}
		if _, hasSource := rule["source_ip_cidr"].([]string); hasSource {
			continue
		}
		matched := false
		if domains, ok := rule["domain"].([]string); ok && len(domains) > 0 {
			for _, d := range domains {
				if matchesDomain(d, engine != "sing-box") {
					matched = true
					break
				}
			}
		}
		if !matched {
			suffixes, _ := rule["domain_suffix"].([]string)
			for _, suffix := range suffixes {
				if matchesDomain(suffix, true) {
					matched = true
					break
				}
			}
		}
		if !matched {
			continue
		}
		if tag, ok := rule["outboundTag"]; ok {
			return fmt.Sprint(tag)
		}
		if out, ok := rule["outbound"]; ok {
			return fmt.Sprint(out)
		}
		if action, _ := rule["action"].(string); action == "reject" {
			return "block"
		}
	}
	return ""
}

func TestPOL136NativeDirectDemotedBehindProfileRestrictionsRegression19(t *testing.T) {
	for _, tc := range []struct {
		name  string
		route config.ProfileRoute
		want  string
	}{
		{"fixed-vpn", config.ProfileRoute{Target: "bank.example", Path: "proxy"}, "proxy"},
		{"fixed-block", config.ProfileRoute{Target: "bank.example", Path: "block"}, "block"},
		{"auto-vpn-policy", config.ProfileRoute{Target: "bank.example", Path: "adaptive", Auto: true, Policy: true}, "adaptive"},
	} {
		for _, engine := range []string{"xray", "sing-box"} {
			t.Run(tc.name+"/"+engine, func(t *testing.T) {
				dir := t.TempDir()
				node := testNode()
				node.Engine = engine
				if engine == "sing-box" {
					node.Outbound = json.RawMessage(`{"type":"direct"}`)
				}
				node.Policy = &component.Policy{Rules: []component.TrafficRule{{
					Match: "exact", Value: "bank.example", Route: routes.RouteDirect, Priority: 10,
				}}}
				in := &config.Input{
					ProfileRoutes:  []config.ProfileRoute{tc.route},
					ProfileOrdered: true,
					RoutingMode:    "blocked", DiscordVia: "zapret",
					DroutePort: config.DefaultDroutePort, XrayStatsPort: config.DefaultXrayStatsPort,
				}
				raw, err := engineConfigFromDir(dir, node, "A", 10810, in)
				if err != nil {
					t.Fatal(err)
				}
				cfg := raw.(map[string]any)
				if engine == "xray" {
					if err := prepareXrayRuntime(cfg, dir, node, 10810); err != nil {
						t.Fatal(err)
					}
				}
				if got := effectiveFirstOutbound(cfg, engine, "bank.example"); got != tc.want || got == "direct" {
					t.Fatalf("%s/%s first outbound=%q want %q", tc.name, engine, got, tc.want)
				}
			})
		}
	}
	for _, engine := range []string{"xray", "sing-box"} {
		t.Run("stricter-node-block/"+engine, func(t *testing.T) {
			dir := t.TempDir()
			node := testNode()
			node.Engine = engine
			if engine == "sing-box" {
				node.Outbound = json.RawMessage(`{"type":"direct"}`)
			}
			node.Policy = &component.Policy{Rules: []component.TrafficRule{{
				Match: "exact", Value: "bank.example", Route: routes.RouteBlock, Priority: 10,
			}}}
			in := &config.Input{
				ProfileRoutes:  []config.ProfileRoute{{Target: "bank.example", Path: "direct"}},
				ProfileOrdered: true,
				RoutingMode:    "blocked", DiscordVia: "zapret",
				DroutePort: config.DefaultDroutePort, XrayStatsPort: config.DefaultXrayStatsPort,
			}
			raw, err := engineConfigFromDir(dir, node, "A", 10810, in)
			if err != nil {
				t.Fatal(err)
			}
			cfg := raw.(map[string]any)
			if engine == "xray" {
				if err := prepareXrayRuntime(cfg, dir, node, 10810); err != nil {
					t.Fatal(err)
				}
			}
			if got := effectiveFirstOutbound(cfg, engine, "bank.example"); got != "block" {
				t.Fatalf("stricter node block lost on %s: first=%q", engine, got)
			}
		})
	}
}

func TestPOL128FinalBlockBeforeBuiltinsBothEnginesRegression19(t *testing.T) {
	node := testNode()
	node.Probe = "https://speed.cloudflare.com/__down?bytes=262144"
	in := &config.Input{
		FinalBlock:  true,
		RoutingMode: "blocked", DiscordVia: "zapret",
		DroutePort: config.DefaultDroutePort, XrayStatsPort: config.DefaultXrayStatsPort,
	}
	dir := t.TempDir()
	for _, name := range []string{"geoip.dat", "geosite.dat"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("data"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	raw, err := engineConfigFromDir(dir, node, "A", 10810, in)
	if err != nil {
		t.Fatal(err)
	}
	cfg := raw.(map[string]any)
	if err := prepareXrayRuntime(cfg, dir, node, 10810); err != nil {
		t.Fatal(err)
	}
	rules := cfg["routing"].(map[string]any)["rules"].([]map[string]any)
	blockIdx, dohIdx, telegramIdx, verifyIdx := -1, -1, -1, -1
	for i, rule := range rules {
		if rule["outboundTag"] == "block" && rule["network"] == "tcp,udp" && blockIdx < 0 {
			blockIdx = i
		}
		if ips, ok := rule["ip"].([]string); ok && len(ips) > 0 {
			for _, ip := range ips {
				if ip == "1.1.1.1" {
					dohIdx = i
				}
				if ip == "geoip:telegram" {
					telegramIdx = i
				}
			}
		}
		if domains, ok := rule["domain"].([]string); ok && len(domains) == 1 {
			if domains[0] == "domain:"+config.VerifyHost {
				verifyIdx = i
			}
			if domains[0] == "domain:api.telegram.org" && rule["outboundTag"] == "proxy" {
				// Accept the dedicated built-in rule if present; the last bundled
				// proxy list also contains api.telegram.org after the block.
				if telegramIdx < 0 && len(domains) == 1 && i < dohIdx {
					telegramIdx = i
				}
			}
		}
	}
	botIdx := -1
	for i, rule := range rules {
		if domains, ok := rule["domain"].([]string); ok && len(domains) == 1 && domains[0] == "domain:api.telegram.org" {
			botIdx = i
			break
		}
	}
	if blockIdx < 0 || dohIdx < 0 || telegramIdx < 0 || botIdx < 0 || verifyIdx < 0 ||
		blockIdx > dohIdx || blockIdx > telegramIdx || blockIdx > botIdx || blockIdx > verifyIdx {
		t.Fatalf("xray terminal block=%d doh=%d geo-telegram=%d bot=%d verify=%d rules=%+v", blockIdx, dohIdx, telegramIdx, botIdx, verifyIdx, rules)
	}

	singNode := testNode()
	singNode.Engine = "sing-box"
	singNode.Outbound = json.RawMessage(`{"type":"direct"}`)
	raw, err = engineConfigFromDir(t.TempDir(), singNode, "A", 10810, in)
	if err != nil {
		t.Fatal(err)
	}
	singCfg := raw.(map[string]any)
	route := singCfg["route"].(map[string]any)
	if route["final"] != "block" {
		t.Fatalf("sing-box final=%v want block", route["final"])
	}
}

func TestPOL128FinalBlockSuppressesGeneratedServiceRoutesRegression19(t *testing.T) {
	service := []config.ServiceRoute{{ID: "youtube", Path: "proxy", Domains: []string{"youtube.com"}}}
	in := &config.Input{
		FinalBlock: true, RoutingMode: "all", DiscordVia: "zapret",
		ServiceRoutes: service,
		DroutePort:    config.DefaultDroutePort, XrayStatsPort: config.DefaultXrayStatsPort,
	}
	dir := t.TempDir()
	node := testNode()
	raw, err := engineConfigFromDir(dir, node, "A", 10810, in)
	if err != nil {
		t.Fatal(err)
	}
	cfg := raw.(map[string]any)
	if err := prepareXrayRuntime(cfg, dir, node, 10810); err != nil {
		t.Fatal(err)
	}
	rules := cfg["routing"].(map[string]any)["rules"].([]map[string]any)
	blockIdx, youtubeIdx := -1, -1
	for i, rule := range rules {
		if rule["outboundTag"] == "block" && rule["network"] == "tcp,udp" && blockIdx < 0 {
			blockIdx = i
		}
		if domains, ok := rule["domain"].([]string); ok {
			for _, d := range domains {
				if strings.Contains(d, "youtube.com") {
					youtubeIdx = i
				}
			}
		}
	}
	if blockIdx < 0 || youtubeIdx >= 0 && youtubeIdx < blockIdx {
		t.Fatalf("xray terminal block=%d service route=%d rules=%+v", blockIdx, youtubeIdx, rules)
	}

	singNode := testNode()
	singNode.Engine = "sing-box"
	singNode.Outbound = json.RawMessage(`{"type":"direct"}`)
	raw, err = engineConfigFromDir(t.TempDir(), singNode, "A", 10810, in)
	if err != nil {
		t.Fatal(err)
	}
	singCfg := raw.(map[string]any)
	route := singCfg["route"].(map[string]any)
	if route["final"] != "block" {
		t.Fatalf("sing-box final=%v want block", route["final"])
	}
	for _, rule := range route["rules"].([]map[string]any) {
		domains, _ := rule["domain"].([]string)
		for _, d := range domains {
			if d == "youtube.com" {
				t.Fatalf("sing-box service route bypassed final block: %+v", rule)
			}
		}
	}
}

func TestPOL135LegacyRawOrderBothEnginesRegression19(t *testing.T) {
	for _, engine := range []string{"xray", "sing-box"} {
		t.Run("legacy/"+engine, func(t *testing.T) {
			in := &config.Input{
				RoutingMode: "blocked", DiscordVia: "zapret",
				UserRoutes: map[string]any{"example.org": "direct", "sub.example.org": "proxy"},
				DroutePort: config.DefaultDroutePort, XrayStatsPort: config.DefaultXrayStatsPort,
			}
			if got := engineFirstOutbound(t, engine, in, "sub.example.org"); got != "direct" {
				t.Fatalf("%s legacy sub outbound=%q want direct", engine, got)
			}
			// The same legacy order persists with an unrelated profile rule and
			// no policy/canonical ordering.
			in.ProfileRoutes = []config.ProfileRoute{{Target: "unrelated.example", Path: "proxy"}}
			if got := engineFirstOutbound(t, engine, in, "sub.example.org"); got != "direct" {
				t.Fatalf("%s legacy with unrelated profile sub=%q want direct", engine, got)
			}
			// Policy/canonical ordering enables longest-suffix precedence.
			in.ProfileOrdered = true
			if got := engineFirstOutbound(t, engine, in, "sub.example.org"); got != "proxy" {
				t.Fatalf("%s policy-ordered sub=%q want proxy", engine, got)
			}
		})
	}
}

func buildPreparedEngineConfig(t *testing.T, engine string, node component.Node, in *config.Input) map[string]any {
	t.Helper()
	node.Engine = engine
	if engine == "sing-box" {
		node.Outbound = json.RawMessage(`{"type":"direct"}`)
	}
	dir := t.TempDir()
	raw, err := engineConfigFromDir(dir, node, "A", 10810, in)
	if err != nil {
		t.Fatal(err)
	}
	cfg := raw.(map[string]any)
	if engine == "xray" {
		if err := prepareXrayRuntime(cfg, dir, node, 10810, in); err != nil {
			t.Fatal(err)
		}
	}
	return cfg
}

func buildPreparedEngineConfigRaw(t *testing.T, node component.Node, in *config.Input) map[string]any {
	t.Helper()
	dir := t.TempDir()
	raw, err := engineConfigFromDir(dir, node, "A", 10810, in)
	if err != nil {
		t.Fatal(err)
	}
	cfg := raw.(map[string]any)
	if node.Engine == "xray" {
		if err := prepareXrayRuntime(cfg, dir, node, 10810, in); err != nil {
			t.Fatal(err)
		}
	}
	return cfg
}

func TestPOL136NativeProxyIntersectsProfileRestrictionsRegression20(t *testing.T) {
	for _, tc := range []struct {
		name string
		rule config.ProfileRoute
	}{
		{"fixed-block", config.ProfileRoute{Target: "bank.example", Path: "block"}},
		{"exhausted-policy", config.ProfileRoute{Target: "bank.example", Path: "block", Auto: true, Policy: true}},
		{"no-vpn-policy", config.ProfileRoute{Target: "bank.example", Path: "direct", Auto: true, Policy: true}},
	} {
		for _, engine := range []string{"xray", "sing-box"} {
			t.Run(tc.name+"/"+engine, func(t *testing.T) {
				node := testNode()
				node.Policy = &component.Policy{Rules: []component.TrafficRule{{
					Match: "exact", Value: "bank.example", Route: routes.RouteProxy, Priority: 10,
				}}}
				in := &config.Input{
					ProfileRoutes:  []config.ProfileRoute{tc.rule},
					ProfileOrdered: true,
					RoutingMode:    "blocked", DiscordVia: "zapret",
					DroutePort: config.DefaultDroutePort, XrayStatsPort: config.DefaultXrayStatsPort,
				}
				cfg := buildPreparedEngineConfig(t, engine, node, in)
				if got := effectiveFirstOutbound(cfg, engine, "bank.example"); got != "block" {
					t.Fatalf("%s/%s first outbound=%q want block", tc.name, engine, got)
				}
			})
		}
	}
}

func TestPOL139PreservesNativePriorityOrderRegression20(t *testing.T) {
	for _, engine := range []string{"xray", "sing-box"} {
		t.Run(engine, func(t *testing.T) {
			node := testNode()
			node.Policy = &component.Policy{Rules: []component.TrafficRule{
				{Match: "exact", Value: "public.example.org", Route: routes.RouteDirect, Priority: 10},
				{Match: "suffix", Value: "example.org", Route: routes.RouteProxy, Priority: 1},
			}}
			in := &config.Input{
				ServiceRoutes: []config.ServiceRoute{{ID: "video", Path: "proxy", Domains: []string{"video.example"}}},
				RoutingMode:   "blocked", DiscordVia: "zapret",
				DroutePort: config.DefaultDroutePort, XrayStatsPort: config.DefaultXrayStatsPort,
			}
			cfg := buildPreparedEngineConfig(t, engine, node, in)
			if got := effectiveFirstOutbound(cfg, engine, "public.example.org"); got != "direct" {
				t.Fatalf("%s exact direct priority lost: first=%q", engine, got)
			}
			if got := effectiveFirstOutbound(cfg, engine, "sub.public.example.org"); got != "proxy" {
				t.Fatalf("%s native suffix priority lost: first=%q", engine, got)
			}
		})
	}
}

func TestPOL138HostRouteTUNRejectsFinalBlockRegression20(t *testing.T) {
	for _, engine := range []string{"xray", "sing-box"} {
		t.Run(engine, func(t *testing.T) {
			node := testNode()
			node.Engine = engine
			node.TUN = true
			if engine == "sing-box" {
				node.Outbound = json.RawMessage(`{"type":"direct"}`)
			}
			in := &config.Input{
				FinalBlock: true, RoutingMode: "all", DiscordVia: "zapret",
				DroutePort: config.DefaultDroutePort, XrayStatsPort: config.DefaultXrayStatsPort,
			}
			if _, err := engineConfigFromDir(t.TempDir(), node, "A", 10810, in); err == nil {
				t.Fatalf("%s host-route TUN accepted policy-only FinalBlock", engine)
			}
		})
	}
}

func TestPOL141ProbeExceptionsDoNotBypassClientBlocksRegression20(t *testing.T) {
	for _, engine := range []string{"xray", "sing-box"} {
		for _, tc := range []struct {
			name string
			in   *config.Input
		}{
			{"profile-block", &config.Input{
				ProfileRoutes:  []config.ProfileRoute{{Target: "bank.example", Path: "block"}},
				ProfileOrdered: true,
				RoutingMode:    "blocked", DiscordVia: "zapret",
				DroutePort: config.DefaultDroutePort, XrayStatsPort: config.DefaultXrayStatsPort,
			}},
			{"final-block", &config.Input{
				FinalBlock: true, RoutingMode: "all", DiscordVia: "zapret",
				DroutePort: config.DefaultDroutePort, XrayStatsPort: config.DefaultXrayStatsPort,
			}},
		} {
			t.Run(tc.name+"/"+engine, func(t *testing.T) {
				node := testNode()
				node.Probe = "https://verify.probe.example/health"
				cfg := buildPreparedEngineConfig(t, engine, node, tc.in)
				if engine == "xray" {
					rules := cfg["routing"].(map[string]any)["rules"].([]map[string]any)
					for _, rule := range rules {
						source, _ := rule["sourceIP"].([]string)
						if len(source) == 1 && source[0] == "127.0.0.2/32" && rule["outboundTag"] == "proxy" {
							if _, hasDomain := rule["domain"]; !hasDomain {
								if _, hasIP := rule["ip"]; !hasIP {
									t.Fatalf("catch-all probe source exception: %+v", rule)
								}
							}
						}
					}
					if got := xrayRequestOutbound(rules, "bank.example", "127.0.0.2/32"); got != "block" {
						t.Fatalf("xray blocked host from probe source=%q want block", got)
					}
					if got := xrayRequestOutbound(rules, "verify.probe.example", "127.0.0.2/32"); got != "proxy" {
						t.Fatalf("xray configured probe source=%q want proxy", got)
					}
				} else {
					route := cfg["route"].(map[string]any)
					rules := route["rules"].([]map[string]any)
					for _, rule := range rules {
						source, _ := rule["source_ip_cidr"].([]string)
						if len(source) == 1 && source[0] == "127.0.0.2/32" && rule["outbound"] == "proxy" {
							if _, hasDomain := rule["domain"]; !hasDomain {
								if _, hasIP := rule["ip_cidr"]; !hasIP {
									t.Fatalf("catch-all sing-box probe source exception: %+v", rule)
								}
							}
						}
					}
					if got := singRequestOutbound(rules, route["final"], "bank.example", "127.0.0.2/32"); got != "block" {
						t.Fatalf("sing-box blocked host from probe source=%q want block", got)
					}
					if got := singRequestOutbound(rules, route["final"], "verify.probe.example", "127.0.0.2/32"); got != "proxy" {
						t.Fatalf("sing-box configured probe source=%q want proxy", got)
					}
				}
			})
		}
	}
}

func ruleMatchesDomainList(rule map[string]any, host string) (matched, hasDomainMatcher bool) {
	check := func(raw string, suffixAllowed bool) bool {
		d := strings.ToLower(strings.TrimSuffix(raw, "."))
		exact := !suffixAllowed
		if strings.HasPrefix(d, "full:") {
			d, exact = strings.TrimPrefix(d, "full:"), true
		} else if strings.HasPrefix(d, "domain:") {
			d, exact = strings.TrimPrefix(d, "domain:"), false
		} else if strings.HasPrefix(d, "geosite:") || strings.HasPrefix(d, "geoip:") {
			return false
		}
		if suffixAllowed {
			d = strings.TrimPrefix(d, ".")
		}
		if exact {
			return host == d
		}
		return host == d || strings.HasSuffix(host, "."+d)
	}
	if domains, ok := rule["domain"].([]string); ok && len(domains) > 0 {
		hasDomainMatcher = true
		for _, d := range domains {
			if check(d, false) {
				matched = true
			}
		}
	}
	if suffixes, ok := rule["domain_suffix"].([]string); ok && len(suffixes) > 0 {
		hasDomainMatcher = true
		for _, d := range suffixes {
			if check(d, true) {
				matched = true
			}
		}
	}
	return matched, hasDomainMatcher
}

func xrayRequestOutbound(rules []map[string]any, host, source string) string {
	for _, rule := range rules {
		if inbounds, ok := rule["inboundTag"].([]string); ok {
			found := false
			for _, ib := range inbounds {
				if ib == "in" {
					found = true
				}
			}
			if !found {
				continue
			}
		}
		if sources, ok := rule["sourceIP"].([]string); ok {
			found := false
			for _, s := range sources {
				if s == source {
					found = true
				}
			}
			if !found {
				continue
			}
		}
		matched, hasDomain := ruleMatchesDomainList(rule, host)
		if hasDomain && !matched {
			continue
		}
		if _, hasIP := rule["ip"].([]string); hasIP && !hasDomain {
			continue
		}
		if _, hasProcess := rule["process"]; hasProcess {
			continue
		}
		if tag, ok := rule["outboundTag"]; ok {
			if t := fmt.Sprint(tag); t == "block" {
				return "block"
			}
			return fmt.Sprint(tag)
		}
	}
	return ""
}

func singRequestOutbound(rules []map[string]any, final any, host, source string) string {
	for _, rule := range rules {
		if inbound, ok := rule["inbound"].([]string); ok && len(inbound) > 0 && !slices.Contains(inbound, singMainInboundTag) {
			continue
		}
		if sources, ok := rule["source_ip_cidr"].([]string); ok {
			found := false
			for _, s := range sources {
				if s == source {
					found = true
				}
			}
			if !found {
				continue
			}
		}
		matched, hasDomain := ruleMatchesDomainList(rule, host)
		if hasDomain && !matched {
			continue
		}
		if _, hasIP := rule["ip_cidr"].([]string); hasIP && !hasDomain {
			continue
		}
		if _, hasProcess := rule["process_name"]; hasProcess {
			continue
		}
		if nativeRouteName(rule["action"]) == "reject" {
			return "block"
		}
		if out, ok := rule["outbound"]; ok {
			if fmt.Sprint(out) == "direct" && hasDomain && !matched {
				continue
			}
			return fmt.Sprint(out)
		}
	}
	return fmt.Sprint(final)
}

func effectiveFirstIPOutbound(cfg map[string]any, engine, ip string) string {
	var rules []map[string]any
	if engine == "xray" {
		rules = cfg["routing"].(map[string]any)["rules"].([]map[string]any)
	} else {
		rules = cfg["route"].(map[string]any)["rules"].([]map[string]any)
	}
	addr, err := netip.ParseAddr(ip)
	if err != nil {
		return ""
	}
	for _, rule := range rules {
		var values []string
		if engine == "xray" {
			values, _ = rule["ip"].([]string)
		} else {
			values, _ = rule["ip_cidr"].([]string)
		}
		matched := false
		for _, raw := range values {
			raw = strings.TrimSpace(raw)
			var prefix netip.Prefix
			if p, perr := netip.ParsePrefix(raw); perr == nil {
				prefix = p
			} else if a, aerr := netip.ParseAddr(raw); aerr == nil {
				a = a.Unmap()
				prefix = netip.PrefixFrom(a, a.BitLen())
			} else {
				continue
			}
			if prefix.Contains(addr.Unmap()) {
				matched = true
				break
			}
		}
		if !matched {
			continue
		}
		if tag, ok := rule["outboundTag"]; ok {
			t := fmt.Sprint(tag)
			if t == "block" {
				return "block"
			}
			return t
		}
		if nativeRouteName(rule["action"]) == "reject" {
			return "block"
		}
		if out, ok := rule["outbound"]; ok {
			return fmt.Sprint(out)
		}
	}
	return ""
}

func TestPOL139NativePriorityWithProfileDirectRegression21(t *testing.T) {
	for _, tc := range []struct {
		name      string
		lower     routes.Route
		wantOther string
	}{
		{"lower-proxy", routes.RouteProxy, "proxy"},
		{"lower-block", routes.RouteBlock, "block"},
	} {
		for _, engine := range []string{"xray", "sing-box"} {
			t.Run(tc.name+"/"+engine, func(t *testing.T) {
				node := testNode()
				node.Policy = &component.Policy{Rules: []component.TrafficRule{
					{Match: "exact", Value: "public.example.org", Route: routes.RouteDirect, Priority: 10},
					{Match: "suffix", Value: "example.org", Route: tc.lower, Priority: 1},
				}}
				in := &config.Input{
					ProfileRoutes:  []config.ProfileRoute{{Target: "public.example.org", Path: "direct"}},
					ProfileOrdered: true,
					RoutingMode:    "blocked", DiscordVia: "zapret",
					DroutePort: config.DefaultDroutePort, XrayStatsPort: config.DefaultXrayStatsPort,
				}
				cfg := buildPreparedEngineConfig(t, engine, node, in)
				if got := effectiveFirstOutbound(cfg, engine, "public.example.org"); got != "direct" {
					t.Fatalf("%s/%s public direct priority lost: %q", tc.name, engine, got)
				}
				if got := effectiveFirstOutbound(cfg, engine, "other.example.org"); got != tc.wantOther {
					t.Fatalf("%s/%s other=%q want %q", tc.name, engine, got, tc.wantOther)
				}
			})
		}
	}
}

func TestPOL142NestedPrefixIntersectionRegression21(t *testing.T) {
	type ipCase struct {
		name        string
		native      string
		profile     string
		inside      string
		outside     string
		wantOutside string
	}
	cases := []ipCase{
		{"v4-generated-host", "203.0.113.0/24", "203.0.113.42", "203.0.113.42", "203.0.113.7", "proxy"},
		{"v4-native-host", "203.0.113.42/32", "203.0.113.0/24", "203.0.113.42", "203.0.113.7", "direct"},
		{"v6-generated-host", "2001:db8::/48", "2001:db8::42", "2001:db8::42", "2001:db8::7", "proxy"},
		{"v6-native-host", "2001:db8::42/128", "2001:db8::/48", "2001:db8::42", "2001:db8::7", "direct"},
	}
	for _, tc := range cases {
		for _, engine := range []string{"xray", "sing-box"} {
			t.Run(tc.name+"/"+engine, func(t *testing.T) {
				node := testNode()
				node.Policy = &component.Policy{Rules: []component.TrafficRule{{
					Match: "cidr", Value: tc.native, Route: routes.RouteProxy, Priority: 10,
				}}}
				in := &config.Input{
					ProfileRoutes:  []config.ProfileRoute{{Target: tc.profile, Path: "direct"}},
					ProfileOrdered: true,
					RoutingMode:    "blocked", DiscordVia: "zapret",
					DroutePort: config.DefaultDroutePort, XrayStatsPort: config.DefaultXrayStatsPort,
				}
				cfg := buildPreparedEngineConfig(t, engine, node, in)
				if got := effectiveFirstIPOutbound(cfg, engine, tc.inside); got != "block" {
					t.Fatalf("%s/%s inside %s=%q want block", tc.name, engine, tc.inside, got)
				}
				if got := effectiveFirstIPOutbound(cfg, engine, tc.outside); got != tc.wantOutside {
					t.Fatalf("%s/%s outside %s=%q want %s", tc.name, engine, tc.outside, got, tc.wantOutside)
				}
			})
		}
	}
}

func TestPOL143ConflictIntersectionPreservesSiblingsRegression21(t *testing.T) {
	for _, engine := range []string{"xray", "sing-box"} {
		for _, tc := range []struct {
			name string
			in   *config.Input
		}{
			{"profile-suffix", &config.Input{
				ProfileRoutes:  []config.ProfileRoute{{Target: "example.org", Path: "direct"}},
				ProfileOrdered: true,
				UserRoutes:     map[string]any{"unrelated.example": "direct"},
				RoutingMode:    "blocked", DiscordVia: "zapret",
				DroutePort: config.DefaultDroutePort, XrayStatsPort: config.DefaultXrayStatsPort,
			}},
			{"grouped-raw", &config.Input{
				UserRoutes: map[string]any{
					"bank.example.org": "direct", "shop.example.org": "direct", "unrelated.example": "direct",
				},
				RoutingMode: "blocked", DiscordVia: "zapret",
				DroutePort: config.DefaultDroutePort, XrayStatsPort: config.DefaultXrayStatsPort,
			}},
		} {
			t.Run(tc.name+"/"+engine, func(t *testing.T) {
				node := testNode()
				node.Policy = &component.Policy{Rules: []component.TrafficRule{{
					Match: "exact", Value: "bank.example.org", Route: routes.RouteProxy, Priority: 10,
				}}}
				cfg := buildPreparedEngineConfig(t, engine, node, tc.in)
				if got := effectiveFirstOutbound(cfg, engine, "bank.example.org"); got != "block" {
					t.Fatalf("%s/%s conflicting host=%q want block", tc.name, engine, got)
				}
				if got := effectiveFirstOutbound(cfg, engine, "shop.example.org"); got != "direct" {
					t.Fatalf("%s/%s sibling=%q want direct", tc.name, engine, got)
				}
				if got := effectiveFirstOutbound(cfg, engine, "unrelated.example"); got != "direct" {
					t.Fatalf("%s/%s grouped unrelated=%q want direct", tc.name, engine, got)
				}
			})
		}
	}
}

func TestPOL141ReadinessPreservesCompiledExhaustionOrderRegression21(t *testing.T) {
	for _, engine := range []string{"xray", "sing-box"} {
		t.Run(engine, func(t *testing.T) {
			node := testNode()
			node.Probe = "https://verify.probe.example/health"
			in := &config.Input{
				ProfileRoutes: []config.ProfileRoute{
					{Target: "example.org", Path: "block", Auto: true, Policy: true},
					{Target: "bank.example.org", Path: "proxy"},
				},
				ProfileOrdered: true,
				RoutingMode:    "blocked", DiscordVia: "zapret",
				DroutePort: config.DefaultDroutePort, XrayStatsPort: config.DefaultXrayStatsPort,
			}
			cfg := buildPreparedEngineConfig(t, engine, node, in)
			if got := effectiveFirstOutbound(cfg, engine, "bank.example.org"); got != "proxy" {
				t.Fatalf("%s fixed child outbound=%q want proxy", engine, got)
			}
			if got := effectiveFirstOutbound(cfg, engine, "other.example.org"); got != "block" {
				t.Fatalf("%s exhausted parent sibling=%q want block", engine, got)
			}
		})
	}
}

func TestPOL136ProcessGameDirectIntersectsNativeProxyRegression21(t *testing.T) {
	for _, route := range []config.ProfileRoute{
		{Process: "game.exe", Path: "direct"},
		{GamePort: 10830, Path: "direct"},
	} {
		for _, engine := range []string{"xray", "sing-box"} {
			t.Run(engine+"/"+func() string {
				if route.Process != "" {
					return "process"
				}
				return "gameport"
			}(), func(t *testing.T) {
				node := testNode()
				node.Policy = &component.Policy{Rules: []component.TrafficRule{{
					Match: "exact", Value: "bank.example", Route: routes.RouteProxy, Priority: 10,
				}}}
				in := &config.Input{
					ProfileRoutes:  []config.ProfileRoute{route},
					ProfileOrdered: true,
					RoutingMode:    "blocked", DiscordVia: "zapret",
					DroutePort: config.DefaultDroutePort, XrayStatsPort: config.DefaultXrayStatsPort,
				}
				cfg := buildPreparedEngineConfig(t, engine, node, in)
				if got := effectiveFirstOutbound(cfg, engine, "bank.example"); got != "block" {
					t.Fatalf("%s process/game direct bypassed native proxy: %q", engine, got)
				}
			})
		}
	}
}

func TestPOL136NativeRulesPropagateToAdaptiveRelayConfigRegression21(t *testing.T) {
	for _, engine := range []string{"xray", "sing-box"} {
		t.Run(engine, func(t *testing.T) {
			node := testNode()
			node.Policy = &component.Policy{Rules: []component.TrafficRule{{
				Match: "exact", Value: "bank.example", Route: routes.RouteProxy, Priority: 10,
			}}}
			in := &config.Input{
				ProfileRoutes:  []config.ProfileRoute{{Target: "bank.example", Path: "adaptive", Auto: true, Policy: true}},
				ProfileOrdered: true,
				RoutingMode:    "blocked", DiscordVia: "zapret",
				DroutePort: config.DefaultDroutePort, XrayStatsPort: config.DefaultXrayStatsPort,
			}
			cfg := buildPreparedEngineConfig(t, engine, node, in)
			native := nativePolicyRulesFromConfig(cfg, engine)
			if len(native) != 1 || native[0].Action != "proxy" || len(native[0].ExactDomains) != 1 || native[0].ExactDomains[0] != "bank.example" {
				t.Fatalf("%s native policy extraction=%+v", engine, native)
			}
		})
	}
}

func TestPOL145DRouteHonorsNativeRestrictionsRegression22(t *testing.T) {
	for _, gameProxy := range []bool{false, true} {
		for _, nativeRoute := range []routes.Route{routes.RouteProxy, routes.RouteBlock} {
			t.Run(fmt.Sprintf("gameViaProxy=%v/%s", gameProxy, nativeRoute), func(t *testing.T) {
				node := testNode()
				node.Policy = &component.Policy{Rules: []component.TrafficRule{{
					Match: "exact", Value: "bank.example", Route: nativeRoute, Priority: 10,
				}}}
				in := &config.Input{
					GameViaProxy: gameProxy,
					RoutingMode:  "blocked", DiscordVia: "zapret",
					DroutePort: config.DefaultDroutePort, XrayStatsPort: config.DefaultXrayStatsPort,
				}
				cfg := buildPreparedEngineConfig(t, "xray", node, in)
				rules := cfg["routing"].(map[string]any)["rules"].([]map[string]any)
				want := string(nativeRoute)
				got := ""
				for _, rule := range rules {
					tags, _ := rule["inboundTag"].([]string)
					if len(tags) != 1 || tags[0] != "droute" {
						continue
					}
					matched, hasDomain := ruleMatchesDomainList(rule, "bank.example")
					if hasDomain && !matched {
						continue
					}
					if _, hasIP := rule["ip"].([]string); hasIP && !hasDomain {
						continue
					}
					got = fmt.Sprint(rule["outboundTag"])
					break
				}
				if got != want {
					t.Fatalf("droute bank.example outbound=%q want %q rules=%+v", got, want, rules)
				}
			})
		}
	}
}

func TestPOL146NamedOutboundHonorsNativeBlockRegression22(t *testing.T) {
	for _, engine := range []string{"xray", "sing-box"} {
		t.Run(engine, func(t *testing.T) {
			dir := t.TempDir()
			writeNamedNodeFixture(t, dir, engine)
			node := testNode()
			node.Engine = engine
			node.Outbound = json.RawMessage(`{"protocol":"socks","settings":{"servers":[{"address":"a.invalid","port":1080}]}}`)
			if engine == "sing-box" {
				node.Outbound = json.RawMessage(`{"type":"socks","server":"a.invalid","server_port":1080}`)
			}
			node.Policy = &component.Policy{Rules: []component.TrafficRule{{
				Match: "exact", Value: "bank.example", Route: routes.RouteBlock, Priority: 10,
			}}}
			in := &config.Input{
				ProfileRoutes:  []config.ProfileRoute{{Target: "bank.example", Path: "proxy", Server: "B"}},
				ProfileOrdered: true,
				RoutingMode:    "blocked", DiscordVia: "zapret",
				DroutePort: config.DefaultDroutePort, XrayStatsPort: config.DefaultXrayStatsPort,
			}
			raw, err := engineConfigFromDir(dir, node, "A", 10810, in)
			if err != nil {
				t.Fatal(err)
			}
			cfg := raw.(map[string]any)
			if engine == "xray" {
				if err := prepareXrayRuntime(cfg, dir, node, 10810); err != nil {
					t.Fatal(err)
				}
			}
			if got := effectiveFirstOutbound(cfg, engine, "bank.example"); got != "block" {
				t.Fatalf("%s named VPN outbound bypassed native block: %q", engine, got)
			}
			native := nativePolicyRulesFromConfig(cfg, engine)
			found := false
			for _, rule := range native {
				if rule.Action == "block" {
					found = true
					break
				}
			}
			if !found {
				t.Fatalf("%s native block missing from relay representation: %+v", engine, native)
			}
		})
	}
}

func TestPOL139NativeExceptionBeforeLowerBlockRegression22(t *testing.T) {
	for _, tc := range []struct {
		name  string
		route config.ProfileRoute
		want  string
	}{
		{"fixed", config.ProfileRoute{Target: "bank.example.org", Path: "proxy"}, "proxy"},
		{"adaptive", config.ProfileRoute{Target: "bank.example.org", Path: "adaptive", Auto: true, Policy: true}, "adaptive"},
	} {
		for _, engine := range []string{"xray", "sing-box"} {
			t.Run(tc.name+"/"+engine, func(t *testing.T) {
				node := testNode()
				node.Policy = &component.Policy{Rules: []component.TrafficRule{
					{Match: "exact", Value: "bank.example.org", Route: routes.RouteProxy, Priority: 10},
					{Match: "suffix", Value: "example.org", Route: routes.RouteBlock, Priority: 1},
				}}
				in := &config.Input{
					ProfileRoutes:  []config.ProfileRoute{tc.route},
					ProfileOrdered: true,
					RoutingMode:    "blocked", DiscordVia: "zapret",
					DroutePort: config.DefaultDroutePort, XrayStatsPort: config.DefaultXrayStatsPort,
				}
				cfg := buildPreparedEngineConfig(t, engine, node, in)
				if got := effectiveFirstOutbound(cfg, engine, "bank.example.org"); got != tc.want {
					t.Fatalf("%s/%s exception outbound=%q want %q", tc.name, engine, got, tc.want)
				}
				native := nativePolicyRulesFromConfig(cfg, engine)
				if len(native) != 2 || native[0].Action != "proxy" || len(native[0].ExactDomains) != 1 || native[0].ExactDomains[0] != "bank.example.org" ||
					native[1].Action != "block" || len(native[1].SuffixDomains) != 1 || native[1].SuffixDomains[0] != "example.org" {
					t.Fatalf("%s/%s native extraction order=%+v", tc.name, engine, native)
				}
			})
		}
	}
}

func TestPOL143GeodataDoesNotCreateWildcardProjectionRegression22(t *testing.T) {
	build := func(withGeodata bool) map[string]any {
		node := testNode()
		node.Policy = &component.Policy{Rules: []component.TrafficRule{{
			Match: "exact", Value: "bank.example", Route: routes.RouteProxy, Priority: 10,
		}}}
		in := &config.Input{
			RoutingMode: "blocked", DiscordVia: "zapret",
			DroutePort: config.DefaultDroutePort, XrayStatsPort: config.DefaultXrayStatsPort,
		}
		dir := t.TempDir()
		if withGeodata {
			for _, name := range []string{"geoip.dat", "geosite.dat"} {
				if err := os.WriteFile(filepath.Join(dir, name), []byte("data"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
		}
		raw, err := engineConfigFromDir(dir, node, "A", 10810, in)
		if err != nil {
			t.Fatal(err)
		}
		cfg := raw.(map[string]any)
		if err := prepareXrayRuntime(cfg, dir, node, 10810); err != nil {
			t.Fatal(err)
		}
		return cfg
	}
	without := build(false)
	with := build(true)
	if got := effectiveFirstOutbound(without, "xray", "bank.example"); got != "proxy" {
		t.Fatalf("without geodata bank outbound=%q want proxy", got)
	}
	if got := effectiveFirstOutbound(with, "xray", "bank.example"); got != "proxy" {
		t.Fatalf("with geodata bank outbound=%q want proxy", got)
	}
	for _, rule := range with["routing"].(map[string]any)["rules"].([]map[string]any) {
		if rule["outboundTag"] != "block" {
			continue
		}
		matched, hasDomain := ruleMatchesDomainList(rule, "bank.example")
		if hasDomain && matched {
			t.Fatalf("geodata projection created unconditional bank block: %+v", rule)
		}
	}
}

func TestPOL143NativeBlockBeforeGeoipPrivateRegression23(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"geoip.dat", "geosite.dat"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("data"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	node := testNode()
	node.Policy = &component.Policy{Rules: []component.TrafficRule{{
		Match: "ip", Value: "10.1.2.3", Route: routes.RouteBlock, Priority: 10,
	}}}
	in := &config.Input{
		RoutingMode: "blocked", DiscordVia: "zapret",
		DroutePort: config.DefaultDroutePort, XrayStatsPort: config.DefaultXrayStatsPort,
	}
	raw, err := engineConfigFromDir(dir, node, "A", 10810, in)
	if err != nil {
		t.Fatal(err)
	}
	cfg := raw.(map[string]any)
	if err := prepareXrayRuntime(cfg, dir, node, 10810); err != nil {
		t.Fatal(err)
	}
	rules := cfg["routing"].(map[string]any)["rules"].([]map[string]any)
	nativeIdx, geoIdx := -1, -1
	for i, rule := range rules {
		if _, native := rule["outboundTag"].(routes.Route); native && nativeRouteName(rule["outboundTag"]) == "block" && nativeIdx < 0 {
			nativeIdx = i
		}
		if ips, ok := rule["ip"].([]string); ok {
			for _, ip := range ips {
				if ip == "geoip:private" && geoIdx < 0 {
					geoIdx = i
				}
			}
		}
	}
	if nativeIdx < 0 || geoIdx < 0 || nativeIdx > geoIdx {
		t.Fatalf("native block=%d geoip:private=%d want native first rules=%+v", nativeIdx, geoIdx, rules)
	}
	first := ""
	for _, rule := range rules {
		if tags, _ := rule["inboundTag"].([]string); len(tags) == 1 && tags[0] == "droute" {
			continue
		}
		ips, _ := rule["ip"].([]string)
		matched := false
		for _, rawIP := range ips {
			if prefix, perr := netip.ParsePrefix(rawIP); perr == nil && prefix.Contains(netip.MustParseAddr("10.1.2.3")) {
				matched = true
				break
			}
			if addr, aerr := netip.ParseAddr(rawIP); aerr == nil && addr.Unmap() == netip.MustParseAddr("10.1.2.3") {
				matched = true
				break
			}
		}
		if !matched {
			continue
		}
		first = fmt.Sprint(rule["outboundTag"])
		break
	}
	if first != "block" {
		t.Fatalf("private IP first match=%q want block", first)
	}
}

func TestPOL147AdaptiveCatchAllPrecedesNativeRulesRegression23(t *testing.T) {
	build := func(t *testing.T, engine string, nativeRoute routes.Route) (map[string]any, []map[string]any, []daemon.NativePolicyRule) {
		t.Helper()
		node := testNode()
		node.Policy = &component.Policy{Rules: []component.TrafficRule{{
			Match: "exact", Value: "bank.example", Route: nativeRoute, Priority: 10,
		}}}
		in := &config.Input{
			ProfileRoutes:  []config.ProfileRoute{{Target: "blocked.example", Path: "block"}},
			ProfileOrdered: true,
			AdaptiveAll:    true,
			RoutingMode:    "blocked", DiscordVia: "zapret",
			DroutePort: config.DefaultDroutePort, XrayStatsPort: config.DefaultXrayStatsPort,
		}
		cfg := buildPreparedEngineConfig(t, engine, node, in)
		var rules []map[string]any
		if engine == "xray" {
			rules = cfg["routing"].(map[string]any)["rules"].([]map[string]any)
		} else {
			rules = cfg["route"].(map[string]any)["rules"].([]map[string]any)
		}
		return cfg, rules, nativePolicyRulesFromConfig(cfg, engine)
	}
	checkIndices := func(t *testing.T, cfg map[string]any, engine string) (adaptiveIdx, nativeIdx, explicitIdx int, rules []map[string]any) {
		t.Helper()
		if engine == "xray" {
			rules = cfg["routing"].(map[string]any)["rules"].([]map[string]any)
		} else {
			rules = cfg["route"].(map[string]any)["rules"].([]map[string]any)
		}
		adaptiveIdx, nativeIdx, explicitIdx = -1, -1, -1
		for i, rule := range rules {
			if engine == "xray" {
				if rule["outboundTag"] == "adaptive" && adaptiveIdx < 0 {
					adaptiveIdx = i
				}
				if _, native := rule["outboundTag"].(routes.Route); native && nativeIdx < 0 {
					nativeIdx = i
				}
			} else {
				if nativeRouteName(rule["action"]) == "route" && nativeRouteName(rule["outbound"]) == "adaptive" && adaptiveIdx < 0 {
					adaptiveIdx = i
				}
				if _, native := rule["outbound"].(routes.Route); native && nativeIdx < 0 {
					nativeIdx = i
				}
			}
			if matched, has := ruleMatchesDomainList(rule, "blocked.example"); has && matched && explicitIdx < 0 {
				explicitIdx = i
			}
		}
		return
	}
	for _, nativeRoute := range []routes.Route{routes.RouteDirect, routes.RouteProxy} {
		for _, engine := range []string{"xray", "sing-box"} {
			t.Run("managed/"+engine+"/"+string(nativeRoute), func(t *testing.T) {
				cfg, rules, native := build(t, engine, nativeRoute)
				rules = insertAdaptiveCatchAll(rules, engine, true, native, false)
				if engine == "xray" {
					cfg["routing"].(map[string]any)["rules"] = rules
				} else {
					cfg["route"].(map[string]any)["rules"] = rules
					cfg["route"].(map[string]any)["final"] = "adaptive"
				}
				adaptiveIdx, nativeIdx, explicitIdx, rules := checkIndices(t, cfg, engine)
				if adaptiveIdx < 0 || nativeIdx < 0 || explicitIdx < 0 {
					t.Fatalf("indices adaptive=%d native=%d explicit=%d rules=%+v", adaptiveIdx, nativeIdx, explicitIdx, rules)
				}
				if !(explicitIdx < adaptiveIdx && adaptiveIdx < nativeIdx) {
					t.Fatalf("order explicit=%d adaptive=%d native=%d want explicit<adaptive<native", explicitIdx, adaptiveIdx, nativeIdx)
				}
				got := ""
				if engine == "xray" {
					got = xrayRequestOutbound(rules, "bank.example", "127.0.0.1")
				} else {
					got = singRequestOutbound(rules, cfg["route"].(map[string]any)["final"], "bank.example", "127.0.0.1")
				}
				if got != "adaptive" {
					t.Fatalf("%s unknown destination first outbound=%q want adaptive", engine, got)
				}
			})
			t.Run("no-policy/"+engine+"/"+string(nativeRoute), func(t *testing.T) {
				cfg, _, _ := build(t, engine, nativeRoute)
				a := &daemon.AdaptiveSession{Mode: "all_captured"}
				if a.PolicyManagedUnknown() {
					t.Fatal("zero session unexpectedly policy-managed")
				}
				closeRelay, err := installAdaptive(cfg, engine, 10810, a, "", "")
				if err != nil {
					t.Fatal(err)
				}
				defer closeRelay()
				adaptiveIdx, nativeIdx, explicitIdx, rules := checkIndices(t, cfg, engine)
				if nativeIdx < 0 || explicitIdx < 0 {
					t.Fatalf("indices adaptive=%d native=%d explicit=%d rules=%+v", adaptiveIdx, nativeIdx, explicitIdx, rules)
				}
				if engine == "xray" {
					if adaptiveIdx < 0 || !(explicitIdx < nativeIdx && nativeIdx < adaptiveIdx) {
						t.Fatalf("no-policy order explicit=%d native=%d adaptive=%d want explicit<native<adaptive", explicitIdx, nativeIdx, adaptiveIdx)
					}
				} else if adaptiveIdx >= 0 && adaptiveIdx < nativeIdx {
					t.Fatalf("no-policy sing-box catch-all=%d precedes native=%d", adaptiveIdx, nativeIdx)
				}
				got := ""
				if engine == "xray" {
					got = xrayRequestOutbound(rules, "bank.example", "127.0.0.1")
				} else {
					got = singRequestOutbound(rules, cfg["route"].(map[string]any)["final"], "bank.example", "127.0.0.1")
				}
				if got != string(nativeRoute) {
					t.Fatalf("%s no-policy first outbound=%q want %s", engine, got, nativeRoute)
				}
			})
		}
	}
}

func TestPOL147ForcedVPNGroupStaysAheadOfCatchAllWithGeodataRegression24(t *testing.T) {
	for _, withGeo := range []bool{false, true} {
		t.Run(fmt.Sprintf("geo=%v", withGeo), func(t *testing.T) {
			dir := t.TempDir()
			if withGeo {
				for _, name := range []string{"geoip.dat", "geosite.dat"} {
					if err := os.WriteFile(filepath.Join(dir, name), []byte("data"), 0o644); err != nil {
						t.Fatal(err)
					}
				}
			}
			node := testNode()
			in := &config.Input{
				AdaptiveAll: true, StreamViaProxy: true,
				RoutingMode: "blocked", DiscordVia: "zapret",
				DroutePort: config.DefaultDroutePort, XrayStatsPort: config.DefaultXrayStatsPort,
			}
			raw, err := engineConfigFromDir(dir, node, "A", 10810, in)
			if err != nil {
				t.Fatal(err)
			}
			cfg := raw.(map[string]any)
			if err := prepareXrayRuntime(cfg, dir, node, 10810); err != nil {
				t.Fatal(err)
			}
			rules := cfg["routing"].(map[string]any)["rules"].([]map[string]any)
			rules = insertAdaptiveCatchAll(rules, "xray", true, nil, false)
			cfg["routing"].(map[string]any)["rules"] = rules
			if got := xrayRequestOutbound(rules, "youtube.com", "127.0.0.1"); got != "proxy" {
				t.Fatalf("geo=%v youtube first outbound=%q want proxy rules=%+v", withGeo, got, rules)
			}
			if got := xrayRequestOutbound(rules, "unknown.example", "127.0.0.1"); got != "adaptive" {
				t.Fatalf("geo=%v unknown first outbound=%q want adaptive", withGeo, got)
			}
		})
	}
}

func TestPOL149StaticDirectOnlyNodesRejectVPNPoliciesRegression25(t *testing.T) {
	vpnSelection := routing.Selection{
		Policy: &routing.ProfilePolicy{Strategies: []string{"vpn"}},
		Rules:  []routing.ProfileRule{{Domains: []string{"vpn.example"}, Path: "auto"}},
	}
	fixedSelection := routing.Selection{
		Rules: []routing.ProfileRule{{Domains: []string{"fixed.example"}, Path: "vpn"}},
	}
	mixedSelection := routing.Selection{
		Policy: &routing.ProfilePolicy{Strategies: []string{"vpn", "direct"}},
		Rules:  []routing.ProfileRule{{Domains: []string{"fallback.example"}, Path: "auto"}},
	}
	for _, engine := range []string{"xray", "sing-box"} {
		for _, tc := range []struct {
			name   string
			routes []config.ProfileRoute
			host   string
			want   string
		}{
			{"vpn-only-policy", vpnSelection.Compile(routing.Layers{}, false, false), "vpn.example", "block"},
			{"fixed-vpn", fixedSelection.Compile(routing.Layers{}, false, false), "fixed.example", "block"},
			{"mixed-policy-direct-fallback", mixedSelection.Compile(routing.Layers{}, false, false), "fallback.example", "direct"},
		} {
			t.Run(engine+"/"+tc.name, func(t *testing.T) {
				node := testNode()
				node.Engine = engine
				if engine == "sing-box" {
					node.Outbound = json.RawMessage(`{"type":"direct"}`)
				} else {
					node.Outbound = json.RawMessage(`{"protocol":"freedom","settings":{}}`)
				}
				in := &config.Input{
					ProfileRoutes:  tc.routes,
					ProfileOrdered: true,
					UserRoutes:     map[string]any{"raw.example": "direct"},
					RoutingMode:    "blocked", DiscordVia: "zapret",
					DroutePort: config.DefaultDroutePort, XrayStatsPort: config.DefaultXrayStatsPort,
				}
				cfg := buildPreparedEngineConfig(t, engine, node, in)
				if got := effectiveFirstOutbound(cfg, engine, tc.host); got != tc.want {
					t.Fatalf("%s/%s outbound=%q want %s", engine, tc.name, got, tc.want)
				}
				if got := effectiveFirstOutbound(cfg, engine, "raw.example"); got != "direct" {
					t.Fatalf("%s/%s unrestricted raw direct became %q", engine, tc.name, got)
				}
			})
		}
	}
}

func TestPOL155AuditProbeSourceRoutesToProxyRegression25(t *testing.T) {
	for _, engine := range []string{"xray", "sing-box"} {
		t.Run(engine, func(t *testing.T) {
			node := testNode()
			node.Engine = engine
			if engine == "sing-box" {
				node.Outbound = json.RawMessage(`{"type":"vless","server":"a.invalid","server_port":443}`)
			}
			in := &config.Input{
				ProfileRoutes: []config.ProfileRoute{
					{Target: "blocked.example", Path: "block"},
					{Target: "bank.example.org", Path: "block"},
					{Target: "example.org", Path: "direct"},
					{Target: "service.example", Path: "direct"},
				},
				ProfileOrdered: true,
				ServiceRoutes: []config.ServiceRoute{{
					ID: "svc", Path: "direct", Domains: []string{"service.example", "cdn.service.example"},
				}},
				AuditTargets: []string{"example.org", "blocked.example", "service.example", "cdn.service.example"},
				RoutingMode:  "blocked", DiscordVia: "zapret",
				DroutePort: config.DefaultDroutePort, XrayStatsPort: config.DefaultXrayStatsPort,
			}
			cfg := buildPreparedEngineConfigRaw(t, node, in)
			var rules []map[string]any
			if engine == "xray" {
				rules = cfg["routing"].(map[string]any)["rules"].([]map[string]any)
				for _, host := range []string{"example.org", "service.example", "cdn.service.example"} {
					if got := xrayRequestOutbound(rules, host, "127.0.0.2/32"); got != "proxy" {
						t.Fatalf("audit source target %s outbound=%q want proxy", host, got)
					}
					if got := xrayRequestOutbound(rules, host, "127.0.0.1"); got != "direct" {
						t.Fatalf("client target %s outbound=%q want direct", host, got)
					}
				}
				if got := xrayRequestOutbound(rules, "www.example.org", "127.0.0.2/32"); got != "direct" {
					t.Fatalf("audit target widened to descendant outbound=%q want direct", got)
				}
				if got := xrayRequestOutbound(rules, "blocked.example", "127.0.0.2/32"); got != "block" {
					t.Fatalf("blocked audit target outbound=%q want block", got)
				}
				if got := xrayRequestOutbound(rules, "bank.example.org", "127.0.0.2/32"); got != "block" {
					t.Fatalf("blocked audit descendant outbound=%q want block", got)
				}
			} else {
				rules = cfg["route"].(map[string]any)["rules"].([]map[string]any)
				for _, host := range []string{"example.org", "service.example", "cdn.service.example"} {
					if got := singRequestOutbound(rules, cfg["route"].(map[string]any)["final"], host, "127.0.0.2/32"); got != "proxy" {
						t.Fatalf("audit source target %s outbound=%q want proxy", host, got)
					}
					if got := singRequestOutbound(rules, cfg["route"].(map[string]any)["final"], host, "127.0.0.1"); got != "direct" {
						t.Fatalf("client target %s outbound=%q want direct", host, got)
					}
				}
				if got := singRequestOutbound(rules, cfg["route"].(map[string]any)["final"], "www.example.org", "127.0.0.2/32"); got != "direct" {
					t.Fatalf("audit target widened to descendant outbound=%q want direct", got)
				}
				if got := singRequestOutbound(rules, cfg["route"].(map[string]any)["final"], "blocked.example", "127.0.0.2/32"); got != "block" {
					t.Fatalf("blocked audit target outbound=%q want block", got)
				}
				if got := singRequestOutbound(rules, cfg["route"].(map[string]any)["final"], "bank.example.org", "127.0.0.2/32"); got != "block" {
					t.Fatalf("blocked audit descendant outbound=%q want block", got)
				}
			}
		})
	}
}

func TestPOL155AuditProbeFailsClosedUnderFinalBlockAndNativeBlockRegression25(t *testing.T) {
	for _, engine := range []string{"xray", "sing-box"} {
		t.Run("final-block/"+engine, func(t *testing.T) {
			node := testNode()
			node.Engine = engine
			if engine == "sing-box" {
				node.Outbound = json.RawMessage(`{"type":"vless","server":"a.invalid","server_port":443}`)
			}
			in := &config.Input{
				ProfileRoutes:  []config.ProfileRoute{{Target: "example.org", Path: "direct"}},
				ProfileOrdered: true,
				FinalBlock:     true,
				AuditTargets:   []string{"example.org"},
				RoutingMode:    "all", DiscordVia: "zapret",
				DroutePort: config.DefaultDroutePort, XrayStatsPort: config.DefaultXrayStatsPort,
			}
			cfg := buildPreparedEngineConfigRaw(t, node, in)
			if engine == "xray" {
				rules := cfg["routing"].(map[string]any)["rules"].([]map[string]any)
				if got := xrayRequestOutbound(rules, "example.org", "127.0.0.2/32"); got != "block" {
					t.Fatalf("final-block audit target outbound=%q want block", got)
				}
			} else {
				route := cfg["route"].(map[string]any)
				if got := singRequestOutbound(route["rules"].([]map[string]any), route["final"], "example.org", "127.0.0.2/32"); got != "block" {
					t.Fatalf("final-block audit target outbound=%q want block", got)
				}
			}
		})
		t.Run("native-block/"+engine, func(t *testing.T) {
			node := testNode()
			node.Engine = engine
			if engine == "sing-box" {
				node.Outbound = json.RawMessage(`{"type":"vless","server":"a.invalid","server_port":443}`)
			}
			node.Policy = &component.Policy{Rules: []component.TrafficRule{{Match: "exact", Value: "bank.example", Route: routes.RouteBlock, Priority: 10}}}
			in := &config.Input{
				AuditTargets: []string{"bank.example"},
				RoutingMode:  "blocked", DiscordVia: "zapret",
				DroutePort: config.DefaultDroutePort, XrayStatsPort: config.DefaultXrayStatsPort,
			}
			cfg := buildPreparedEngineConfigRaw(t, node, in)
			if engine == "xray" {
				rules := cfg["routing"].(map[string]any)["rules"].([]map[string]any)
				if got := xrayRequestOutbound(rules, "bank.example", "127.0.0.2/32"); got != "block" {
					t.Fatalf("native-block audit target outbound=%q want block", got)
				}
			} else {
				route := cfg["route"].(map[string]any)
				if got := singRequestOutbound(route["rules"].([]map[string]any), route["final"], "bank.example", "127.0.0.2/32"); got != "block" {
					t.Fatalf("native-block audit target outbound=%q want block", got)
				}
			}
		})
	}
}

func TestPOL128DirectOnlyMainFullTunnelFinalBlockRegression26(t *testing.T) {
	for _, engine := range []string{"xray", "sing-box"} {
		for _, tc := range []struct {
			name       string
			directOnly bool
			wantBlock  bool
		}{
			{"direct-only", true, true},
			{"real-vpn", false, false},
		} {
			t.Run(engine+"/"+tc.name, func(t *testing.T) {
				node := testNode()
				node.Engine = engine
				if tc.directOnly {
					if engine == "sing-box" {
						node.Outbound = json.RawMessage(`{"type":"direct"}`)
					} else {
						node.Outbound = json.RawMessage(`{"protocol":"freedom","settings":{}}`)
					}
				} else if engine == "sing-box" {
					node.Outbound = json.RawMessage(`{"type":"vless","server":"a.invalid","server_port":443}`)
				}
				in := &config.Input{
					ProfileRoutes:  []config.ProfileRoute{{Target: "known.example", Path: "proxy", RequiresVPN: true}},
					ProfileOrdered: true,
					RoutingMode:    "all", TunEnabled: true, DiscordVia: "zapret",
					UnknownPolicyEligible: true, UnknownPolicyVPN: true,
					DroutePort: config.DefaultDroutePort, XrayStatsPort: config.DefaultXrayStatsPort,
				}
				cfg := buildPreparedEngineConfigRaw(t, node, in)
				if engine == "xray" {
					rules := cfg["routing"].(map[string]any)["rules"].([]map[string]any)
					hasTerminalBlock := false
					for _, rule := range rules {
						if rule["outboundTag"] == "block" && rule["network"] == "tcp,udp" {
							hasTerminalBlock = true
						}
					}
					if hasTerminalBlock != tc.wantBlock {
						t.Fatalf("xray terminal block=%v want %v rules=%+v", hasTerminalBlock, tc.wantBlock, rules)
					}
				} else {
					route := cfg["route"].(map[string]any)
					gotBlock := route["final"] == "block"
					if gotBlock != tc.wantBlock {
						t.Fatalf("sing final=%v want block=%v", route["final"], tc.wantBlock)
					}
					if tc.wantBlock {
						if got := singRequestOutbound(route["rules"].([]map[string]any), route["final"], "public.example", "127.0.0.1"); got != "block" {
							t.Fatalf("sing unmatched public outbound=%q want block", got)
						}
					}
				}
			})
		}
	}
}

func TestPOL149ForcedLegacyVPNRequiresRealTransportRegression26(t *testing.T) {
	sel := routing.Selection{
		Policy: &routing.ProfilePolicy{Strategies: []string{"direct", "vpn"}},
		Rules:  []routing.ProfileRule{{Domains: []string{"forced.example"}, Path: "auto"}},
	}
	routes := sel.CompileWithOptions(routing.Layers{}, false, false, routing.CompileOptions{
		Dynamic: true, SelectPath: true, ForcedVPN: []string{"forced.example"},
	})
	foundForced := false
	for _, r := range routes {
		if r.Target == "forced.example" {
			foundForced = true
			if !r.Forced || !r.RequiresVPN || r.FallbackDirect {
				t.Fatalf("forced legacy route=%+v want Forced/RequiresVPN without FallbackDirect", r)
			}
		}
	}
	if !foundForced {
		t.Fatalf("missing forced route: %+v", routes)
	}
	for _, engine := range []string{"xray", "sing-box"} {
		t.Run("direct-only/"+engine, func(t *testing.T) {
			node := testNode()
			node.Engine = engine
			if engine == "sing-box" {
				node.Outbound = json.RawMessage(`{"type":"direct"}`)
			} else {
				node.Outbound = json.RawMessage(`{"protocol":"freedom","settings":{}}`)
			}
			in := &config.Input{
				ProfileRoutes: routes, ProfileOrdered: true,
				RoutingMode: "blocked", DiscordVia: "zapret",
				DroutePort: config.DefaultDroutePort, XrayStatsPort: config.DefaultXrayStatsPort,
			}
			cfg := buildPreparedEngineConfig(t, engine, node, in)
			if got := effectiveFirstOutbound(cfg, engine, "forced.example"); got != "block" {
				t.Fatalf("%s forced legacy route=%q want block", engine, got)
			}
		})
	}
	fullRoutes := sel.Compile(routing.Layers{}, false, true)
	for _, engine := range []string{"xray", "sing-box"} {
		t.Run("full-tunnel/"+engine, func(t *testing.T) {
			node := testNode()
			node.Engine = engine
			if engine == "sing-box" {
				node.Outbound = json.RawMessage(`{"type":"direct"}`)
			} else {
				node.Outbound = json.RawMessage(`{"protocol":"freedom","settings":{}}`)
			}
			in := &config.Input{
				ProfileRoutes: fullRoutes, ProfileOrdered: true,
				RoutingMode: "all", TunEnabled: true, DiscordVia: "zapret",
				DroutePort: config.DefaultDroutePort, XrayStatsPort: config.DefaultXrayStatsPort,
			}
			cfg := buildPreparedEngineConfig(t, engine, node, in)
			if got := effectiveFirstOutbound(cfg, engine, "forced.example"); got != "block" {
				t.Fatalf("%s full-tunnel policy route=%q want block", engine, got)
			}
		})
	}
}

func writeNamedNodeMap(t *testing.T, dir string, nodes map[string]component.Node) {
	t.Helper()
	raw, err := json.Marshal(nodes)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "nodes.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestPOL156NamedDirectOnlyVPNServerFailsClosedRegression26(t *testing.T) {
	for _, engine := range []string{"xray", "sing-box"} {
		t.Run("main-vpn-secondary-direct/"+engine, func(t *testing.T) {
			dir := t.TempDir()
			main := testNode()
			main.Engine = engine
			if engine == "sing-box" {
				main.Outbound = json.RawMessage(`{"type":"vless","server":"a.invalid","server_port":443}`)
			}
			secondary := testNode()
			secondary.Engine = engine
			secondary.Probe = "https://b.invalid/probe"
			if engine == "sing-box" {
				secondary.Outbound = json.RawMessage(`{"type":"direct"}`)
			} else {
				secondary.Outbound = json.RawMessage(`{"protocol":"freedom","settings":{}}`)
			}
			writeNamedNodeMap(t, dir, map[string]component.Node{"B": secondary})
			in := &config.Input{
				ProfileRoutes: []config.ProfileRoute{{
					Target: "bank.example", Path: "proxy", RequiresVPN: true, Server: "B",
				}},
				ProfileOrdered: true, RoutingMode: "blocked", DiscordVia: "zapret",
				DroutePort: config.DefaultDroutePort, XrayStatsPort: config.DefaultXrayStatsPort,
			}
			raw, err := engineConfigFromDir(dir, main, "A", 10810, in)
			if err != nil {
				t.Fatal(err)
			}
			cfg := raw.(map[string]any)
			if engine == "xray" {
				rules := cfg["routing"].(map[string]any)["rules"].([]map[string]any)
				if got := xrayRequestOutbound(rules, "bank.example", "127.0.0.1"); got != "block" {
					t.Fatalf("xray named direct VPN outbound=%q want block", got)
				}
			} else {
				route := cfg["route"].(map[string]any)
				if got := singRequestOutbound(route["rules"].([]map[string]any), route["final"], "bank.example", "127.0.0.1"); got != "block" {
					t.Fatalf("sing named direct VPN outbound=%q want block", got)
				}
			}
		})
		t.Run("main-direct-secondary-vpn/"+engine, func(t *testing.T) {
			dir := t.TempDir()
			main := testNode()
			main.Engine = engine
			if engine == "sing-box" {
				main.Outbound = json.RawMessage(`{"type":"direct"}`)
			} else {
				main.Outbound = json.RawMessage(`{"protocol":"freedom","settings":{}}`)
			}
			secondary := testNode()
			secondary.Engine = engine
			secondary.Probe = "https://b.invalid/probe"
			if engine == "sing-box" {
				secondary.Outbound = json.RawMessage(`{"type":"vless","server":"b.invalid","server_port":443}`)
			} else {
				secondary.Outbound = json.RawMessage(`{"protocol":"vless","settings":{"vnext":[]}}`)
			}
			writeNamedNodeMap(t, dir, map[string]component.Node{"B": secondary})
			in := &config.Input{
				ProfileRoutes: []config.ProfileRoute{{
					Target: "bank.example", Path: "proxy", RequiresVPN: true, Server: "B",
				}},
				ProfileOrdered: true, RoutingMode: "blocked", DiscordVia: "zapret",
				DroutePort: config.DefaultDroutePort, XrayStatsPort: config.DefaultXrayStatsPort,
			}
			raw, err := engineConfigFromDir(dir, main, "A", 10810, in)
			if err != nil {
				t.Fatal(err)
			}
			cfg := raw.(map[string]any)
			if engine == "xray" {
				rules := cfg["routing"].(map[string]any)["rules"].([]map[string]any)
				if got := xrayRequestOutbound(rules, "bank.example", "127.0.0.1"); got == "block" || got == "direct" || got == "" {
					t.Fatalf("xray selected real VPN named outbound=%q", got)
				}
			} else {
				route := cfg["route"].(map[string]any)
				if got := singRequestOutbound(route["rules"].([]map[string]any), route["final"], "bank.example", "127.0.0.1"); got == "block" || got == "direct" || got == "" {
					t.Fatalf("sing selected real VPN named outbound=%q", got)
				}
			}
		})
	}
}

func TestPOL157EngineBlocksStaticPolicySelectorRegression26(t *testing.T) {
	for _, engine := range []string{"xray", "sing-box"} {
		for _, rule := range []config.ProfileRoute{
			{Process: "game.exe", Path: "proxy", RequiresVPN: true},
			{GamePort: 24900, Path: "proxy", RequiresVPN: true},
		} {
			node := testNode()
			node.Engine = engine
			if engine == "sing-box" {
				node.Outbound = json.RawMessage(`{"type":"direct"}`)
			} else {
				node.Outbound = json.RawMessage(`{"protocol":"freedom","settings":{}}`)
			}
			in := &config.Input{
				ProfileRoutes:  []config.ProfileRoute{rule},
				ProfileOrdered: true, RoutingMode: "blocked", DiscordVia: "zapret",
				DroutePort: config.DefaultDroutePort, XrayStatsPort: config.DefaultXrayStatsPort,
			}
			cfg := buildPreparedEngineConfig(t, engine, node, in)
			var rules []map[string]any
			if engine == "xray" {
				rules = cfg["routing"].(map[string]any)["rules"].([]map[string]any)
			} else {
				rules = cfg["route"].(map[string]any)["rules"].([]map[string]any)
			}
			blocked := false
			for _, r := range rules {
				raw, _ := json.Marshal(r)
				line := string(raw)
				if rule.Process != "" && strings.Contains(line, "game.exe") && (strings.Contains(line, `"block"`) || strings.Contains(line, `"reject"`)) {
					blocked = true
				}
				if rule.GamePort != 0 && strings.Contains(line, "game-24900") && (strings.Contains(line, `"block"`) || strings.Contains(line, `"reject"`)) {
					blocked = true
				}
			}
			if !blocked {
				t.Fatalf("%s selector %+v not blocked: rules=%+v", engine, rule, rules)
			}
		}
	}
}

func TestPOL135PreserveOrderLegacyBothEnginesRegression27(t *testing.T) {
	for _, engine := range []string{"xray", "sing-box"} {
		t.Run(engine, func(t *testing.T) {
			node := testNode()
			node.Engine = engine
			if engine == "sing-box" {
				node.Outbound = json.RawMessage(`{"type":"vless","server":"a.invalid","server_port":443}`)
			}
			in := &config.Input{
				ProfilePreserveOrder: true,
				ProfileRoutes: []config.ProfileRoute{
					{Target: "sub.auto.example", Path: "proxy", Raw: true},
					{Target: "auto.example", Path: "adaptive", Auto: true},
				},
				UserRoutes:  map[string]any{"example.org": "direct", "sub.example.org": "proxy"},
				RoutingMode: "blocked", DiscordVia: "zapret",
				DroutePort: config.DefaultDroutePort, XrayStatsPort: config.DefaultXrayStatsPort,
			}
			cfg := buildPreparedEngineConfigRaw(t, node, in)
			if got := effectiveFirstOutbound(cfg, engine, "sub.example.org"); got != "direct" {
				t.Fatalf("%s legacy nested raw outbound=%q want direct", engine, got)
			}
			if got := effectiveFirstOutbound(cfg, engine, "sub.auto.example"); got != "proxy" {
				t.Fatalf("%s promoted raw outbound=%q want proxy", engine, got)
			}
		})
	}
}

func TestPOL156PromotedRawProxyDirectOnlyMainBothEnginesRegression27(t *testing.T) {
	for _, engine := range []string{"xray", "sing-box"} {
		t.Run(engine, func(t *testing.T) {
			dir := t.TempDir()
			main := testNode()
			main.Engine = engine
			if engine == "sing-box" {
				main.Outbound = json.RawMessage(`{"type":"vless","server":"a.invalid","server_port":443}`)
			}
			secondary := testNode()
			secondary.Engine = engine
			secondary.Probe = "https://b.invalid/probe"
			if engine == "sing-box" {
				secondary.Outbound = json.RawMessage(`{"type":"direct"}`)
			} else {
				secondary.Outbound = json.RawMessage(`{"protocol":"freedom","settings":{}}`)
			}
			writeNamedNodeMap(t, dir, map[string]component.Node{"B": secondary})
			in := &config.Input{
				ProfileRoutes: []config.ProfileRoute{
					{Target: "bank.example.org", Path: "proxy", Server: "B", Raw: true, RequiresVPN: true},
					{Target: "example.org", Path: "proxy", Auto: true, Policy: true},
				},
				ProfileOrdered: true,
				UserRoutes:     map[string]any{"bank.example.org": "proxy", "example.org": "proxy"},
				RoutingMode:    "blocked", DiscordVia: "zapret",
				DroutePort: config.DefaultDroutePort, XrayStatsPort: config.DefaultXrayStatsPort,
			}
			raw, err := engineConfigFromDir(dir, main, "A", 10810, in)
			if err != nil {
				t.Fatal(err)
			}
			cfg := raw.(map[string]any)
			if engine == "xray" {
				if err := prepareXrayRuntime(cfg, dir, main, 10810, in); err != nil {
					t.Fatal(err)
				}
				rules := cfg["routing"].(map[string]any)["rules"].([]map[string]any)
				if got := xrayRequestOutbound(rules, "bank.example.org", "127.0.0.1"); got != "block" {
					t.Fatalf("xray promoted raw direct-only outbound=%q want block", got)
				}
			} else {
				route := cfg["route"].(map[string]any)
				if got := singRequestOutbound(route["rules"].([]map[string]any), route["final"], "bank.example.org", "127.0.0.1"); got != "block" {
					t.Fatalf("sing promoted raw direct-only outbound=%q want block", got)
				}
			}
		})
	}
}

func TestPOL158ReadinessRejectsForbiddenTargetsBothEnginesRegression27(t *testing.T) {
	for _, engine := range []string{"xray", "sing-box"} {
		for _, tc := range []struct {
			name       string
			directOnly bool
			wantProxy  bool
		}{
			{"fixed-vpn-direct-only", true, false},
			{"fixed-vpn-real-main", false, true},
		} {
			t.Run(engine+"/"+tc.name, func(t *testing.T) {
				node := testNode()
				node.Engine = engine
				if tc.directOnly {
					if engine == "sing-box" {
						node.Outbound = json.RawMessage(`{"type":"direct"}`)
					} else {
						node.Outbound = json.RawMessage(`{"protocol":"freedom","settings":{}}`)
					}
				} else if engine == "sing-box" {
					node.Outbound = json.RawMessage(`{"type":"vless","server":"a.invalid","server_port":443}`)
				}
				node.Probe = "https://bank.example/health"
				node.Probe2 = "https://backup.example/health"
				node.DataProbe = "https://data.example/health"
				in := &config.Input{
					ProfileRoutes: []config.ProfileRoute{
						{Target: "bank.example", Path: "proxy", RequiresVPN: true},
						{Target: "backup.example", Path: "proxy", RequiresVPN: true},
						{Target: "data.example", Path: "proxy", RequiresVPN: true},
					},
					ProfileOrdered: true, RoutingMode: "blocked", DiscordVia: "zapret",
					DroutePort: config.DefaultDroutePort, XrayStatsPort: config.DefaultXrayStatsPort,
				}
				cfg := buildPreparedEngineConfigRaw(t, node, in)
				for _, host := range []string{"bank.example", "backup.example", "data.example"} {
					var got string
					if engine == "xray" {
						rules := cfg["routing"].(map[string]any)["rules"].([]map[string]any)
						got = xrayRequestOutbound(rules, host, "127.0.0.2/32")
					} else {
						route := cfg["route"].(map[string]any)
						got = singRequestOutbound(route["rules"].([]map[string]any), route["final"], host, "127.0.0.2/32")
					}
					if tc.wantProxy && got != "proxy" {
						t.Fatalf("%s readiness %s outbound=%q want proxy", engine, host, got)
					}
					if !tc.wantProxy && got == "proxy" {
						t.Fatalf("%s forbidden readiness %s outbound=%q", engine, host, got)
					}
				}
			})
		}
	}
}

func TestPOL159FullTunnelUnknownVPNConstrainsNativeDirectBothEnginesRegression27(t *testing.T) {
	for _, engine := range []string{"xray", "sing-box"} {
		t.Run(engine, func(t *testing.T) {
			node := testNode()
			node.Engine = engine
			if engine == "sing-box" {
				node.Outbound = json.RawMessage(`{"type":"vless","server":"a.invalid","server_port":443}`)
			}
			node.Policy = &component.Policy{Rules: []component.TrafficRule{
				{Match: "exact", Value: "bank.example", Route: routes.RouteDirect, Priority: 10},
				{Match: "exact", Value: "blocked.example", Route: routes.RouteBlock, Priority: 10},
			}}
			in := &config.Input{
				ProfileRoutes: []config.ProfileRoute{
					{Target: "known.example", Path: "proxy", RequiresVPN: true},
					{Target: "explicit-block.example", Path: "block"},
				},
				ProfileOrdered: true, RoutingMode: "all", TunEnabled: true, DiscordVia: "zapret",
				UnknownPolicyEligible: true, UnknownPolicyVPN: true,
				DroutePort: config.DefaultDroutePort, XrayStatsPort: config.DefaultXrayStatsPort,
			}
			cfg := buildPreparedEngineConfigRaw(t, node, in)
			got := func(host string) string {
				if engine == "xray" {
					rules := cfg["routing"].(map[string]any)["rules"].([]map[string]any)
					for _, rule := range rules {
						if p, ok := rule["port"].(string); ok && p != "" && p != "443" {
							continue
						}
						if _, hasSource := rule["sourceIP"].([]string); hasSource {
							continue
						}
						if inbounds, ok := rule["inboundTag"].([]string); ok && len(inbounds) > 0 {
							inInbound := false
							for _, ib := range inbounds {
								if ib == "in" {
									inInbound = true
								}
							}
							if !inInbound {
								continue
							}
						}
						matched, hasDomain := ruleMatchesDomainList(rule, host)
						if hasDomain && !matched {
							continue
						}
						if _, hasIP := rule["ip"].([]string); hasIP && !hasDomain {
							continue
						}
						if tag, ok := rule["outboundTag"]; ok && tag != nil {
							out := fmt.Sprint(tag)
							if out == "block" {
								return "block"
							}
							return out
						}
					}
					outbounds := cfg["outbounds"].([]map[string]any)
					if len(outbounds) > 0 {
						tag, _ := outbounds[0]["tag"].(string)
						return tag
					}
					return ""
				}
				route := cfg["route"].(map[string]any)
				return singRequestOutbound(route["rules"].([]map[string]any), route["final"], host, "127.0.0.1")
			}
			if tag := got("bank.example"); tag != "proxy" {
				t.Fatalf("%s native direct bank outbound=%q want proxy", engine, tag)
			}
			if tag := got("blocked.example"); tag != "block" {
				t.Fatalf("%s native block outbound=%q want block", engine, tag)
			}
			if tag := got("explicit-block.example"); tag != "block" {
				t.Fatalf("%s explicit block outbound=%q want block", engine, tag)
			}
			if tag := got(config.VerifyHost); tag != "proxy" {
				t.Fatalf("%s internal verify outbound=%q want proxy", engine, tag)
			}
		})
	}
}

func TestPOL159SingEmptyRulesFullTunnelNativeDirectRegression28(t *testing.T) {
	node := testNode()
	node.Engine = "sing-box"
	node.Outbound = json.RawMessage(`{"type":"vless","server":"203.0.113.10","server_port":443}`)
	node.Policy = &component.Policy{Rules: []component.TrafficRule{{
		Match: "exact", Value: "bank.example", Route: routes.RouteDirect, Priority: 10,
	}}}
	in := &config.Input{
		RoutingMode: "all", TunEnabled: true, DiscordVia: "zapret",
		UnknownPolicyEligible: true, UnknownPolicyVPN: true,
		DroutePort: config.DefaultDroutePort, XrayStatsPort: config.DefaultXrayStatsPort,
	}
	raw, err := engineConfigFromDir(t.TempDir(), node, "A", 10810, in)
	if err != nil {
		t.Fatal(err)
	}
	cfg := raw.(map[string]any)
	route := cfg["route"].(map[string]any)
	if route["final"] != "proxy" {
		t.Fatalf("sing default final=%v want proxy", route["final"])
	}
	if got := singRequestOutbound(route["rules"].([]map[string]any), route["final"], "bank.example", "127.0.0.1"); got != "proxy" {
		t.Fatalf("sing native direct override outbound=%q want proxy", got)
	}
	if err := pinFullExits(cfg, "sing-box", "wan-test"); err != nil {
		t.Fatalf("pinFullExits rejected compiled sing config: %v", err)
	}
}

func TestPOL162ExplicitRawProxyNoFallbackBothEnginesRegression28(t *testing.T) {
	for _, engine := range []string{"xray", "sing-box"} {
		t.Run(engine, func(t *testing.T) {
			node := testNode()
			node.Engine = engine
			if engine == "sing-box" {
				node.Outbound = json.RawMessage(`{"type":"direct"}`)
			} else {
				node.Outbound = json.RawMessage(`{"protocol":"freedom","settings":{}}`)
			}
			in := &config.Input{
				ProfileRoutes: []config.ProfileRoute{
					{Target: "corp.example", Path: "proxy", Raw: true, RequiresVPN: true},
					{Target: "corp.example", Path: "proxy", Auto: true, Policy: true},
				},
				ProfileOrdered: true,
				UserRoutes:     map[string]any{"corp.example": "proxy"},
				RoutingMode:    "blocked", DiscordVia: "zapret",
				DroutePort: config.DefaultDroutePort, XrayStatsPort: config.DefaultXrayStatsPort,
			}
			cfg := buildPreparedEngineConfigRaw(t, node, in)
			if got := effectiveFirstOutbound(cfg, engine, "corp.example"); got != "block" {
				t.Fatalf("%s explicit raw proxy outbound=%q want block", engine, got)
			}
		})
	}
}
