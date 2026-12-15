// Package linux — адаптер Linux/Omarchy (карточка H02): системный прокси
// (gsettings), автозапуск (.desktop), TUN (ip link), пользовательская
// служба (systemd --user). Операции — через инъектируемый Backend
// (продакшн: реальные вызовы ОС; тесты: фейк — офлайн). Жизненный цикл
// связан со входом/выходом сессии; итог проверяется независимо от exit
// code; доверенные пути и фиксированные типы параметров.
package linux

import (
	"strings"

	"github.com/Blazeeers/bypass-manager/internal/platform"
)

// MarkerTag — метка нашего прокси/автозапуска (правило владения).
const MarkerTag = "bypass-tray"

// ProxyState — состояние прокси пользователя (gsettings org.gnome.system.proxy).
type ProxyState struct {
	Enabled  bool
	Mode     string // manual | auto
	Host     string
	Port     int
	OwnerTag string
}

// Backend — операции ОС (инъекция: тесты — фейк).
type Backend interface {
	ProxyGet() (ProxyState, error)
	ProxySet(state ProxyState) error
	AutostartGet() (string, error)
	AutostartSet(cmd string) error
	TUNList() ([]string, error)
	TUNRemove(name string) error
	ServiceState(name string) (string, error)
	ServiceControl(name, cmd string) error
}

// DefaultServiceName — пользовательская служба ядра (systemd --user).
const DefaultServiceName = "bypass-manager.service"

// Adapter — ресурсы Linux как platform.Port.
type Adapter struct {
	backend     Backend
	serviceName string
}

// NewAdapter — адаптер с бэкендом (продакшн — ExecBackend).
func NewAdapter(backend Backend) *Adapter {
	return &Adapter{backend: backend, serviceName: DefaultServiceName}
}

// NewAdapterWithService — адаптер с явным именем пользовательской службы.
func NewAdapterWithService(backend Backend, serviceName string) *Adapter {
	if strings.TrimSpace(serviceName) == "" {
		serviceName = DefaultServiceName
	}
	return &Adapter{backend: backend, serviceName: serviceName}
}

// SystemProxy/Autostart/TUN/Service — порты адаптера.
func (a *Adapter) SystemProxy() platform.Port { return proxyPort{a: a} }
func (a *Adapter) Autostart() platform.Port   { return autostartPort{a: a} }
func (a *Adapter) TUN() platform.Port         { return tunPort{a: a} }
func (a *Adapter) Service() platform.Port {
	name := a.serviceName
	if name == "" {
		name = DefaultServiceName
	}
	return servicePort{a: a, name: name}
}

// ---- системный прокси (gsettings, непривилегированный, с проверкой владельца) ----

type proxyPort struct{ a *Adapter }

func (p proxyPort) Resource() string { return platform.ResourceSystemProxy }

func (p proxyPort) Read() (platform.State, error) {
	st, err := p.a.backend.ProxyGet()
	if err != nil {
		return platform.State{}, err
	}
	return platform.State{Enabled: st.Enabled, OwnerTag: st.OwnerTag}, nil
}

func (p proxyPort) Verify() (platform.State, error) { return p.Read() }

func (p proxyPort) Apply(desired platform.State, init platform.Initiator) (platform.Result, error) {
	if err := init.CanPerform(platform.PrivilegeNone); err != nil {
		return platform.Result{Denied: true, Reason: err.Error()}, nil
	}
	current, err := p.a.backend.ProxyGet()
	if err != nil {
		return platform.Result{}, err
	}
	if current.OwnerTag != "" && current.OwnerTag != MarkerTag {
		return platform.Result{Foreign: true, Reason: "системный прокси настроен другой программой — не трогаю"}, nil
	}
	previous := platform.State{Enabled: current.Enabled, OwnerTag: current.OwnerTag}
	next := current
	next.Enabled = desired.Enabled
	if next.Enabled {
		next.OwnerTag = MarkerTag
		next.Mode = "manual"
	} else {
		next.OwnerTag = ""
		next.Host, next.Port = "", 0
	}
	if err := p.a.backend.ProxySet(next); err != nil {
		return platform.Result{}, err
	}
	return platform.Result{OK: true, Previous: previous}, nil
}

func (p proxyPort) Cancel(init platform.Initiator) (platform.Result, error) {
	return p.Apply(platform.State{Enabled: false}, init)
}

func (p proxyPort) Restore(previous platform.State, init platform.Initiator) (platform.Result, error) {
	return p.Apply(platform.State{Enabled: previous.Enabled}, init)
}

// ---- автозапуск (~/.config/autostart/*.desktop, непривилегированный) ----

type autostartPort struct{ a *Adapter }

func (p autostartPort) Resource() string { return platform.ResourceAutostart }

func (p autostartPort) Read() (platform.State, error) {
	cmd, err := p.a.backend.AutostartGet()
	if err != nil {
		return platform.State{}, err
	}
	return platform.State{Enabled: strings.TrimSpace(cmd) != ""}, nil
}

func (p autostartPort) Verify() (platform.State, error) { return p.Read() }

func (p autostartPort) Apply(desired platform.State, init platform.Initiator) (platform.Result, error) {
	if err := init.CanPerform(platform.PrivilegeNone); err != nil {
		return platform.Result{Denied: true, Reason: err.Error()}, nil
	}
	current, err := p.a.backend.AutostartGet()
	if err != nil {
		return platform.Result{}, err
	}
	previous := platform.State{Enabled: strings.TrimSpace(current) != ""}
	cmd := ""
	if desired.Enabled {
		cmd = "bypass-manager serve"
	}
	if err := p.a.backend.AutostartSet(cmd); err != nil {
		return platform.Result{}, err
	}
	return platform.Result{OK: true, Previous: previous}, nil
}

func (p autostartPort) Cancel(init platform.Initiator) (platform.Result, error) {
	return p.Apply(platform.State{Enabled: false}, init)
}

func (p autostartPort) Restore(previous platform.State, init platform.Initiator) (platform.Result, error) {
	return p.Apply(previous, init)
}

// ---- TUN (повышенные права: помощник) ----

type tunPort struct{ a *Adapter }

func (p tunPort) Resource() string { return platform.ResourceTUN }

func (p tunPort) Read() (platform.State, error) {
	names, err := p.a.backend.TUNList()
	if err != nil {
		return platform.State{}, err
	}
	return platform.State{Enabled: len(names) > 0}, nil
}

func (p tunPort) Verify() (platform.State, error) { return p.Read() }

func (p tunPort) Apply(desired platform.State, init platform.Initiator) (platform.Result, error) {
	if err := init.CanPerform(platform.PrivilegeElevated); err != nil {
		return platform.Result{Denied: true, Reason: err.Error()}, nil
	}
	names, err := p.a.backend.TUNList()
	if err != nil {
		return platform.Result{}, err
	}
	previous := platform.State{Enabled: len(names) > 0}
	if !desired.Enabled {
		for _, name := range names {
			if err := p.a.backend.TUNRemove(name); err != nil {
				return platform.Result{}, err
			}
		}
	}
	return platform.Result{OK: true, Previous: previous}, nil
}

func (p tunPort) Cancel(init platform.Initiator) (platform.Result, error) {
	return p.Apply(platform.State{Enabled: false}, init)
}

func (p tunPort) Restore(previous platform.State, init platform.Initiator) (platform.Result, error) {
	return p.Apply(previous, init)
}

// ---- пользовательская служба (systemd --user; владелец — служба) ----

type servicePort struct {
	a    *Adapter
	name string
}

func (p servicePort) Resource() string { return platform.ResourceService }

func (p servicePort) Read() (platform.State, error) {
	state, err := p.a.backend.ServiceState(p.name)
	if err != nil {
		return platform.State{}, err
	}
	return platform.State{Enabled: state == "active"}, nil
}

func (p servicePort) Verify() (platform.State, error) { return p.Read() }

func (p servicePort) Apply(desired platform.State, init platform.Initiator) (platform.Result, error) {
	if err := init.CanPerform(platform.PrivilegeElevated); err != nil {
		return platform.Result{Denied: true, Reason: err.Error()}, nil
	}
	current, err := p.a.backend.ServiceState(p.name)
	if err != nil {
		return platform.Result{}, err
	}
	previous := platform.State{Enabled: current == "active"}
	cmd := "stop"
	if desired.Enabled {
		cmd = "start"
	}
	// Итог проверяется независимо от exit code: состояние службы после команды.
	if err := p.a.backend.ServiceControl(p.name, cmd); err != nil {
		return platform.Result{}, err
	}
	return platform.Result{OK: true, Previous: previous}, nil
}

func (p servicePort) Cancel(init platform.Initiator) (platform.Result, error) {
	return p.Apply(platform.State{Enabled: false}, init)
}

func (p servicePort) Restore(previous platform.State, init platform.Initiator) (platform.Result, error) {
	return p.Apply(previous, init)
}
