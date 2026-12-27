package main

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/Blazeeers/bypass-manager/internal/component"
	"github.com/Blazeeers/bypass-manager/internal/component/flowproxy"
	"github.com/Blazeeers/bypass-manager/internal/daemon"
	"github.com/Blazeeers/bypass-manager/internal/domain/routes"
	"net"
	"net/http"
	"net/netip"
	"strconv"
)

func relayPassword() string { var b [32]byte; rand.Read(b[:]); return hex.EncodeToString(b[:]) }

// resolveUDPTarget принимает числовой "ip:port" либо "host:port": quality_udp_target
// валидируется как host:port, а UDP-клиент SOCKS5 работает только с адресом.
// Имя резолвится один раз на пробу, предпочтение — IPv4.
func resolveUDPTarget(ctx context.Context, addr string) (netip.AddrPort, error) {
	if target, err := netip.ParseAddrPort(addr); err == nil {
		return target, nil
	}
	host, portStr, err := net.SplitHostPort(addr)
	if err != nil {
		return netip.AddrPort{}, err
	}
	port, err := strconv.ParseUint(portStr, 10, 16)
	if err != nil {
		return netip.AddrPort{}, err
	}
	ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	if err != nil {
		return netip.AddrPort{}, err
	}
	if len(ips) == 0 {
		return netip.AddrPort{}, fmt.Errorf("no addresses for %s", host)
	}
	chosen := ips[0]
	for _, ip := range ips {
		if ip.Unmap().Is4() {
			chosen = ip
			break
		}
	}
	return netip.AddrPortFrom(chosen.Unmap(), uint16(port)), nil
}

func adaptiveCatchAllRule(engine string) map[string]any {
	if engine == "sing-box" {
		return map[string]any{"action": "route", "network": []string{"tcp", "udp"}, "outbound": "adaptive"}
	}
	return map[string]any{"type": "field", "network": "tcp,udp", "outboundTag": "adaptive"}
}

func insertAdaptiveCatchAll(rules []map[string]any, engine string, policyManaged bool, activeNative []daemon.NativePolicyRule, nativeExact bool) []map[string]any {
	catchAll := adaptiveCatchAllRule(engine)
	if engine == "sing-box" {
		if !policyManaged || len(activeNative) == 0 {
			return rules
		}
		idx := -1
		if nativeExact {
			idx = len(rules) - len(activeNative)
		} else {
			for i, rule := range rules {
				if _, native := rule["outbound"].(routes.Route); native {
					idx = i
					break
				}
			}
			if idx < 0 {
				for i := len(rules) - 1; i >= 0; i-- {
					if nativeRouteName(rules[i]["action"]) == "reject" {
						idx = i
						break
					}
				}
			}
		}
		if idx < 0 {
			idx = len(rules)
		}
		return append(rules[:idx], append([]map[string]any{catchAll}, rules[idx:]...)...)
	}
	if !policyManaged {
		return append(rules, catchAll)
	}
	xrayRuleHasDomain := func(rule map[string]any) bool {
		for _, key := range []string{"domain", "domain_suffix"} {
			values, _ := rule[key].([]string)
			for _, value := range values {
				if value != "" {
					return true
				}
			}
		}
		return false
	}
	opaqueTail := func(rule map[string]any) bool {
		m := ruleMatcherOf(rule, "xray")
		if !m.opaque {
			return false
		}
		path := nativeRulePath(rule, "xray")
		if path == "direct" {
			return true
		}
		// IP-only opaque geodata cannot be intersected statically with native
		// blocks; keep it behind native rules and the adaptive relay. Opaque
		// proxy groups with domain matchers (including geosite) remain explicit
		// and must stay ahead of the catch-all.
		return path == "proxy" && !xrayRuleHasDomain(rule)
	}
	boundary := len(rules)
	for i, rule := range rules {
		if isNativeXrayConfigRule(rule) || opaqueTail(rule) {
			boundary = i
			break
		}
	}
	var lateExplicit, tail []map[string]any
	for _, rule := range rules[boundary:] {
		if isNativeXrayConfigRule(rule) || opaqueTail(rule) {
			tail = append(tail, rule)
		} else {
			lateExplicit = append(lateExplicit, rule)
		}
	}
	// Opaque domain geodata cannot be statically intersected with native
	// rules. Keep explicit forced-proxy groups ahead of the catch-all, but
	// project only effective native domain blocks ahead of them so geosite-only
	// members are blocked. Earlier native exceptions get narrowed guards for
	// their overlaps, while unrelated native direct/proxy rules stay behind the
	// managed relay. Guard rules use plain string tags to avoid duplicate native
	// policy extraction.
	var nativeBlockGuards []map[string]any
	if len(lateExplicit) > 0 {
		hasOpaqueExplicit := false
		for _, rule := range lateExplicit {
			if ruleMatcherOf(rule, "xray").opaque {
				hasOpaqueExplicit = true
				break
			}
		}
		if hasOpaqueExplicit {
			var nativeRules []map[string]any
			for _, rule := range tail {
				if isNativeXrayConfigRule(rule) {
					nativeRules = append(nativeRules, rule)
				}
			}
			seen := map[string]bool{}
			emit := func(guard map[string]any) {
				encoded, _ := json.Marshal(guard)
				key := string(encoded)
				if seen[key] {
					return
				}
				seen[key] = true
				nativeBlockGuards = append(nativeBlockGuards, guard)
			}
			for i, rule := range nativeRules {
				path := nativeRulePath(rule, "xray")
				m := ruleMatcherOf(rule, "xray")
				if path == "block" && len(m.domains) > 0 {
					guard := cloneRule(rule)
					setRuleAction(guard, "xray", path)
					emit(guard)
					continue
				}
				if path == "block" || len(m.domains) == 0 {
					continue
				}
				for _, later := range nativeRules[i+1:] {
					if nativeRulePath(later, "xray") != "block" {
						continue
					}
					blockMatcher := ruleMatcherOf(later, "xray")
					if len(blockMatcher.domains) == 0 {
						continue
					}
					var intersections []domainMatcher
					for _, earlierDomain := range m.domains {
						for _, blockDomain := range blockMatcher.domains {
							if inter, ok := domainIntersection(earlierDomain, blockDomain); ok {
								intersections = append(intersections, inter)
							}
						}
					}
					if len(intersections) == 0 {
						continue
					}
					guard := cloneRule(rule)
					setRuleMatcher(guard, "xray", ruleMatcher{domains: intersections})
					// Non-block exceptions must go through the managed relay so the
					// active policy still constrains their precedence.
					setRuleAction(guard, "xray", "adaptive")
					emit(guard)
				}
			}
		}
	}
	next := make([]map[string]any, 0, len(rules)+1+len(nativeBlockGuards))
	next = append(next, rules[:boundary]...)
	next = append(next, nativeBlockGuards...)
	next = append(next, lateExplicit...)
	next = append(next, catchAll)
	next = append(next, tail...)
	return next
}

// Both private inbounds terminate in native exits before any profile rule.
// Their ports stay reserved until the config is complete.
func installAdaptive(cfg map[string]any, engine string, mainPort int, a *daemon.AdaptiveSession, dir, alias string, providedNative ...daemon.NativePolicyRule) (func(), error) {
	const host = "127.0.0.1"
	sing := engine == "sing-box"
	activeNative := providedNative
	nativeExact := len(providedNative) > 0
	if len(activeNative) == 0 {
		activeNative = nativePolicyRulesFromConfig(cfg, engine)
	}
	if a != nil {
		a.SetMainOutboundDirect(mainOutboundDirectOnly(cfg, engine))
		if len(activeNative) > 0 {
			a.SetNativePolicyRules(activeNative)
		}
	}
	section := "routing"
	if sing {
		section = "route"
	}
	routing := cfg[section].(map[string]any)
	rules, _ := routing["rules"].([]map[string]any)
	upstreams := map[string]flowproxy.UpstreamConfig{}
	reserved := map[int]bool{mainPort: true}
	tags := []string{"direct", "proxy"}
	exits, limit := a.AlternateExits()
	var enabled []daemon.AlternateExit
	seen := map[string]bool{alias: true}
	for _, x := range exits {
		if len(enabled) >= limit {
			break
		}
		if seen[x.Alias] {
			continue
		}
		other, err := component.Load(dir, x.Alias)
		if err != nil || other.Engine != engine || other.TUN || other.Policy != nil || nodeOutboundDirectOnly(other) {
			continue
		}
		var out map[string]any
		if json.Unmarshal(other.Outbound, &out) != nil || len(out) == 0 {
			continue
		}
		kind := out["protocol"]
		if sing {
			kind = out["type"]
		}
		switch kind {
		case "vless", "vmess", "shadowsocks", "trojan", "socks", "http", "hysteria2", "tuic":
		default:
			continue
		}
		x.Tag = "vpn-" + relayPassword()[:12]
		out["tag"] = x.Tag
		if sing {
			cfg["outbounds"] = append(cfg["outbounds"].([]any), out)
		} else {
			cfg["outbounds"] = append(cfg["outbounds"].([]map[string]any), out)
		}
		tags = append(tags, x.Tag)
		enabled = append(enabled, x)
		seen[x.Alias] = true
	}
	for _, tag := range tags {
		ln, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			return nil, err
		}
		defer ln.Close()
		port := ln.Addr().(*net.TCPAddr).Port
		if reserved[port] {
			return nil, fmt.Errorf("service port conflict")
		}
		reserved[port] = true
		pass := relayPassword()
		upstreams[tag] = flowproxy.UpstreamConfig{Tag: tag, Addr: ln.Addr().String(), Username: "relay", Password: pass}
		name := "private-" + tag
		if sing {
			cfg["inbounds"] = append(cfg["inbounds"].([]any), map[string]any{"type": "socks", "tag": name, "listen": host, "listen_port": port, "users": []any{map[string]any{"username": "relay", "password": pass}}})
			rules = append([]map[string]any{{"inbound": []string{name}, "action": "route", "outbound": tag}}, rules...)
		} else {
			cfg["inbounds"] = append(cfg["inbounds"].([]map[string]any), map[string]any{"protocol": "socks", "tag": name, "listen": host, "port": port, "settings": map[string]any{"auth": "password", "udp": true, "ip": host, "accounts": []any{map[string]any{"user": "relay", "pass": pass}}}})
			rules = append([]map[string]any{{"type": "field", "inboundTag": []string{name}, "outboundTag": tag}}, rules...)
		}
	}
	pass := relayPassword()
	configured := make(chan struct{})
	defer close(configured)
	srv, err := flowproxy.NewServer(flowproxy.ServerOptions{Epoch: a.Epoch, ListenAddr: host + ":0", Username: "adaptive", Password: pass, Upstreams: upstreams, UDPIdleSeconds: a.Idle,
		// Decide заменяет Route+Fallback: движок пробует только пути из
		// allowed, безусловного резерва direct→proxy больше нет.
		Decide: func(req flowproxy.Request) flowproxy.RouteDecision {
			<-configured
			primary, allowed, reason, policyOwned := a.PlanFlowOwned(req.FlowID, req.Target(), req.IsUDP())
			// Подтверждённо отказавший выход исключается на cooldown: политика
			// вызывается заново, но не получает его в списке кандидатов.
			primary, allowed, reason = daemon.FilterAvoidDecision(primary, allowed, reason, req.Avoid, policyOwned)
			strict := daemon.DecisionStrict(reason)
			return flowproxy.RouteDecision{Primary: primary, Allowed: allowed, Reason: reason, Strict: strict, PolicyRevision: a.PolicyRevision(), Generation: a.Epoch(), Scope: "adaptive"}
		}, OnEvent: func(e flowproxy.Event) {
			if e.Type == flowproxy.EventFlowClose {
				a.ReleaseFlow(e.FlowID)
				a.ObserveCloseFlow(e.FlowID, e.Epoch, e.Target, e.Upstream, e.UDP, e.RX, e.TX)
			}
			if e.Type == flowproxy.EventConnectOK {
				a.BindFlowUpstream(e.FlowID, e.Upstream)
			}
			if e.Type == flowproxy.EventConnectError && e.FlowID != 0 {
				if e.Upstream == "" {
					a.ReleaseFlow(e.FlowID)
				} else {
					a.FailFlowUpstream(e.FlowID, e.Upstream)
				}
			}
			if e.Type == flowproxy.EventConnectSkipped && e.FlowID != 0 && e.Upstream != "" {
				a.ReleaseUpstreamReservation(e.FlowID, e.Upstream)
			}
			if e.Type == flowproxy.EventFirstReply {
				a.ConfirmFlowUpstream(e.FlowID, e.Upstream)
			}
			if e.Type == flowproxy.EventFirstReply || e.Type == flowproxy.EventConnectError && e.Upstream != "" {
				a.ObserveAt(e.Epoch, e.Target, e.Upstream, e.UDP, e.Type == flowproxy.EventFirstReply)
			}
			if e.Type == flowproxy.EventActionRequired {
				a.PublishActionRequired(e.Target, e.Reason, e.RuleID, e.Actions, e.TTLMS, e.PolicyRevision)
			}
		}, AuthorizeAttempt: a.UpstreamAuthorizedAttempt})
	if err != nil {
		return nil, err
	}
	addr, err := srv.Listen()
	if err != nil {
		return nil, err
	}
	_, portStr, _ := net.SplitHostPort(addr)
	port, _ := strconv.Atoi(portStr)
	if reserved[port] {
		srv.Close()
		return nil, fmt.Errorf("relay port conflict")
	}
	reserved[port] = true
	if len(enabled) > 0 {
		// UDP-пробы идут к тому же приватному SOCKS5-входу движка, но своей
		// ассоциацией: UDP ASSOCIATE от клиента напрямую к inbound движка
		// (Xray inbound уже с udp:true). Отказ движка в ASSOCIATE — это
		// ошибка пробы (probe_failed), а не отсутствие UDP-диала.
		a.ConfigureExitsWithUDP(enabled, func(ctx context.Context, tag, addr string) (net.Conn, error) {
			target, err := netip.ParseAddrPort(addr)
			if err != nil {
				return nil, err
			}
			up, ok := upstreams[tag]
			if !ok {
				return nil, errors.New("unknown upstream")
			}
			return flowproxy.DialUpstreamEstablished(ctx, nil, up, target, "")
		}, func(ctx context.Context, tag, addr string) (net.Conn, error) {
			up, ok := upstreams[tag]
			if !ok {
				return nil, fmt.Errorf("unknown upstream: %s", tag)
			}
			target, err := resolveUDPTarget(ctx, addr)
			if err != nil {
				return nil, err
			}
			return flowproxy.DialUpstreamUDP(ctx, nil, up, target)
		})
	}
	a.Check = func(ctx context.Context, h, tag string) (bool, bool) { return checkAdaptive(ctx, h, upstreams[tag]) }
	a.CheckPinned = func(ctx context.Context, h string, addr netip.Addr, tag string) (bool, bool) {
		return checkAdaptiveAt(ctx, h, addr, upstreams[tag])
	}
	a.Counts = func() (int64, int64) { return srv.Active(), srv.ActiveUDP() }
	a.Flows = func() []daemon.ConnectionInfo {
		infos := srv.Flows()
		out := make([]daemon.ConnectionInfo, 0, len(infos))
		for _, f := range infos {
			out = append(out, daemon.ConnectionInfo{
				FlowID: f.FlowID, Epoch: f.Epoch, UDP: f.UDP, Target: f.Target, Upstream: f.Upstream,
				RX: f.RX, TX: f.TX, UDPRX: f.UDPRX, UDPTX: f.UDPTX,
				FirstReplyAt: f.FirstByteAt, LastActivity: f.LastActivity, StartedAt: f.StartedAt,
				RXRate: f.RXRate, TXRate: f.TXRate,
			})
		}
		return out
	}
	if sing {
		cfg["outbounds"] = append(cfg["outbounds"].([]any), map[string]any{"type": "socks", "tag": "adaptive", "server": host, "server_port": port, "version": "5", "username": "adaptive", "password": pass})
		if a.Mode == "all_captured" {
			routing["final"] = "adaptive"
			rules = insertAdaptiveCatchAll(rules, engine, a.PolicyManagedUnknown(), activeNative, nativeExact)
		}
	} else {
		cfg["outbounds"] = append(cfg["outbounds"].([]map[string]any), map[string]any{"protocol": "socks", "tag": "adaptive", "settings": map[string]any{"servers": []any{map[string]any{"address": host, "port": port, "users": []any{map[string]any{"user": "adaptive", "pass": pass}}}}}})
		if a.Mode == "all_captured" {
			rules = insertAdaptiveCatchAll(rules, engine, a.PolicyManagedUnknown(), activeNative, nativeExact)
		}
	}
	routing["rules"] = rules
	// Сессия становится маршрутизируемой только теперь, когда все входы и
	// зарезервированные порты (mainPort, приватные выходы, сам relay) известны.
	a.Arm(reserved)
	return func() { a.Retire(); srv.Close() }, nil
}

// Pin the validated address for the duration of a check. No redirects,
// environment proxy, credentials or application payloads are forwarded.
func checkAdaptive(ctx context.Context, host string, up flowproxy.UpstreamConfig) (bool, bool) {
	ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	if err != nil || len(ips) == 0 {
		return false, false
	}
	for _, addr := range ips {
		ip := addr.Unmap()
		if !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.IsLoopback() || netip.MustParsePrefix("100.64.0.0/10").Contains(ip) {
			return false, false
		}
	}
	return checkAdaptiveAt(ctx, host, ips[0].Unmap(), up)
}

func checkAdaptiveAt(ctx context.Context, host string, pinned netip.Addr, up flowproxy.UpstreamConfig) (bool, bool) {
	ip := pinned.Unmap()
	if !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.IsLoopback() || netip.MustParsePrefix("100.64.0.0/10").Contains(ip) {
		return false, false
	}
	target := netip.AddrPortFrom(ip, 443)
	tr := &http.Transport{DisableKeepAlives: true, MaxResponseHeaderBytes: 32768, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return flowproxy.DialUpstreamEstablished(ctx, nil, up, target, "")
	}}
	defer tr.CloseIdleConnections()
	req, err := http.NewRequestWithContext(ctx, "GET", "https://"+host+"/", nil)
	if err != nil {
		return false, false
	}
	resp, err := tr.RoundTrip(req)
	if err != nil {
		var cert *tls.CertificateVerificationError
		return false, !errors.As(err, &cert)
	}
	resp.Body.Close()
	if resp.StatusCode == 407 || resp.StatusCode >= 500 {
		return false, false
	}
	return resp.StatusCode != 451, true
}
