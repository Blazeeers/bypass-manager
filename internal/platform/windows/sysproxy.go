package windows

// SystemProxyState — состояние системного прокси для оркестратора
// (P0.4.2): желаемое/наблюдаемое в одном виде.
type SystemProxyState struct {
	Enabled  bool
	Server   string // http=127.0.0.1:port
	Bypass   string // ProxyOverride (список исключений через ;)
	PAC      string // автоконфиг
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

// SystemProxy — порт системного прокси с bypass-листом и владельцем
// (P0.4.2): логика владения — как в proxyPort.Apply: чужой прокси
// (OwnerTag == "foreign") не трогаем; при выключении Previous сохраняется
// целиком. После успешной записи — RefreshWinINet (кэш настроек).
type SystemProxy struct {
	backend Backend
}

// NewSystemProxy — порт системного прокси с бэкендом (инъекция: тесты — фейк).
func NewSystemProxy(b Backend) *SystemProxy {
	return &SystemProxy{backend: b}
}

// Read — текущее состояние системного прокси.
func (p *SystemProxy) Read() (SystemProxyState, error) {
	st, err := p.backend.ProxyGet()
	if err != nil {
		return SystemProxyState{}, err
	}
	return SystemProxyState{
		Enabled:  st.Enabled,
		Server:   st.Server,
		Bypass:   st.Bypass,
		PAC:      st.PAC,
		OwnerTag: st.OwnerTag,
	}, nil
}

// Apply — применить желаемое состояние. Чужой прокси — Foreign (не трогаем);
// Previous — прежнее состояние целиком.
func (p *SystemProxy) Apply(desired SystemProxyState) (SystemProxyResult, error) {
	current, err := p.backend.ProxyGet()
	if err != nil {
		return SystemProxyResult{}, err
	}
	// Принадлежность: чужой прокси не трогаем (правило владения).
	if current.OwnerTag != "" && current.OwnerTag != MarkerTag {
		return SystemProxyResult{Foreign: true, Reason: "системный прокси настроен другой программой — не трогаю",
			Previous: toSystemState(current)}, nil
	}
	previous := toSystemState(current)
	next := current
	next.Enabled = desired.Enabled
	if next.Enabled {
		next.Server = desired.Server
		if desired.Bypass != "" {
			next.Bypass = desired.Bypass
		}
		next.OwnerTag = MarkerTag
	} else {
		next.OwnerTag = ""
		next.Server, next.Bypass, next.PAC = "", "", ""
	}
	if err := p.backend.ProxySet(next); err != nil {
		return SystemProxyResult{}, err
	}
	// Refresh — best effort: записи в реестр уже прошли, ошибка refresh
	// возвращается как причина без отката.
	if err := p.backend.RefreshWinINet(); err != nil {
		return SystemProxyResult{OK: true, Previous: previous,
			Reason: "refresh WinINet: " + err.Error()}, nil
	}
	return SystemProxyResult{OK: true, Previous: previous}, nil
}

// Restore — вернуть прежнее состояние (полный Previous).
func (p *SystemProxy) Restore(previous SystemProxyState) (SystemProxyResult, error) {
	return p.Apply(SystemProxyState{
		Enabled: previous.Enabled,
		Server:  previous.Server,
		Bypass:  previous.Bypass,
		PAC:     previous.PAC,
	})
}

func toSystemState(st ProxyState) SystemProxyState {
	return SystemProxyState{
		Enabled:  st.Enabled,
		Server:   st.Server,
		Bypass:   st.Bypass,
		PAC:      st.PAC,
		OwnerTag: st.OwnerTag,
	}
}
