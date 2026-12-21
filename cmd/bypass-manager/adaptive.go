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

// Both private inbounds terminate in native exits before any profile rule.
// Their ports stay reserved until the config is complete.
func installAdaptive(cfg map[string]any, engine string, mainPort int, a *daemon.AdaptiveSession, dir, alias string) (func(), error) {
	const host = "127.0.0.1"
	sing := engine == "sing-box"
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
		if err != nil || other.Engine != engine || other.TUN || other.Policy != nil {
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
			primary, allowed, reason := a.PlanFlow(req.FlowID, req.Target(), req.IsUDP())
			// Подтверждённо отказавший выход исключается на cooldown: политика
			// вызывается заново, но не получает его в списке кандидатов.
			if req.Avoid != "" {
				filtered := make([]string, 0, len(allowed))
				for _, t := range allowed {
					if t != req.Avoid {
						filtered = append(filtered, t)
					}
				}
				if primary == req.Avoid {
					primary = ""
					if len(filtered) > 0 {
						primary = filtered[0]
					}
				}
				allowed = filtered
				if len(allowed) == 0 {
					if reason == "" || reason == "confirmed_goodput" {
						reason = "avoided_upstream_unavailable"
					}
				}
			}
			strict := reason == "blocked" || reason == "direct_forbidden" || reason == "proxy_forbidden"
			return flowproxy.RouteDecision{Primary: primary, Allowed: allowed, Reason: reason, Strict: strict, PolicyRevision: a.PolicyRevision(), Generation: a.Epoch(), Scope: "adaptive"}
		}, OnEvent: func(e flowproxy.Event) {
			if e.Type == flowproxy.EventFlowClose {
				a.ReleaseFlow(e.FlowID)
				a.ObserveCloseFlow(e.FlowID, e.Epoch, e.Target, e.Upstream, e.UDP, e.RX, e.TX)
			}
			// Окончательный отказ открытия (без выбранного входа) снимает
			// lease потока; промежуточный отказ кандидата — нет.
			if e.Type == flowproxy.EventConnectError && e.FlowID != 0 && e.Upstream == "" {
				a.ReleaseFlow(e.FlowID)
			}
			if e.Type == flowproxy.EventFirstReply || e.Type == flowproxy.EventConnectError && e.Upstream != "" {
				a.ObserveAt(e.Epoch, e.Target, e.Upstream, e.UDP, e.Type == flowproxy.EventFirstReply)
			}
			if e.Type == flowproxy.EventActionRequired {
				a.PublishActionRequired(e.Target, e.Reason, e.RuleID, e.Actions, e.TTLMS, e.PolicyRevision)
			}
		}})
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
		}
	} else {
		cfg["outbounds"] = append(cfg["outbounds"].([]map[string]any), map[string]any{"protocol": "socks", "tag": "adaptive", "settings": map[string]any{"servers": []any{map[string]any{"address": host, "port": port, "users": []any{map[string]any{"user": "adaptive", "pass": pass}}}}}})
		if a.Mode == "all_captured" {
			rules = append(rules, map[string]any{"type": "field", "network": "tcp,udp", "outboundTag": "adaptive"})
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
	target := netip.AddrPortFrom(ips[0].Unmap(), 443)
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
