//go:build windows

package main

import (
	"errors"
	"os"
	"strings"

	"github.com/Blazeeers/bypass-manager/internal/daemon"
	"github.com/Blazeeers/bypass-manager/internal/helper"
	"github.com/Blazeeers/bypass-manager/internal/platform"
	"github.com/Blazeeers/bypass-manager/internal/platform/paths"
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

// systemProxyPort — порт системного прокси для оркестратора демона
// (P0.4.4): обёртка над windows.NewSystemProxy с конвертацией типов.
func systemProxyPort() daemon.SystemProxyPort {
	return sysProxyPort{proxy: windows.NewSystemProxy(windows.NewRegistryBackend())}
}

// sysProxyPort — конвертация платформенного состояния в порт демона.
type sysProxyPort struct{ proxy *windows.SystemProxy }

func (p sysProxyPort) Read() (daemon.SystemProxyView, error) {
	st, err := p.proxy.Read()
	if err != nil {
		return daemon.SystemProxyView{}, err
	}
	return viewOf(st), nil
}

func (p sysProxyPort) Apply(desired daemon.SystemProxyView) (daemon.SystemProxyOutcome, error) {
	out, err := p.proxy.Apply(windows.SystemProxyState{Enabled: desired.Enabled, Server: desired.Server, Bypass: desired.Bypass})
	if err != nil {
		return daemon.SystemProxyOutcome{}, err
	}
	return outcomeOf(out), nil
}

func (p sysProxyPort) Restore(prev daemon.SystemProxyView) (daemon.SystemProxyOutcome, error) {
	out, err := p.proxy.Restore(windows.SystemProxyState{Enabled: prev.Enabled, Server: prev.Server, Bypass: prev.Bypass})
	if err != nil {
		return daemon.SystemProxyOutcome{}, err
	}
	return outcomeOf(out), nil
}

func viewOf(st windows.SystemProxyState) daemon.SystemProxyView {
	return daemon.SystemProxyView{Enabled: st.Enabled, Server: st.Server, Bypass: st.Bypass, Owner: st.OwnerTag}
}

func outcomeOf(out windows.SystemProxyResult) daemon.SystemProxyOutcome {
	return daemon.SystemProxyOutcome{OK: out.OK, Denied: out.Denied, Foreign: out.Foreign, Reason: out.Reason, Previous: viewOf(out.Previous)}
}

// elevatedOpExecutor — проводка elevated-операций (W2): делегирование
// фиксированной операции (operation из enum контракта = тип операции хэлпера)
// хэлперу через UAC (DelegateElevatedOp). Путь хэлпера — доверенный бинарник
// комплекта (тот же исполняемый файл, роль helper). Отказ UAC/бэкенда —
// ошибка (без ложного успеха); произвольные команды не выполняются.
func elevatedOpExecutor() (daemon.ElevatedOpExecutor, func() error) {
	var owner helper.TUNOwner
	return func(operation, name string) error {
		// Защита в глубину: даже прямой вызов исполнителя не пропускает
		// произвольную операцию, чужое имя TUN или службу вне белого списка.
		switch operation {
		case helper.OpTUNCreate, helper.OpTUNRemove:
			if !helper.ValidTUNName(name) {
				return errors.New("invalid TUN adapter name")
			}
		case helper.OpServiceStart, helper.OpServiceStop:
			if !helper.AllowedService(name) {
				return errors.New("service is not in the product allowlist")
			}
		default:
			return errors.New("unsupported elevated operation")
		}
		exe, err := os.Executable()
		if err != nil {
			return err
		}
		req := helper.Request{Type: operation, Name: name}
		var res helper.Result
		if operation == helper.OpTUNCreate || operation == helper.OpTUNRemove {
			res, err = owner.Request(req, func() (*helper.ChannelServer, error) { return windows.OpenChannel(exe, windows.ElevatedLauncher(exe)) })
		} else {
			res, err = windows.DelegateElevatedOp(exe, req, windows.ElevatedLauncher(exe))
		}
		if err != nil {
			// R07.4: фазовые ошибки Windows маппит в типизированную причину
			// демона (launch/connect/operation); простая ошибка сохраняет
			// совместимый PERMISSION_DENIED.
			var pe *windows.PhaseError
			if errors.As(err, &pe) {
				return &daemon.ElevatedError{Phase: pe.Phase, Reason: pe.Err.Error()}
			}
			return &daemon.ElevatedError{Phase: "operation", Reason: err.Error()}
		}
		if !res.OK {
			return errors.New(res.Error)
		}
		return nil
	}, owner.ReleaseAll
}

// trayDirPort — шов каталога настроек Tray (P1.6.2): %APPDATA%\bypass-tray.
// Путь резолвится в момент вызова (окружение не кэшируется при связывании).
func trayDirPort() func() (string, error) {
	return func() (string, error) {
		environ := map[string]string{}
		for _, kv := range os.Environ() {
			if k, v, ok := strings.Cut(kv, "="); ok {
				environ[k] = v
			}
		}
		return paths.FromAppData("bypass-tray", environ).DataDir, nil
	}
}
