package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"strings"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/component"
	"github.com/Blazeeers/bypass-manager/internal/daemon"
)

// splitPlan is created before any route change. Only the local relay and
// control listeners may keep unbound sockets.
type splitPlan struct {
	name, iface, dir, registry string
	managed, leased            bool
}

func splitInterface(ctx context.Context) (string, error) {
	var selected string
	for _, dst := range []string{"192.0.2.1:9", "[2001:db8::1]:9"} {
		// UDP connect selects a source without transmitting a packet.
		c, err := (&net.Dialer{}).DialContext(ctx, "udp", dst)
		if err != nil {
			continue
		}
		src := c.LocalAddr().(*net.UDPAddr).IP
		c.Close()
		ifs, err := net.Interfaces()
		if err != nil {
			return "", err
		}
		var found string
		for _, i := range ifs {
			if i.Flags&net.FlagUp == 0 || i.Flags&net.FlagLoopback != 0 || strings.HasPrefix(i.Name, "bypass-tun-") {
				continue
			}
			addrs, err := i.Addrs()
			if err != nil {
				continue
			}
			for _, a := range addrs {
				ip, _, _ := net.ParseCIDR(a.String())
				if ip.Equal(src) {
					found = i.Name
				}
			}
		}
		if found == "" || selected != "" && found != selected {
			return "", &capabilityMissingError{Feature: "split requires a common outbound interface"}
		}
		selected = found
	}
	if selected == "" {
		return "", &capabilityMissingError{Feature: "no usable default interface"}
	}
	return selected, nil
}

func pinSplitExits(cfg map[string]any, engine, iface string) error {
	return pinExits(cfg, engine, iface, false)
}

// pinFullExits pins the Linux full-tunnel engine's external outbounds to the
// physical uplink before routes change. Local loopback outbounds (a local
// relay/SOCKS server) stay unbound: binding them to the uplink would break
// the relay path.
func pinFullExits(cfg map[string]any, engine, iface string) error {
	return pinExits(cfg, engine, iface, true)
}

func pinExits(cfg map[string]any, engine, iface string, skipLocal bool) error {
	label := "split"
	if skipLocal {
		label = "full tunnel"
	}
	if iface == "" {
		return errors.New("missing " + label + " egress")
	}
	var exits []map[string]any
	switch items := cfg["outbounds"].(type) {
	case []map[string]any:
		exits = items
	case []any:
		for i, item := range items {
			if raw, ok := item.(json.RawMessage); ok {
				var v map[string]any
				if err := json.Unmarshal(raw, &v); err != nil || v == nil {
					return errors.New("invalid " + label + " outbound")
				}
				items[i] = v
				item = v
			}
			m, ok := item.(map[string]any)
			if !ok {
				return errors.New("unsupported " + label + " outbound format")
			}
			exits = append(exits, m)
		}
	}
	if len(exits) == 0 {
		return errors.New(label + " requires policy outbounds")
	}
	for _, out := range exits {
		if out["tag"] == "adaptive" {
			continue
		}
		switch engine {
		case "sing-box":
			if out["type"] == "block" || out["type"] == "dns" {
				continue
			}
			if skipLocal && loopbackSingBoxOutbound(out) {
				continue
			}
			if out["detour"] != nil {
				return errors.New("cannot bind detoured " + label + " outbound")
			}
			if old := out["bind_interface"]; old != nil && old != iface {
				return errors.New("conflicting outbound interface")
			}
			out["bind_interface"] = iface
		case "xray":
			// Xray's dns section has no per-interface binding; its internal
			// resolver is not pinned here. Full-tunnel DNS pinning is a
			// sing-box guarantee only (docs/progress/tun-readiness.md).
			if out["protocol"] == "blackhole" || out["protocol"] == "dns" {
				continue
			}
			if skipLocal && containsLoopbackAddress(out["settings"]) {
				continue
			}
			settings := out
			for _, key := range []string{"streamSettings", "sockopt"} {
				if settings[key] == nil {
					settings[key] = map[string]any{}
				}
				next, ok := settings[key].(map[string]any)
				if !ok {
					return fmt.Errorf("invalid %s", key)
				}
				settings = next
			}
			if old := settings["interface"]; old != nil && old != iface {
				return errors.New("conflicting outbound interface")
			}
			settings["interface"] = iface
		default:
			return errors.New("unsupported split engine")
		}
	}
	if engine == "sing-box" {
		if err := pinSingBoxDNS(cfg, iface); err != nil {
			return err
		}
	}
	return nil
}

func loopbackSingBoxOutbound(out map[string]any) bool {
	server, ok := out["server"].(string)
	return ok && loopbackHost(server)
}

func containsLoopbackAddress(value any) bool {
	switch v := value.(type) {
	case map[string]any:
		for key, item := range v {
			if key == "address" || key == "server" {
				if s, ok := item.(string); ok && loopbackHost(s) {
					return true
				}
			}
			if containsLoopbackAddress(item) {
				return true
			}
		}
	case []any:
		for _, item := range v {
			if containsLoopbackAddress(item) {
				return true
			}
		}
	case []map[string]any:
		for _, item := range v {
			if containsLoopbackAddress(item) {
				return true
			}
		}
	}
	return false
}

func loopbackHost(host string) bool {
	host = strings.TrimSpace(strings.Trim(host, "[]"))
	if strings.EqualFold(host, "localhost") || strings.EqualFold(host, "localhost.") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func splitReady(name string) bool {
	i, err := net.InterfaceByName(name)
	if err != nil || i.Flags&net.FlagUp == 0 {
		return false
	}
	addrs, err := i.Addrs()
	if err != nil {
		return false
	}
	var v4, v6 bool
	for _, a := range addrs {
		ip, _, _ := net.ParseCIDR(a.String())
		v4 = v4 || ip.String() == component.TunnelIP
		v6 = v6 || ip.String() == component.SplitIPv6
	}
	return v4 && v6
}

func fullTunnelReady(name string) bool {
	i, err := net.InterfaceByName(name)
	if err != nil || i.Flags&net.FlagUp == 0 {
		return false
	}
	addrs, err := i.Addrs()
	if err != nil {
		return false
	}
	for _, a := range addrs {
		ip, _, _ := net.ParseCIDR(a.String())
		if ip.String() == component.TunnelIP {
			return true
		}
	}
	return false
}

func openSplitTunnel(ctx context.Context, port int, p *splitPlan) (func() error, error) {
	if p == nil || p.iface == "" {
		return nil, &capabilityMissingError{Feature: "split requires pinned engine exits"}
	}
	if _, err := net.InterfaceByName(p.iface); err != nil {
		return nil, stageWrap(daemon.ExecutorStageSplitInterfaceMissing, err)
	}
	if _, err := net.InterfaceByName(p.name); err == nil {
		return nil, stageWrap(daemon.ExecutorStageSplitInterfaceExists, errors.New("split interface already exists"))
	}
	cfg, err := component.SplitBridgeConfig(p.name, port)
	if err != nil {
		return nil, stageWrap(daemon.ExecutorStageBridgeConfigInvalid, err)
	}
	release, alive, err := startSplitBridge(p, port, cfg)
	if err != nil {
		return nil, err
	}
	if err := waitBridge(ctx, func() bool { return splitReady(p.name) }, alive, release, "split"); err != nil {
		return nil, err
	}
	return release, nil
}

func waitBridge(ctx context.Context, ready func() bool, alive func() bool, release func() error, label string) error {
	wait, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	for {
		if !alive() {
			return errors.Join(stageWrap(daemon.ExecutorStageBridgeExited, errors.New(label+" bridge exited")), release())
		}
		if ready() {
			return nil
		}
		select {
		case <-wait.Done():
			code := daemon.ExecutorStageBridgeNotReady
			if errors.Is(wait.Err(), context.Canceled) {
				code = daemon.ExecutorStageStartCancelled
			}
			return errors.Join(stageWrap(code, wait.Err()), release())
		case <-tick.C:
		}
	}
}
