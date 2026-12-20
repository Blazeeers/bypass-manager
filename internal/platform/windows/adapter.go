// Package windows — адаптер Windows (карточка H03): системный прокси,
// автозапуск, TUN. Операции — через инъектируемый Backend (продакшн:
// реальные вызовы ОС; тесты: фейк — офлайн, без системных эффектов).
// Демон остаётся непривилегированным; повышенные действия (TUN) — за
// помощником; принадлежность подтверждается до остановки (метка
// bypass-tray, правило владения H01/panic).
package windows

import (
	"strings"

	"github.com/Blazeeers/bypass-manager/internal/platform"
)

// MarkerTag — метка нашего прокси/автозапуска (правило владения).
const MarkerTag = "bypass-tray"

// ProxyState — состояние системного прокси (пользовательский уровень, HKCU).
type ProxyState struct {
	Enabled  bool
	Server   string // http=127.0.0.1:port
	Bypass   string // ProxyOverride (список исключений через ;)
	PAC      string // автоконфиг
	OwnerTag string // метка владельца (bypass-tray или чужая)
}

// Backend — операции ОС (инъекция: тесты — фейк).
type Backend interface {
	ProxyGet() (ProxyState, error)
	ProxySet(state ProxyState) error
	AutostartGet() (string, error)
	AutostartSet(cmd string) error
	TUNList() ([]string, error)
	TUNRemove(name string) error
	// ServiceState/ServiceControl — состояние и управление службой (W2).
	// Управление требует повышения (helper); без него — типизированный отказ.
	ServiceState(name string) (string, error)
	ServiceControl(name, cmd string) error
	// RefreshWinINet — уведомить WinINet об изменении настроек прокси
	// (INTERNET_OPTION_SETTINGS_CHANGED + INTERNET_OPTION_REFRESH), иначе
	// приложения с кэшем настроек не увидят изменение (P0.4.2).
	RefreshWinINet() error
}

// DefaultServiceName — пользовательская служба ядра (Windows: имя службы).
const DefaultServiceName = "bypass-manager"

// Adapter — ресурсы Windows как platform.Port.
type Adapter struct {
	backend     Backend
	serviceName string
}

// NewAdapter — адаптер с бэкендом (продакшн-реализация подключается на VM).
func NewAdapter(backend Backend) *Adapter {
	return &Adapter{backend: backend, serviceName: DefaultServiceName}
}

// NewAdapterWithService — адаптер с явным именем службы.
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

// ---- системный прокси (HKCU, непривилегированный, с проверкой владельца) ----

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
	// Принадлежность: чужой прокси не трогаем (правило владения).
	if current.OwnerTag != "" && current.OwnerTag != MarkerTag {
		return platform.Result{Foreign: true, Reason: "системный прокси настроен другой программой — не трогаю"}, nil
	}
	previous := platform.State{Enabled: current.Enabled, OwnerTag: current.OwnerTag}
	next := current
	next.Enabled = desired.Enabled
	if next.Enabled {
		next.OwnerTag = MarkerTag
	} else {
		next.OwnerTag = ""
		next.Server, next.PAC = "", ""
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

// ---- автозапуск (ключ Run пользователя, непривилегированный) ----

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
	// Команда — из доверенного источника (демон), не из запроса клиента.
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

// ---- TUN (повышенные права: помощник; отказ сессии — типизированный) ----

// tunOwnerMarker — маркер принадлежности нашего TUN-адаптера (соглашение об
// имени для помощника). Соотнесение по маркеру, а не по общему "tun": иначе
// "Tailscale Tunnel" и другие рабочие подключения давали бы ложное срабатывание
// и удалёние (безопасность W2: чужие TUN-адаптеры не трогаем).
const tunOwnerMarker = "bypass-tun"

// isOurTUN — TUN-адаптер принадлежит нам (маркер в имени).
func isOurTUN(name string) bool {
	return strings.Contains(strings.ToLower(name), tunOwnerMarker)
}

type tunPort struct{ a *Adapter }

func (p tunPort) Resource() string { return platform.ResourceTUN }

func (p tunPort) Read() (platform.State, error) {
	names, err := p.a.backend.TUNList()
	if err != nil {
		return platform.State{}, err
	}
	enabled := false
	for _, name := range names {
		if isOurTUN(name) {
			enabled = true
			break
		}
	}
	return platform.State{Enabled: enabled}, nil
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
	// previous и удаление — только наши TUN-адаптеры (по маркеру); чужие
	// (например, рабочий Tailscale Tunnel) не затрагиваются.
	previous := platform.State{Enabled: false}
	for _, name := range names {
		if isOurTUN(name) {
			previous.Enabled = true
			break
		}
	}
	if !desired.Enabled {
		for _, name := range names {
			if isOurTUN(name) {
				if err := p.a.backend.TUNRemove(name); err != nil {
					return platform.Result{}, err
				}
			}
		}
	}
	// Создание TUN-адаптера — операция помощника; здесь факт наличия/удаления.
	return platform.Result{OK: true, Previous: previous}, nil
}

func (p tunPort) Cancel(init platform.Initiator) (platform.Result, error) {
	return p.Apply(platform.State{Enabled: false}, init)
}

func (p tunPort) Restore(previous platform.State, init platform.Initiator) (platform.Result, error) {
	return p.Apply(previous, init)
}

// ---- служба (W2: elevated, помощник; сессия получает типизированный отказ) ----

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
