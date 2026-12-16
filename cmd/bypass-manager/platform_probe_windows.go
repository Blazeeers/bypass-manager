//go:build windows

package main

import (
	"github.com/Blazeeers/bypass-manager/internal/daemon"
	"github.com/Blazeeers/bypass-manager/internal/platform"
	"github.com/Blazeeers/bypass-manager/internal/platform/windows"
)

// platformProbe подключает реальный Windows Backend (QR10/H03): демон не
// импортирует platform (depguard), связывание живёт в cmd. Продакшн-бэкенд —
// реестр HKCU (прокси, автозапуск); TUN — повышенные права (для сессии
// недоступен, Read возвращает отказ).
func platformProbe() daemon.PlatformProbe {
	adapter := windows.NewAdapter(windows.NewRegistryBackend())
	ports := []platform.Port{adapter.SystemProxy(), adapter.Autostart(), adapter.TUN()}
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
