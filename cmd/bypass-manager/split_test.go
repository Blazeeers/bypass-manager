package main

import (
	"encoding/json"
	"testing"

	"github.com/Blazeeers/bypass-manager/internal/component"
)

func TestSplitExits(t *testing.T) {
	opts := map[string]any{"tcpNoDelay": true}
	direct := map[string]any{"protocol": "freedom", "streamSettings": map[string]any{"sockopt": opts}}
	local := map[string]any{"tag": "adaptive", "protocol": "socks"}
	cfg := map[string]any{"outbounds": []map[string]any{direct, local}}
	if err := pinSplitExits(cfg, "xray", "wan"); err != nil || opts["interface"] != "wan" || opts["tcpNoDelay"] != true || local["streamSettings"] != nil {
		t.Fatal(err, cfg)
	}
	if pinSplitExits(cfg, "xray", "other") == nil {
		t.Fatal("overrode interface")
	}
	items := []any{json.RawMessage(`{"type":"direct"}`), map[string]any{"type": "socks", "tag": "vpn"}}
	cfg["outbounds"] = items
	if err := pinSplitExits(cfg, "sing-box", "wan"); err != nil {
		t.Fatal(err)
	}
	for _, item := range items {
		if item.(map[string]any)["bind_interface"] != "wan" {
			t.Fatal(item)
		}
	}
	if pinSplitExits(cfg, "sing-box", "other") == nil {
		t.Fatal("overrode interface")
	}
}
func TestSplitCaptureConfig(t *testing.T) {
	cfg, err := component.SplitBridgeConfig("bypass-tun-12ab", 1080)
	if err != nil {
		t.Fatal(err)
	}
	in := cfg["inbounds"].([]any)[0].(map[string]any)
	ex := in["route_exclude_address"].([]string)
	if len(ex) != 2 || ex[0] != "127.0.0.0/8" || ex[1] != "::1/128" || len(in["address"].([]string)) != 2 || in["strict_route"] != true || in["auto_route"] != true {
		t.Fatal(in)
	}
	if _, err := component.SplitBridgeConfig("bypass-tun-12345", 1080); err == nil {
		t.Fatal("long interface accepted")
	}
}
