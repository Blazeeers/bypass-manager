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
