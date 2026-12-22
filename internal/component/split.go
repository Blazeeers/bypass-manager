package component

import "errors"

const SplitIPv6 = "fdfe:dcba:9876::1"

// SplitBridgeConfig captures both families. The local policy engine decides
// the egress per flow. Never exempt a probe or a VPN server for all apps.
func SplitBridgeConfig(name string, port int) (map[string]any, error) {
	cfg, err := FullBridgeConfig(FullTunnel{Name: name, ProxyPort: port})
	if err != nil {
		return nil, err
	}
	if len(name) > 15 {
		return nil, errors.New("split interface name too long")
	}
	in := cfg["inbounds"].([]any)[0].(map[string]any)
	in["address"] = []string{TunnelIP + "/30", SplitIPv6 + "/126"}
	in["route_exclude_address"] = []string{"127.0.0.0/8", "::1/128"}
	in["strict_route"] = true
	return cfg, nil
}
