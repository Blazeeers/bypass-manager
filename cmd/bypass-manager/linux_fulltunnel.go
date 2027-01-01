package main

import (
	"encoding/hex"
	"net/netip"
	"strconv"
	"strings"

	"github.com/Blazeeers/bypass-manager/internal/component"
)

// linuxFullExclude is the technically minimal exclusion set for the Linux
// full-tunnel bridge: loopback (the engine's local SOCKS listener) and the
// bridge subnet itself. Private networks and DNS are intentionally captured;
// in particular the VPN server address is not exempted, so an application
// cannot bypass policy through it. Coverage is all IPv4 outside these two
// IPv4 prefixes. IPv6 excludes only loopback.
func linuxFullExclude() []string {
	return []string{"127.0.0.0/8", "198.18.0.0/30", "::1/128"}
}

func linuxFullBridgeConfig(name string, port int) (map[string]any, error) {
	cfg, err := component.FullBridgeConfig(component.FullTunnel{Name: name, ProxyPort: port, Exclude: linuxFullExclude()})
	if err != nil {
		return nil, err
	}
	in := cfg["inbounds"].([]any)[0].(map[string]any)
	in["address"] = []string{component.TunnelIP + "/30", component.SplitIPv6 + "/126"}
	in["strict_route"] = true
	return cfg, nil
}

type linuxFullPreflight struct {
	Euid              int
	TunDevice         bool
	OutboundInterface string
	BridgeNameTaken   bool
	TunnelIPInUse     bool
}

func checkFullTunnelAccess(euid int, tunDevice bool) error {
	if euid != 0 && !omarchyNetworkCaps() {
		return &capabilityMissingError{Feature: "Linux full tunnel requires root (CAP_NET_ADMIN) to create TUN and routes"}
	}
	if !tunDevice {
		return &capabilityMissingError{Feature: "Linux /dev/net/tun unavailable"}
	}
	return nil
}

func checkFullTunnelPreflight(p linuxFullPreflight) error {
	if err := checkFullTunnelAccess(p.Euid, p.TunDevice); err != nil {
		return err
	}
	if p.OutboundInterface == "" {
		return &capabilityMissingError{Feature: "Linux full tunnel requires a usable outbound interface"}
	}
	if p.BridgeNameTaken {
		return &capabilityMissingError{Feature: "Linux full tunnel interface name is already in use"}
	}
	if p.TunnelIPInUse {
		return &capabilityMissingError{Feature: "Linux full tunnel address " + component.TunnelIP + " is already in use"}
	}
	return nil
}

const (
	ipv6RouteFlagUp     = 0x0001
	ipv6RouteFlagReject = 0x0200
)

// ipv6BeyondLoopback parses /proc/net/if_inet6 and /proc/net/ipv6_route
// contents. It reports a non-loopback, non-link-local IPv6 address or a live
// (up, non-reject) IPv6 default route on a non-loopback device.
func ipv6BeyondLoopback(ifInet6, ipv6Route string) bool {
	for _, line := range strings.Split(ifInet6, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 6 || fields[5] == "lo" {
			continue
		}
		raw := fields[0]
		if len(raw) != 32 {
			continue
		}
		b, err := hex.DecodeString(raw)
		if err != nil || len(b) != 16 {
			continue
		}
		addr, ok := netip.AddrFromSlice(b)
		if !ok || addr.IsLoopback() || addr.IsLinkLocalUnicast() {
			continue
		}
		return true
	}
	zeros := strings.Repeat("0", 32)
	for _, line := range strings.Split(ipv6Route, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 10 || fields[0] != zeros || fields[1] != "00" || fields[9] == "lo" {
			continue
		}
		flags, err := strconv.ParseUint(fields[8], 16, 32)
		if err != nil || flags&ipv6RouteFlagUp == 0 || flags&ipv6RouteFlagReject != 0 {
			continue
		}
		return true
	}
	return false
}
