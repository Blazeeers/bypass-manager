package main

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"fmt"
	"github.com/Blazeeers/bypass-manager/internal/component/flowproxy"
	"github.com/Blazeeers/bypass-manager/internal/daemon"
	"net"
	"net/http"
	"net/netip"
	"strconv"
)

func relayPassword() string { var b [32]byte; rand.Read(b[:]); return hex.EncodeToString(b[:]) }

// Both private inbounds terminate in native exits before any profile rule.
// Their ports stay reserved until the config is complete.
func installAdaptive(cfg map[string]any, engine string, mainPort int, a *daemon.AdaptiveSession) (func(), error) {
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
	for _, tag := range []string{"direct", "proxy"} {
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
		Route: func(req flowproxy.Request) (string, error) {
			<-configured
			if reserved[int(req.Addr.Port())] {
				return "", fmt.Errorf("reserved destination")
			}
			return a.Route(req.Target(), req.IsUDP())
		}, Fallback: true, OnEvent: func(e flowproxy.Event) {
			if e.Type == flowproxy.EventFirstReply || e.Type == flowproxy.EventConnectError && e.Upstream != "" {
				a.ObserveAt(e.Epoch, e.Target, e.Upstream, e.UDP, e.Type == flowproxy.EventFirstReply)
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
	a.Check = func(ctx context.Context, h, tag string) (bool, bool) { return checkAdaptive(ctx, h, upstreams[tag]) }
	a.Counts = func() (int64, int64) { return srv.Active(), srv.ActiveUDP() }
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
