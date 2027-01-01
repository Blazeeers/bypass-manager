package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/component"
	"github.com/Blazeeers/bypass-manager/internal/daemon"
	"github.com/Blazeeers/bypass-manager/internal/domain/routing"
)

// splitPlan is created before any route change. Only the local relay and
// control listeners may keep unbound sockets.
type splitPlan struct {
	name, iface, dir, registry string
	managed, leased            bool
}

func splitInterface(ctx context.Context) (string, error) {
	// A UDP connect to a fixed address can follow a connected prefix on
	// the old interface after the actual default route has moved.
	det, ok := netInfoPort().(interface {
		Snapshot(context.Context) routing.NetworkSnapshot
	})
	if !ok {
		return "", &capabilityMissingError{Feature: "no default route detector"}
	}
	name, ok := det.Snapshot(ctx).CommonUplink()
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if !ok {
		return "", &capabilityMissingError{Feature: "TUN requires a common default interface"}
	}
	iface, err := net.InterfaceByName(name)
	if err != nil || iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
		return "", &capabilityMissingError{Feature: "default interface unavailable"}
	}
	return iface.Name, nil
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
			if skipLocal && runtime.GOOS == "linux" {
				if err := bootstrapVLESS(out, net.DefaultResolver.LookupIP); err != nil {
					return err
				}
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
	if runtime.GOOS == "linux" && engine == "xray" && skipLocal {
		// Keep Xray's own DNS queries out of the port-53 interception loop.
		// Only internal queries use this tag, never an application inbound.
		dns, _ := cfg["dns"].(map[string]any)
		routing, _ := cfg["routing"].(map[string]any)
		rules, _ := routing["rules"].([]map[string]any)
		for i, rule := range rules {
			if rule["outboundTag"] != "dns" || rule["port"] != "53" || dns == nil {
				continue
			}
			const tag = "omarchy-resolver"
			dns["tag"] = tag
			upstream := map[string]any{"type": "field", "inboundTag": []string{tag}, "outboundTag": "proxy"}
			routing["rules"] = slices.Insert(rules, i, upstream)
			break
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
	if runtime.GOOS == "linux" {
		return splitReady(name)
	}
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
	tOpen := time.Now()
	log.Printf("split open: start name=%s port=%d iface=%s", p.name, port, p.iface)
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
	tHelper := time.Now()
	release, alive, err := startSplitBridge(p, port, cfg)
	if err != nil {
		log.Printf("split open: helper failed name=%s stage=%s elapsed=%dms err=%v",
			p.name, ExecutorStartStageCode(err), time.Since(tOpen).Milliseconds(), err)
		return nil, err
	}
	log.Printf("split open: helper OK name=%s helper_ms=%d", p.name, time.Since(tHelper).Milliseconds())
	opts := bridgeWaitOpts{
		timeout: bridgeWaitTimeout, tick: bridgeWaitTick, grace: bridgeWaitGrace,
		logf: log.Printf,
		diag: func() string { return splitBridgeDiag(p.name) },
	}
	if err := waitBridgeWith(ctx, func() bool { return splitReady(p.name) }, alive, release, "split", opts); err != nil {
		log.Printf("split open: failed name=%s stage=%s elapsed=%dms err=%v",
			p.name, ExecutorStartStageCode(err), time.Since(tOpen).Milliseconds(), err)
		return nil, err
	}
	log.Printf("split open: ready name=%s elapsed=%dms", p.name, time.Since(tOpen).Milliseconds())
	return release, nil
}

// Тайминги ожидания моста. Grace нужен, потому что helper уже подтвердил
// готовность (startBridgeChild увидел TunnelIP и живой sing-box), а
// перечисление адаптеров в процессе daemon может отставать на сотни мс
// (Windows). Мгновенное отсутствие адаптера на первых тиках — ещё не смерть
// моста; если адаптер так и не появился за grace — возвращаем прежний код
// bridge_exited (классификатор/контракт не меняется). Если адаптер уже
// появлялся (seenAlive) и исчез — это реальная смерть моста, ошибка сразу.
// Если адаптер жив, но ready не наступает — по общему таймауту 12 с
// возвращается bridge_not_ready (отмена ctx — start_cancelled).
const (
	bridgeWaitTimeout   = 12 * time.Second
	bridgeWaitTick      = 100 * time.Millisecond
	bridgeWaitGrace     = 2 * time.Second
	bridgeWaitLogBudget = 15
)

// bridgeWaitOpts — параметры ожидания моста (тесты используют малые
// тайминги; продакшн-вызов waitBridge оставляет значения по умолчанию).
type bridgeWaitOpts struct {
	timeout time.Duration
	tick    time.Duration
	grace   time.Duration
	logf    func(format string, args ...any)
	diag    func() string
}

// bridgeLog — короткий лог ожидания моста: не больше max строк на вызов,
// по одной строке (без спама при 100-мс тиках).
type bridgeLog struct {
	f        func(format string, args ...any)
	n, limit int
}

func (l *bridgeLog) printf(format string, args ...any) {
	if l == nil || l.f == nil || l.n >= l.limit {
		return
	}
	l.n++
	l.f(format, args...)
}

// splitBridgeDiag — безопасное состояние TUN-адаптера для лога: ошибка
// InterfaceByName (текст), флаг Up, адреса, имена bypass-tun-* (только
// имена, не больше 4). Секретов нет.
func splitBridgeDiag(name string) string {
	iface, err := net.InterfaceByName(name)
	if err != nil {
		return fmt.Sprintf("diag=not_found iface_err=%q", err.Error())
	}
	var addrs []string
	if list, aerr := iface.Addrs(); aerr == nil {
		for _, a := range list {
			if len(addrs) >= 4 {
				break
			}
			addrs = append(addrs, a.String())
		}
	}
	var tun []string
	var ierr error
	if ifs, err := net.Interfaces(); err == nil {
		for _, i := range ifs {
			if strings.HasPrefix(i.Name, "bypass-tun-") {
				if len(tun) < 4 {
					tun = append(tun, i.Name)
				} else {
					tun = append(tun, "…")
					break
				}
			}
		}
	} else {
		ierr = err
	}
	return fmt.Sprintf("diag=found up=%v addrs=[%s] bypass_tun=[%s] nets_err=%v",
		iface.Flags&net.FlagUp != 0, strings.Join(addrs, ","), strings.Join(tun, ","), ierr)
}

func waitBridge(ctx context.Context, ready func() bool, alive func() bool, release func() error, label string) error {
	return waitBridgeWith(ctx, ready, alive, release, label, bridgeWaitOpts{
		timeout: bridgeWaitTimeout, tick: bridgeWaitTick, grace: bridgeWaitGrace, logf: log.Printf,
	})
}

func waitBridgeWith(ctx context.Context, ready func() bool, alive func() bool, release func() error, label string, opts bridgeWaitOpts) error {
	timeout, tickD, grace := opts.timeout, opts.tick, opts.grace
	if timeout <= 0 {
		timeout = bridgeWaitTimeout
	}
	if tickD <= 0 {
		tickD = bridgeWaitTick
	}
	if grace <= 0 {
		grace = bridgeWaitGrace
	}
	blog := &bridgeLog{f: opts.logf, limit: bridgeWaitLogBudget}
	diag := ""
	if opts.diag != nil {
		diag = opts.diag()
	}
	t0 := time.Now()
	wait, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	tick := time.NewTicker(tickD)
	defer tick.Stop()
	seenAlive := false
	ticks := 0
	blog.printf("bridge[%s]: wait start timeout=%s tick=%s grace=%s %s", label, timeout, tickD, grace, diag)
	for {
		ticks++
		isReady := ready()
		isAlive := alive()
		diag = ""
		if opts.diag != nil {
			diag = opts.diag()
		}
		elapsed := time.Since(t0).Milliseconds()
		// Периодические строки тиков не съедают резерв бюджета (4 строки)
		// на переходы и итог: итог (успех/код ошибки) логируется всегда,
		// всего строк на вызов — не больше bridgeWaitLogBudget.
		if blog.n < blog.limit-4 {
			blog.printf("bridge[%s]: tick=%d elapsed=%dms alive=%v ready=%v %s", label, ticks, elapsed, isAlive, isReady, diag)
		}
		// ready важнее alive: адаптер может отсутствовать в перечислении,
		// но уже отвечать признаками готовности (флаг Up + адреса).
		if isReady {
			blog.printf("bridge[%s]: ready ok ticks=%d elapsed=%dms", label, ticks, elapsed)
			return nil
		}
		if isAlive {
			if !seenAlive {
				seenAlive = true
				blog.printf("bridge[%s]: adapter appeared tick=%d elapsed=%dms %s", label, ticks, elapsed, diag)
			}
		} else if seenAlive {
			blog.printf("bridge[%s]: adapter disappeared after alive tick=%d elapsed=%dms %s", label, ticks, elapsed, diag)
			return errors.Join(stageWrap(daemon.ExecutorStageBridgeExited, errors.New(label+" bridge exited")), release())
		} else if elapsed >= grace.Milliseconds() {
			blog.printf("bridge[%s]: adapter never appeared within grace=%s tick=%d elapsed=%dms %s", label, grace, ticks, elapsed, diag)
			return errors.Join(stageWrap(daemon.ExecutorStageBridgeExited, errors.New(label+" bridge exited")), release())
		}
		select {
		case <-wait.Done():
			code := daemon.ExecutorStageBridgeNotReady
			if errors.Is(wait.Err(), context.Canceled) {
				code = daemon.ExecutorStageStartCancelled
			}
			blog.printf("bridge[%s]: wait done tick=%d elapsed=%dms seenAlive=%v err=%v", label, ticks, elapsed, seenAlive, wait.Err())
			return errors.Join(stageWrap(code, wait.Err()), release())
		case <-tick.C:
		}
	}
}

// Resolve the transport endpoint before installing DNS capture. Keep the
// original TLS identity and never exempt the endpoint from the routing policy.
func bootstrapVLESS(out map[string]any, lookup func(context.Context, string, string) ([]net.IP, error)) error {
	if out["protocol"] != "vless" {
		return nil
	}
	stream, _ := out["streamSettings"].(map[string]any)
	security, _ := stream["security"].(string)
	if security != "reality" && security != "tls" {
		return nil
	}
	options, _ := stream[security+"Settings"].(map[string]any)
	if name, _ := options["serverName"].(string); name == "" {
		return nil
	}
	settings, _ := out["settings"].(map[string]any)
	endpoints, _ := settings["vnext"].([]any)
	if len(endpoints) != 1 {
		return nil
	}
	endpoint, _ := endpoints[0].(map[string]any)
	host, _ := endpoint["address"].(string)
	if host == "" || net.ParseIP(host) != nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	ips, err := lookup(ctx, "ip4", host)
	if err == nil {
		for _, ip := range ips {
			if ip.To4() != nil && ip.IsGlobalUnicast() && !ip.IsPrivate() && component.ValidTarget(ip.String()) {
				endpoint["address"] = ip.String()
				return nil
			}
		}
	}
	return errors.New("no public IPv4 for full tunnel endpoint")
}
