//go:build linux

package main

import (
	"github.com/Blazeeers/bypass-manager/internal/daemon"
	"github.com/Blazeeers/bypass-manager/internal/platform"
	"github.com/Blazeeers/bypass-manager/internal/platform/linux"
)

// platformProbe подключает реальный Linux/Omarchy Backend (DS3-02): daemon
// не импортирует platform (depguard), связывание живёт в cmd.
func platformProbe() daemon.PlatformProbe {
	adapter := linux.NewAdapter(linux.NewExecBackend())
	ports := []platform.Port{adapter.SystemProxy(), adapter.Autostart(), adapter.TUN(), adapter.Service()}
	return func() []daemon.PlatformResource {
		out := make([]daemon.PlatformResource, 0, len(ports))
		for _, port := range ports {
			r := daemon.PlatformResource{Resource: port.Resource()}
			st, err := port.Read()
			if err != nil {
				r.Error = err.Error()
			} else {
				r.Enabled = st.Enabled
				r.Owner = st.OwnerTag
			}
			out = append(out, r)
		}
		return out
	}
}

// systemProxyPort — порт системного прокси для оркестратора демона
// (P0.4.4, Linux-минимум): обёртка над linux.NewSystemProxy.
func systemProxyPort() daemon.SystemProxyPort {
	return sysProxyPort{proxy: linux.NewSystemProxy(linux.NewExecBackend())}
}

// sysProxyPort — конвертация платформенного состояния в порт демона.
type sysProxyPort struct{ proxy *linux.SystemProxy }

func (p sysProxyPort) Read() (daemon.SystemProxyView, error) {
	st, err := p.proxy.Read()
	if err != nil {
		return daemon.SystemProxyView{}, err
	}
	return viewOf(st), nil
}

func (p sysProxyPort) Apply(desired daemon.SystemProxyView) (daemon.SystemProxyOutcome, error) {
	out, err := p.proxy.Apply(linux.SystemProxyState{Enabled: desired.Enabled, Server: desired.Server, Bypass: desired.Bypass})
	if err != nil {
		return daemon.SystemProxyOutcome{}, err
	}
	return outcomeOf(out), nil
}

func (p sysProxyPort) Restore(prev daemon.SystemProxyView) (daemon.SystemProxyOutcome, error) {
	out, err := p.proxy.Restore(linux.SystemProxyState{Enabled: prev.Enabled, Server: prev.Server, Bypass: prev.Bypass})
	if err != nil {
		return daemon.SystemProxyOutcome{}, err
	}
	return outcomeOf(out), nil
}

func viewOf(st linux.SystemProxyState) daemon.SystemProxyView {
	return daemon.SystemProxyView{Enabled: st.Enabled, Server: st.Server, Bypass: st.Bypass, Owner: st.OwnerTag}
}

func outcomeOf(out linux.SystemProxyResult) daemon.SystemProxyOutcome {
	return daemon.SystemProxyOutcome{OK: out.OK, Denied: out.Denied, Foreign: out.Foreign, Reason: out.Reason, Previous: viewOf(out.Previous)}
}

// elevatedOpExecutor — для Linux elevated-операции выполняются через sudo
// (адаптер DS3-03), а не через helper/UAC-канал (это Windows-механизм W2);
// триггер system.elevated на Linux не подключён → FEATURE_UNAVAILABLE.
func elevatedOpExecutor() (daemon.ElevatedOpExecutor, func() error) { return nil, nil }

// trayDirPort для Linux: импорт настроек Tray не реализован (bypass-tray —
// Windows-приложение) → daemon вернёт FEATURE_UNAVAILABLE.
func trayDirPort() func() (string, error) { return nil }
