//go:build linux

package main

import (
	"context"
	"os/exec"
	"strings"

	"github.com/Blazeeers/bypass-manager/internal/daemon"
)

// linuxNetInfo — определение сети (P1.2.2): SSID из nmcli (активная
// wifi-сеть), шлюз из «ip route» (default). MAC не определяется —
// ключ строится по шлюзу.
type linuxNetInfo struct{}

func netInfoPort() daemon.NetworkDetector { return linuxNetInfo{} }

func (linuxNetInfo) Current(ctx context.Context) (ssid, gateway, mac string) {
	return nmcliActiveSSID(ctx), ipRouteGateway(ctx), ""
}

func nmcliActiveSSID(ctx context.Context) string {
	out, err := exec.CommandContext(ctx, "nmcli", "-t", "-f", "ACTIVE,SSID", "dev", "wifi").Output()
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(out), "\n") {
		if after, found := strings.CutPrefix(line, "yes:"); found {
			if name := strings.TrimSpace(after); name != "" && name != "--" {
				return name
			}
		}
	}
	return ""
}

func ipRouteGateway(ctx context.Context) string {
	out, err := exec.CommandContext(ctx, "ip", "route").Output()
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(out), "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 3 && fields[0] == "default" {
			return fields[2]
		}
	}
	return ""
}
