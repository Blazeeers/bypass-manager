package linux

import (
	"fmt"
	"strconv"
	"strings"
)

// SystemProxyState — состояние системного прокси для оркестратора
// (P0.4.2, Linux-минимум): Server в виде «host:port», Bypass — список
// исключений (gsettings ignore-hosts; чтение списка не поддерживается —
// см. PROGRESS).
type SystemProxyState struct {
	Enabled  bool
	Server   string // host:port
	Bypass   string // ignore-hosts (запись; чтение — пусто)
	PAC      string // не поддерживается на Linux-минимуме
	OwnerTag string // метка владельца (bypass-tray или чужая)
}

// SystemProxyResult — итог применения: успех, отказ прав, чужой ресурс;
// Previous — состояние до применения (для восстановления).
type SystemProxyResult struct {
	OK       bool
	Denied   bool
	Foreign  bool
	Reason   string
	Previous SystemProxyState
}

// SystemProxy — порт системного прокси (P0.4.2, Linux-минимум): gsettings
// org.gnome.system.proxy (mode manual, http host/port, ignore-hosts);
// владелец — существующий файл-метка linux-адаптера. Чужой прокси не
// трогаем; при выключении Previous сохраняется целиком.
type SystemProxy struct {
	backend Backend
}

// NewSystemProxy — порт системного прокси с бэкендом (инъекция: тесты — фейк).
func NewSystemProxy(b Backend) *SystemProxy {
	return &SystemProxy{backend: b}
}

// Read — текущее состояние (Bypass не читается: минимальный порт).
func (p *SystemProxy) Read() (SystemProxyState, error) {
	st, err := p.backend.ProxyGet()
	if err != nil {
		return SystemProxyState{}, err
	}
	server := ""
	if st.Host != "" && st.Port != 0 {
		server = fmt.Sprintf("%s:%d", st.Host, st.Port)
	}
	return SystemProxyState{
		Enabled:  st.Enabled,
		Server:   server,
		OwnerTag: st.OwnerTag,
	}, nil
}

// Apply — применить желаемое состояние (mode manual + host/port +
// ignore-hosts). Чужой прокси — Foreign (не трогаем).
func (p *SystemProxy) Apply(desired SystemProxyState) (SystemProxyResult, error) {
	current, err := p.backend.ProxyGet()
	if err != nil {
		return SystemProxyResult{}, err
	}
	if current.OwnerTag != "" && current.OwnerTag != MarkerTag {
		return SystemProxyResult{Foreign: true, Reason: "системный прокси настроен другой программой — не трогаю",
			Previous: toSystemState(current)}, nil
	}
	previous := toSystemState(current)
	next := current
	next.Enabled = desired.Enabled
	if next.Enabled {
		host, portStr, ok := splitServer(desired.Server)
		if !ok {
			return SystemProxyResult{Reason: "сервер: ожидается host:port", Previous: previous}, nil
		}
		port, err := strconv.Atoi(portStr)
		if err != nil || port < 1 || port > 65535 {
			return SystemProxyResult{Reason: "порт вне диапазона 1..65535", Previous: previous}, nil
		}
		next.Host, next.Port = host, port
		next.Mode = "manual"
		next.OwnerTag = MarkerTag
	} else {
		next.OwnerTag = ""
		next.Host, next.Port = "", 0
	}
	if err := p.backend.ProxySet(next); err != nil {
		return SystemProxyResult{}, err
	}
	// ignore-hosts (bypass): запись best effort — минимальный порт;
	// поддержка — только у ExecBackend (gsettings), интерфейс Backend не
	// расширяем (контракт P0.4.2 — Windows-only refresh).
	if next.Enabled && desired.Bypass != "" {
		if w, ok := p.backend.(interface{ writeIgnoreHosts(string) error }); ok {
			if err := w.writeIgnoreHosts(desired.Bypass); err != nil {
				return SystemProxyResult{OK: true, Previous: previous,
					Reason: "ignore-hosts: " + err.Error()}, nil
			}
		}
	}
	return SystemProxyResult{OK: true, Previous: previous}, nil
}

// Restore — вернуть прежнее состояние (полный Previous).
func (p *SystemProxy) Restore(previous SystemProxyState) (SystemProxyResult, error) {
	return p.Apply(SystemProxyState{
		Enabled: previous.Enabled,
		Server:  previous.Server,
		Bypass:  previous.Bypass,
	})
}

func toSystemState(st ProxyState) SystemProxyState {
	server := ""
	if st.Host != "" && st.Port != 0 {
		server = fmt.Sprintf("%s:%d", st.Host, st.Port)
	}
	return SystemProxyState{Enabled: st.Enabled, Server: server, OwnerTag: st.OwnerTag}
}

func splitServer(server string) (string, string, bool) {
	host, port, ok := strings.Cut(strings.TrimSpace(server), ":")
	if !ok || host == "" || port == "" {
		return "", "", false
	}
	return host, port, true
}
