package main

import (
	"context"
	"net"
	"testing"
)

func TestOmarchyResolverRoute(t *testing.T) {
	for _, full := range []bool{false, true} {
		dns := map[string]any{}
		rules := []map[string]any{{"outboundTag": "block"}, {"outboundTag": "dns", "port": "53"}, {"outboundTag": "direct"}}
		routing := map[string]any{"rules": rules}
		cfg := map[string]any{"routing": routing, "dns": dns, "outbounds": []map[string]any{{"tag": "proxy", "protocol": "freedom"}}}
		if err := pinExits(cfg, "xray", "test0", full); err != nil {
			t.Fatal(err)
		}
		result := routing["rules"].([]map[string]any)
		if !full {
			if len(result) != 3 || dns["tag"] != nil {
				t.Fatal("split policy changed")
			}
			continue
		}
		if len(result) != 4 || result[0]["outboundTag"] != "block" || result[1]["outboundTag"] != "proxy" || result[2]["outboundTag"] != "dns" || result[3]["outboundTag"] != "direct" {
			t.Fatal(result)
		}
		tags := result[1]["inboundTag"].([]string)
		if len(tags) != 1 || tags[0] == "" || tags[0] != dns["tag"] {
			t.Fatal("unscoped resolver rule")
		}
	}
}

func TestOmarchyVLESSBootstrap(t *testing.T) {
	endpoint := map[string]any{"address": "vpn.example"}
	tls := map[string]any{"serverName": "identity.example"}
	out := map[string]any{"protocol": "vless", "settings": map[string]any{"vnext": []any{endpoint}}, "streamSettings": map[string]any{"security": "reality", "realitySettings": tls}}
	lookup := func(ctx context.Context, network, host string) ([]net.IP, error) {
		if network != "ip4" || host != "vpn.example" {
			t.Fatal(network, host)
		}
		return []net.IP{net.ParseIP("127.0.0.1"), net.ParseIP("203.0.113.8")}, nil
	}
	if err := bootstrapVLESS(out, lookup); err != nil || endpoint["address"] != "203.0.113.8" || tls["serverName"] != "identity.example" {
		t.Fatal(err)
	}
	if err := bootstrapVLESS(out, nil); err != nil {
		t.Fatal(err)
	}
	endpoint["address"] = "vpn.example"
	if bootstrapVLESS(out, func(context.Context, string, string) ([]net.IP, error) { return nil, context.DeadlineExceeded }) == nil {
		t.Fatal("unresolved endpoint accepted")
	}
	delete(tls, "serverName")
	if err := bootstrapVLESS(out, nil); err != nil || endpoint["address"] != "vpn.example" {
		t.Fatal(err)
	}
}
