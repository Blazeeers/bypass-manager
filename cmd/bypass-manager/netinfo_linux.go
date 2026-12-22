//go:build linux

package main

import (
	"context"
	"net"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/daemon"
	"github.com/Blazeeers/bypass-manager/internal/domain/routing"
)

// linuxNetInfo — определение исходной сети (P1.2.2, P1 §5): маршруты по
// умолчанию v4/v6 из «ip -o route show default» (шлюз, интерфейс, метрика),
// адреса из «ip -o addr show» (только интерфейсов-источников), DNS из
// /etc/resolv.conf; SSID из nmcli для совместимого Current. Собственный TUN
// (bypass-tun-*) и его маршруты/адреса исключаются. События ОС — netlink
// (netinfo_events_linux.go), при недоступности — резервный опрос.
type linuxNetInfo struct{}

func netInfoPort() daemon.NetworkDetector { return linuxNetInfo{} }

func (linuxNetInfo) Snapshot(ctx context.Context) routing.NetworkSnapshot {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	// Индексы интерфейсов — из net.Interfaces (без внешних команд).
	idxByName := map[string]int{}
	if ifs, err := net.Interfaces(); err == nil {
		for _, i := range ifs {
			idxByName[i.Name] = i.Index
		}
	}
	run := func(args ...string) string {
		out, err := exec.CommandContext(ctx, args[0], args[1:]...).Output()
		if err != nil {
			return ""
		}
		return string(out)
	}
	routes4 := parseIPRouteDefaults(run("ip", "-o", "-4", "route", "show", "default"), "4", idxByName)
	routes6 := parseIPRouteDefaults(run("ip", "-o", "-6", "route", "show", "default"), "6", idxByName)
	routes := append(routes4, routes6...)
	addrs := parseIPAddr(run("ip", "-o", "addr", "show"))
	var dns []ifaceDNS
	if b, err := os.ReadFile("/etc/resolv.conf"); err == nil {
		for _, s := range parseResolvConf(string(b)) {
			dns = append(dns, ifaceDNS{Server: s})
		}
	}
	return buildNetworkSnapshot(routes, addrs, dns, nil, nmcliActiveSSID(ctx), "")
}

func (linuxNetInfo) Current(ctx context.Context) (ssid, gateway, mac string) {
	snap := linuxNetInfo{}.Snapshot(ctx)
	return snap.SSID, snap.Gateway, snap.MAC
}

// Watch — события ОС об изменении ссылок, адресов и маршрутов (netlink).
func (linuxNetInfo) Watch(ctx context.Context) <-chan struct{} { return linuxNetworkEvents(ctx) }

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
