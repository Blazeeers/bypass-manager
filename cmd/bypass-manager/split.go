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
	if iface == "" {
		return errors.New("missing split egress")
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
					return errors.New("invalid split outbound")
				}
				items[i] = v
				item = v
			}
			m, ok := item.(map[string]any)
			if !ok {
				return errors.New("unsupported split outbound format")
			}
			exits = append(exits, m)
		}
	}
	if len(exits) == 0 {
		return errors.New("split requires policy outbounds")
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
			if out["detour"] != nil {
				return errors.New("cannot bind detoured split outbound")
			}
			if old := out["bind_interface"]; old != nil && old != iface {
				return errors.New("conflicting outbound interface")
			}
			out["bind_interface"] = iface
		case "xray":
			if out["protocol"] == "blackhole" || out["protocol"] == "dns" {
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
	return nil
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

func openSplitTunnel(ctx context.Context, port int, p *splitPlan) (func() error, error) {
	if p == nil || p.iface == "" {
		return nil, &capabilityMissingError{Feature: "split requires pinned engine exits"}
	}
	if _, err := net.InterfaceByName(p.iface); err != nil {
		return nil, err
	}
	if _, err := net.InterfaceByName(p.name); err == nil {
		return nil, errors.New("split interface already exists")
	}
	cfg, err := component.SplitBridgeConfig(p.name, port)
	if err != nil {
		return nil, err
	}
	release, alive, err := startSplitBridge(p, port, cfg)
	if err != nil {
		return nil, err
	}
	wait, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	for {
		if !alive() {
			return nil, errors.Join(errors.New("split bridge exited"), release())
		}
		if splitReady(p.name) {
			return release, nil
		}
		select {
		case <-wait.Done():
			return nil, errors.Join(wait.Err(), release())
		case <-tick.C:
		}
	}
}
