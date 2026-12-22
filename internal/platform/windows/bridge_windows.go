package windows

import (
	"errors"
	"net"
	"os"
	"path/filepath"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/component"
)

// Each elevated helper owns at most one routing bridge. Standalone adapter
// operations still use Wintun directly. Never open a second adapter for a bridge.
type bridge struct {
	child *component.Child
	name  string
}

func (b helperBackend) StartBridge(name, target string, port int, routes []string) error {
	cfg, err := component.BridgeConfig(name, target, port, routes)
	if err != nil {
		return err
	}
	return b.startBridgeChild(name, cfg)
}

// StartFullBridge — мост полного туннеля (P1.4.2): TUN ловит весь трафик
// кроме exclude, финальный outbound — локальный SOCKS-прокси на port.
func (b helperBackend) StartFullBridge(name string, port int, exclude []string) error {
	cfg, err := component.FullBridgeConfig(component.FullTunnel{Name: name, ProxyPort: port, Exclude: exclude})
	if err != nil {
		return err
	}
	return b.startBridgeChild(name, cfg)
}

// startBridgeChild — общий запуск sing-box-моста: один мост на хэлпер,
// интерфейс не должен существовать, TUN-адрес свободен; подтверждение —
// появление интерфейса с TunnelIP.
func (b helperBackend) startBridgeChild(name string, cfg any) error {
	if b.bridge == nil || b.bridge.child != nil {
		return errors.New("bridge unavailable")
	}
	if _, err := net.InterfaceByName(name); err == nil {
		return errors.New("interface exists")
	}
	if used, err := hasTunnelIP(""); err != nil || used {
		return errors.New("TUN address unavailable")
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	dir := filepath.Dir(exe)
	// A managed package owns active/bin; components are siblings of active.
	if filepath.Base(dir) == "bin" {
		if _, err := os.Stat(filepath.Join(filepath.Dir(dir), "manifest.json")); err == nil {
			dir = filepath.Join(filepath.Dir(filepath.Dir(dir)), "components")
		}
	}
	child, err := component.Start(dir, "sing-box", cfg)
	if err != nil {
		return err
	}
	b.bridge.child = child
	b.bridge.name = name
	deadline := time.Now().Add(12 * time.Second)
	for time.Now().Before(deadline) {
		if !child.Alive() {
			break
		}
		// The adapter must belong to this child: if sing-box exited (name or
		// address conflict), a concurrent foreign adapter with the same name
		// must not be mistaken for ours.
		if ok, err := hasTunnelIP(name); err == nil && ok && child.Alive() {
			return nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	_ = b.bridge.close()
	return errors.New("sing-box did not confirm TUN interface")
}

func hasTunnelIP(name string) (bool, error) {
	interfaces, err := net.Interfaces()
	if err != nil {
		return false, err
	}
	for _, i := range interfaces {
		if name != "" && name != i.Name {
			continue
		}
		addrs, err := i.Addrs()
		if err != nil {
			return false, err
		}
		for _, addr := range addrs {
			ip, _, err := net.ParseCIDR(addr.String())
			if err == nil && ip.String() == component.TunnelIP {
				return true, nil
			}
		}
	}
	return false, nil
}

func (b *bridge) close() error {
	if b == nil || b.child == nil {
		return nil
	}
	if err := b.child.Stop(); err != nil {
		return err
	}
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		if ifs, err := net.Interfaces(); err == nil {
			found := false
			for _, i := range ifs {
				if i.Name == b.name {
					found = true
					break
				}
			}
			if !found {
				b.child = nil
				return nil
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	return errors.New("TUN interface cleanup not confirmed")
}

func (b helperBackend) StartSplitBridge(name string, port int) error {
	cfg, err := component.SplitBridgeConfig(name, port)
	if err != nil {
		return err
	}
	return b.startBridgeChild(name, cfg)
}
