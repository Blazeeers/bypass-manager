//go:build windows

package main

import (
	"context"
	"os/exec"
	"strings"

	"github.com/Blazeeers/bypass-manager/internal/daemon"
)

// windowsNetInfo — определение сети (P1.2.2): SSID из «netsh wlan show
// interfaces», шлюз из «route print 0.0.0.0». MAC шлюза не определяется
// (подбор адаптера по маршруту ненадёжен без живой проверки) — ключ
// сети строится по шлюзу (приоритет MAC→шлюз→SSID это допускает).
type windowsNetInfo struct{}

func netInfoPort() daemon.NetworkDetector { return windowsNetInfo{} }

func (windowsNetInfo) Current(ctx context.Context) (ssid, gateway, mac string) {
	return netshWlanSSID(ctx), routePrintGateway(ctx), ""
}

func netshWlanSSID(ctx context.Context) string {
	out, err := exec.CommandContext(ctx, "netsh", "wlan", "show", "interfaces").Output()
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(out), "\n") {
		if !strings.HasPrefix(strings.TrimSpace(line), "SSID") {
			continue
		}
		if _, after, found := strings.Cut(line, ":"); found {
			if name := strings.TrimSpace(after); name != "" {
				return name
			}
		}
	}
	return ""
}

func routePrintGateway(ctx context.Context) string {
	out, err := exec.CommandContext(ctx, "route", "print", "0.0.0.0").Output()
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(out), "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "0.0.0.0") {
			fields := strings.Fields(trimmed)
			if len(fields) >= 3 && fields[0] == "0.0.0.0" && fields[1] == "0.0.0.0" {
				return fields[2]
			}
		}
	}
	return ""
}
