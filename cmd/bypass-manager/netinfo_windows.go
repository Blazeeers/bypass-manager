//go:build windows

package main

import (
	"context"
	"net"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/daemon"
	"github.com/Blazeeers/bypass-manager/internal/domain/routing"
)

// windowsNetInfo — определение исходной сети (P1.2.2, P1 §5): снимок из
// PowerShell (Get-NetRoute/Get-NetIPAddress/Get-DnsClientServerAddress/
// Get-NetAdapter) — маршруты по умолчанию с индексом и метрикой, адреса
// v4/v6, DNS и MAC без собственного TUN (bypass-tun-*); SSID из netsh wlan
// для совместимого Current. Без PowerShell — резерв: Go net.Interfaces +
// route print + netsh. События ОС — NotifyAddrChange/NotifyRouteChange
// (netinfo_events_windows.go); при их недоступности остаётся редкий опрос.
//
// Ключ сети инвариантен к смене источника снимка в ОБЕ стороны: хранится
// последний принятый снимок любого источника (lastSnap) и признак источника
// (lastFromPS). Снимок другого источника сравнивается через
// samePhysicalConnection по доступным обоим источникам полям (IPv4-маршрут
// по умолчанию, индекс/имя интерфейса, адреса v4, MAC): то же физическое
// подключение — возвращается lastSnap (ключ/epoch/оценки/движок не
// трогаются, даже если источник деградировал ИЛИ восстановился); другое
// подключение — новый снимок становится последним и возвращается. Снимок
// того же источника всегда обновляет lastSnap: смена DNS/IPv6 при рабочем
// PowerShell — реальная смена сети.
type windowsNetInfo struct {
	mu         sync.Mutex
	lastSnap   *routing.NetworkSnapshot
	lastFromPS bool

	// Швы для тестов (nil — реальные источники).
	runPS    func(ctx context.Context) ([]byte, error)
	fallback func(ctx context.Context, ssid string) routing.NetworkSnapshot
	ssidFn   func(ctx context.Context) string
	watch    func(ctx context.Context) <-chan struct{}
}

// sharedWindowsNetInfo — общий экземпляр для daemon и внешнего наблюдателя:
// последний удачный PowerShell-снимок переживает сбой источника в любой
// точке вызова Snapshot.
var sharedWindowsNetInfo = &windowsNetInfo{}

func netInfoPort() daemon.NetworkDetector { return sharedWindowsNetInfo }

func (w *windowsNetInfo) psOutput(ctx context.Context) ([]byte, error) {
	if w.runPS != nil {
		return w.runPS(ctx)
	}
	return exec.CommandContext(ctx, "powershell.exe", "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-Command", windowsNetInfoScript).Output()
}

func (w *windowsNetInfo) ssid(ctx context.Context) string {
	if w.ssidFn != nil {
		return w.ssidFn(ctx)
	}
	return netshWlanSSID(ctx)
}

func (w *windowsNetInfo) fallbackSnapshot(ctx context.Context, ssid string) routing.NetworkSnapshot {
	if w.fallback != nil {
		return w.fallback(ctx, ssid)
	}
	return windowsFallbackSnapshot(ctx, ssid)
}

func (w *windowsNetInfo) Snapshot(ctx context.Context) routing.NetworkSnapshot {
	// Общий бюджет снимка — 8 с: PowerShell до 5 с, резерв до 3 с. Резерв
	// получает собственный контекст: таймаут/сбой PowerShell не должен
	// лишать резервный снимок маршрута и шлюза — иначе
	// samePhysicalConnection не сможет сопоставить его с прежним снимком.
	psCtx, psCancel := context.WithTimeout(ctx, 5*time.Second)
	out, err := w.psOutput(psCtx)
	psCancel()
	if ctx.Err() != nil {
		return w.previousSnapshot()
	}
	ssidCtx, ssidCancel := context.WithTimeout(ctx, 2*time.Second)
	ssid := w.ssid(ssidCtx)
	ssidCancel()
	if ctx.Err() != nil {
		return w.previousSnapshot()
	}
	if err == nil {
		if snap, perr := parsePowerShellNetInfo(out); perr == nil && (len(snap.DefaultRoutes) > 0 || len(snap.Addresses) > 0 || snap.Gateway != "" || snap.MAC != "") {
			snap.SSID = ssid
			return w.accept(snap, true)
		}
	}
	fbCtx, fbCancel := context.WithTimeout(ctx, 3*time.Second)
	defer fbCancel()
	fb := w.fallbackSnapshot(fbCtx, ssid)
	if ctx.Err() != nil {
		return w.previousSnapshot()
	}
	return w.accept(fb, false)
}

// Never publish a cancellation as a lost network or spawn fallback
// processes after a stop request.
func (w *windowsNetInfo) previousSnapshot() routing.NetworkSnapshot {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.lastSnap != nil {
		return *w.lastSnap
	}
	return routing.NetworkSnapshot{}
}

// accept — единая точка принятия снимка: инвариантность ключа к смене
// источника в обе стороны (PowerShell↔резерв). Вызывать без w.mu.
func (w *windowsNetInfo) accept(snap routing.NetworkSnapshot, fromPS bool) routing.NetworkSnapshot {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.lastSnap != nil && w.lastFromPS != fromPS && samePhysicalConnection(*w.lastSnap, snap) {
		// Другой источник описывает то же физическое подключение: держим
		// прежний снимок (ключ/epoch/оценки/движок не меняются).
		return *w.lastSnap
	}
	saved := snap
	w.lastSnap, w.lastFromPS = &saved, fromPS
	return snap
}

func (w *windowsNetInfo) Current(ctx context.Context) (ssid, gateway, mac string) {
	snap := w.Snapshot(ctx)
	return snap.SSID, snap.Gateway, snap.MAC
}

// Watch — события ОС об изменении адресов и маршрутов (iphlpapi).
func (w *windowsNetInfo) Watch(ctx context.Context) <-chan struct{} {
	if w.watch != nil {
		return w.watch(ctx)
	}
	return windowsNetworkEvents(ctx)
}

// windowsFallbackSnapshot — снимок без PowerShell: адреса и MAC из
// net.Interfaces, шлюз из «route print -4 0.0.0.0», SSID из netsh.
func windowsFallbackSnapshot(ctx context.Context, ssid string) routing.NetworkSnapshot {
	var addrs []ifaceAddr
	var macs []ifaceMAC
	ifs, err := net.Interfaces()
	if err == nil {
		for _, i := range ifs {
			if i.Flags&net.FlagLoopback != 0 || routing.IsOwnTUNInterface(i.Name) {
				continue
			}
			if i.Flags&net.FlagUp == 0 {
				continue
			}
			if i.HardwareAddr != nil && len(i.HardwareAddr) > 0 {
				macs = append(macs, ifaceMAC{Iface: i.Name, IfIndex: i.Index, MAC: i.HardwareAddr.String()})
			}
			list, aerr := i.Addrs()
			if aerr != nil {
				continue
			}
			for _, a := range list {
				addrs = append(addrs, ifaceAddr{Iface: i.Name, IfIndex: i.Index, CIDR: a.String()})
			}
		}
	}
	var routes []routing.DefaultRoute
	gw, localIP := "", ""
	out, rerr := exec.CommandContext(ctx, "route", "print", "-4", "0.0.0.0").Output()
	if rerr == nil {
		gw, localIP = parseRoutePrint4Gateway(string(out))
	}
	iface, idx := "", 0
	if localIP != "" {
		if ip := net.ParseIP(localIP); ip != nil {
			for _, i := range ifs {
				list, _ := i.Addrs()
				for _, a := range list {
					if aip, _, err := net.ParseCIDR(a.String()); err == nil && aip.Equal(ip) {
						iface, idx = i.Name, i.Index
					}
				}
			}
		}
	}
	if gw != "" || iface != "" {
		routes = append(routes, routing.DefaultRoute{Family: "4", Gateway: gw, Interface: iface, IfIndex: idx})
	}
	return buildNetworkSnapshot(routes, addrs, nil, macs, ssid, "")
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
