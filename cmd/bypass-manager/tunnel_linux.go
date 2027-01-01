//go:build linux

package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/component"
	"github.com/Blazeeers/bypass-manager/internal/modulestore"
)

// linuxBridgeSpec describes the shared Linux bridge launch for full and split.
type linuxBridgeSpec struct {
	mode     string
	dir      string
	registry string
	name     string
	iface    string
	managed  bool
	leased   bool
}

// startLinuxBridge launches the pinned sing-box TUN bridge. leased means the
// caller already holds the sing-box module lease (the main engine is
// sing-box), so the bridge must not take it again. The returned release is
// idempotent: it releases the lease, lets sing-box remove its own policy
// routing, and confirms that the TUN interface disappeared. alive reflects the
// bridge child process, not a stored success flag.
func startLinuxBridge(spec linuxBridgeSpec, cfg map[string]any) (func() error, func() bool, error) {
	if spec.name == "" {
		return nil, nil, &capabilityMissingError{Feature: spec.mode + " bridge requires an interface name"}
	}
	if spec.iface == "" {
		return nil, nil, &capabilityMissingError{Feature: spec.mode + " bridge requires an outbound interface"}
	}
	iface, err := net.InterfaceByName(spec.iface)
	if err != nil || iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 || strings.HasPrefix(iface.Name, "bypass-tun-") {
		return nil, nil, &capabilityMissingError{Feature: spec.mode + " bridge outbound interface unavailable"}
	}
	if _, err := os.Stat("/dev/net/tun"); err != nil {
		return nil, nil, &capabilityMissingError{Feature: "Linux /dev/net/tun unavailable"}
	}
	if _, err := exec.LookPath("ip"); err != nil {
		return nil, nil, &capabilityMissingError{Feature: "Linux bridge requires iproute2 (ip) to clean policy rules"}
	}
	// Snapshot policy rules before sing-box starts: on SIGKILL sing-tun cannot
	// remove its auto_route rules, so release removes only what appeared here.
	rulesBefore, err := captureBridgeRules()
	if err != nil {
		return nil, nil, &capabilityMissingError{Feature: "cannot snapshot Linux policy rules: " + err.Error()}
	}
	var unlock func()
	if !spec.leased && spec.registry != "" {
		unlock, err = modulestore.New(spec.registry).Lease("sing-box")
		if err != nil {
			return nil, nil, err
		}
		defer func() {
			if unlock != nil {
				unlock()
			}
		}()
	}
	dir, err := engineDir(spec.dir, spec.registry, "sing-box", spec.managed)
	if err != nil {
		return nil, nil, err
	}
	// Do not take over a rule block already used by another VPN.
	if os.Getenv("OMARCHY_TUN_SERVICE") == "1" && os.Getenv("RUNTIME_DIRECTORY") != "" {
		for _, rule := range rulesBefore {
			if bridgeOwnedRule(rule) {
				return nil, nil, errors.New("policy routing block already in use")
			}
		}
		path := filepath.Join(os.Getenv("RUNTIME_DIRECTORY"), "bridge")
		tmp, err := os.CreateTemp(filepath.Dir(path), ".bridge-*")
		if err != nil {
			return nil, nil, err
		}
		defer os.Remove(tmp.Name())
		_, writeErr := tmp.WriteString(spec.name)
		if err = errors.Join(writeErr, tmp.Close()); err != nil {
			return nil, nil, err
		}
		if err = os.Rename(tmp.Name(), path); err != nil {
			return nil, nil, err
		}
	}
	// StartLinuxBridge verifies the pinned executable digest before spawning.
	child, err := component.StartLinuxBridge(dir, cfg)
	if err != nil {
		return nil, nil, err
	}
	lease := unlock
	unlock = nil
	name, mode := spec.name, spec.mode
	release := sync.OnceValue(func() error {
		if lease != nil {
			defer lease()
		}
		stopErr := child.StopBridge()
		var errs []error
		errs = append(errs, stopErr)
		if !waitInterfaceGone(name, 2*time.Second) {
			errs = append(errs, errors.New(mode+" bridge removal not confirmed"))
		}
		if err := removeAddedBridgeRules(rulesBefore); err != nil {
			errs = append(errs, err)
		}
		return errors.Join(errs...)
	})
	return release, child.Alive, nil
}

func captureBridgeRules() ([]ipRule, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	var all []ipRule
	for _, family := range []string{"-4", "-6"} {
		out, err := exec.CommandContext(ctx, "ip", family, "rule", "show").CombinedOutput()
		if err != nil {
			return nil, fmt.Errorf("ip %s rule show: %w: %s", family, err, strings.TrimSpace(string(out)))
		}
		all = append(all, parseIPRules(family, string(out))...)
	}
	return all, nil
}

// removeAddedBridgeRules deletes sing-box auto_route rules that appeared after
// the bridge started. A graceful shutdown lets sing-box remove them itself
// (the delta is empty); after SIGKILL the rules remain in the kernel. Foreign
// rules and rules from before the start are never touched.
func removeAddedBridgeRules(before []ipRule) error {
	var remaining []ipRule
	var lastErr error
	for attempt := 0; attempt < 8; attempt++ {
		if attempt > 0 {
			time.Sleep(100 * time.Millisecond)
		}
		after, err := captureBridgeRules()
		if err != nil {
			return err
		}
		remaining = addedBridgeRules(before, after)
		if len(remaining) == 0 {
			return nil
		}
		for _, rule := range remaining {
			if err := deleteBridgeRule(rule, before); err != nil {
				lastErr = err
			}
		}
	}
	if lastErr != nil {
		return fmt.Errorf("residual bridge policy rules remain (%v): %s", lastErr, formatIPRules(remaining))
	}
	return fmt.Errorf("residual bridge policy rules remain: %s", formatIPRules(remaining))
}

func deleteBridgeRule(rule ipRule, before []ipRule) error {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "ip", bridgeRuleDeleteArgs(rule)...).CombinedOutput()
	if err == nil {
		return nil
	}
	// A rule whose iif names the removed TUN may be printed as a numeric
	// index that `ip rule del` cannot resolve; fall back to priority-only
	// deletion, but never when the baseline already had a rule at this pref.
	if !hasRuleAtPriority(before, rule.Family, rule.Priority) {
		ctx2, cancel2 := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel2()
		out2, err2 := exec.CommandContext(ctx2, "ip", rule.Family, "rule", "del", "pref", strconv.Itoa(rule.Priority)).CombinedOutput()
		if err2 == nil {
			return nil
		}
		return fmt.Errorf("delete rule pref %d %q: %v (%s); priority fallback: %v (%s)", rule.Priority, rule.Spec, err, strings.TrimSpace(string(out)), err2, strings.TrimSpace(string(out2)))
	}
	return fmt.Errorf("delete rule pref %d %q: %v (%s)", rule.Priority, rule.Spec, err, strings.TrimSpace(string(out)))
}

func waitInterfaceGone(name string, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for {
		if _, err := net.InterfaceByName(name); err != nil {
			return true
		}
		if !time.Now().Before(deadline) {
			return false
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func startSplitBridge(p *splitPlan, port int, cfg map[string]any) (func() error, func() bool, error) {
	_ = port
	if p == nil {
		return nil, nil, &capabilityMissingError{Feature: "split bridge parameters missing"}
	}
	return startLinuxBridge(linuxBridgeSpec{
		mode: "split", dir: p.dir, registry: p.registry, name: p.name, iface: p.iface, managed: p.managed, leased: p.leased,
	}, cfg)
}

// openTunnel keeps node.TUN (legacy host-route TUN) unsupported on Linux
// rather than silently routing traffic through an unverified path.
func openTunnel(target string, port int, routes []string) (func() error, error) {
	_, _, _ = target, port, routes
	return nil, &capabilityMissingError{Feature: "legacy single TUN not supported on Linux"}
}

func openFullTunnel(port int, exclude []string) (func() error, error) {
	release, _, err := openFullTunnelWith(context.Background(), "/usr/lib/bypass-manager", "", false, false, "", port, exclude)
	return release, err
}

// openFullTunnelWith runs the Linux full tunnel through the shared bridge.
// Linux has no system-wide kill switch here: containment is only sing-box's
// auto_route routes owned by the bridge. When the bridge exits the kernel
// removes routes bound to its TUN; there is no firewall rule blocking later
// traffic. Both address families must be ready before publishing the bridge.
func openFullTunnelWith(ctx context.Context, dir, registry string, managed, leased bool, iface string, port int, exclude []string) (func() error, string, error) {
	name := "bypass-tun-" + relayPassword()[:4]
	return openFullTunnelNamed(ctx, dir, registry, managed, leased, iface, name, port, exclude)
}

// openFullTunnelNamed is the common implementation with an explicit bridge
// name; openFullTunnelWith generates a disposable name. Keeping the name an
// argument lets lab tests exercise the busy-name refusal directly.
func openFullTunnelNamed(ctx context.Context, dir, registry string, managed, leased bool, iface, name string, port int, exclude []string) (func() error, string, error) {
	if err := ctx.Err(); err != nil {
		return nil, "", err
	}
	// Deliberately ignore the Windows exclude list: Linux full tunnel excludes
	// only loopback (access to the local SOCKS engine) and the bridge subnet.
	// Private networks and DNS are captured intentionally; the VPN server
	// address is not exempted, so an app cannot bypass policy through it.
	_ = exclude
	euid := os.Geteuid()
	tun := tunDeviceAvailable()
	if err := checkFullTunnelAccess(euid, tun); err != nil {
		return nil, "", err
	}
	if iface == "" {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		var err error
		iface, err = splitInterface(ctx)
		cancel()
		if err != nil {
			return nil, "", err
		}
	}
	if info, err := net.InterfaceByName(iface); err != nil || info.Flags&net.FlagUp == 0 || info.Flags&net.FlagLoopback != 0 || strings.HasPrefix(info.Name, "bypass-tun-") {
		iface = ""
	}
	_, nameErr := net.InterfaceByName(name)
	used, err := tunnelIPInUse()
	if err != nil {
		return nil, "", &capabilityMissingError{Feature: "cannot verify TUN address: " + err.Error()}
	}
	pre := linuxFullPreflight{
		Euid:              euid,
		TunDevice:         tun,
		OutboundInterface: iface,
		BridgeNameTaken:   nameErr == nil,
		TunnelIPInUse:     used,
	}
	if err := checkFullTunnelPreflight(pre); err != nil {
		return nil, "", err
	}
	cfg, err := linuxFullBridgeConfig(name, port)
	if err != nil {
		return nil, "", err
	}
	release, alive, err := startLinuxBridge(linuxBridgeSpec{
		mode: "full", dir: dir, registry: registry, name: name, iface: iface, managed: managed, leased: leased,
	}, cfg)
	if err != nil {
		return nil, "", err
	}
	if err := waitBridge(ctx, func() bool { return fullTunnelReady(name) }, alive, release, "full"); err != nil {
		return nil, "", err
	}
	// systemd-resolved binds queries to a link and can otherwise keep
	// using the Wi-Fi DNS server despite the full-tunnel policy rules.
	if os.Getenv("OMARCHY_TUN_SERVICE") == "1" && os.Getenv("OMARCHY_DNS_SOCKET") != "" {
		if _, err := os.Stat("/run/systemd/resolve/stub-resolv.conf"); err == nil {
			if err := setTunnelDNS(ctx, name); err != nil {
				return nil, "", errors.Join(err, release())
			}
		}
	}
	return release, name, nil
}

func tunDeviceAvailable() bool {
	_, err := os.Stat("/dev/net/tun")
	return err == nil
}

func hostIPv6BeyondLoopback() (bool, error) {
	ifInet6, err := os.ReadFile("/proc/net/if_inet6")
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	ipv6Route, err := os.ReadFile("/proc/net/ipv6_route")
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	return ipv6BeyondLoopback(string(ifInet6), string(ipv6Route)), nil
}

func tunnelIPInUse() (bool, error) {
	interfaces, err := net.Interfaces()
	if err != nil {
		return false, err
	}
	for _, i := range interfaces {
		addrs, err := i.Addrs()
		if err != nil {
			return false, err
		}
		for _, a := range addrs {
			ip, _, err := net.ParseCIDR(a.String())
			if err == nil && (ip.String() == component.TunnelIP || ip.String() == component.SplitIPv6) {
				return true, nil
			}
		}
	}
	return false, nil
}

// Link-scoped settings are removed by resolved when the TUN disappears.
// Do not modify resolv.conf or DNS on the physical uplink.
func setTunnelDNS(ctx context.Context, name string) error {
	iface, err := net.InterfaceByName(name)
	if err != nil {
		return err
	}
	c, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	conn, err := (&net.Dialer{}).DialContext(c, "unix", os.Getenv("OMARCHY_DNS_SOCKET"))
	if err != nil {
		return fmt.Errorf("full tunnel DNS socket: %w", err)
	}
	defer conn.Close()
	deadline, _ := c.Deadline()
	if err := conn.SetDeadline(deadline); err != nil {
		return err
	}
	stop := context.AfterFunc(c, func() { conn.Close() })
	defer stop()
	if _, err := fmt.Fprintf(conn, "%s %d\n", name, iface.Index); err != nil {
		return err
	}
	var answer string
	if _, err := fmt.Fscanln(conn, &answer); err != nil || answer != "ok" {
		return errors.New("full tunnel DNS setup failed")
	}
	return nil
}
