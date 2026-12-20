package daemon

// SystemProxyView — желаемое/наблюдаемое состояние системного прокси
// (порт §3.5; типы без ОС-имён: адаптеры cmd конвертируют платформенные
// состояния в этот вид).
type SystemProxyView struct {
	Enabled bool
	Server  string // адрес прокси (host:port или http=host:port — как у ОС)
	Bypass  string // список исключений (разделитель — у адаптера)
	Owner   string // метка владельца (наш маркер или чужая)
}

// SystemProxyOutcome — итог применения: успех, отказ прав, чужой ресурс;
// Previous — состояние до применения (для восстановления).
type SystemProxyOutcome struct {
	OK       bool
	Denied   bool
	Foreign  bool
	Reason   string
	Previous SystemProxyView
}

// SystemProxyPort — порт системного прокси (P0.4.3): чтение, применение,
// восстановление. Реализация — платформенный адаптер (cmd, P0.4.4).
type SystemProxyPort interface {
	Read() (SystemProxyView, error)
	Apply(desired SystemProxyView) (SystemProxyOutcome, error)
	Restore(prev SystemProxyView) (SystemProxyOutcome, error)
}

// SetSystemProxyPort задаёт порт системного прокси (вызывается cmd до Start;
// nil — эффект не применяется).
func (s *Server) SetSystemProxyPort(p SystemProxyPort) {
	s.sysproxyMu.Lock()
	defer s.sysproxyMu.Unlock()
	s.sysproxy = p
}

// sysproxyPort — текущий порт под мьютексом.
func (s *Server) sysproxyPort() SystemProxyPort {
	s.sysproxyMu.Lock()
	defer s.sysproxyMu.Unlock()
	return s.sysproxy
}

// sysproxyBlockReasonText — причина подавления повторов (Foreign/Denied)
// для routing.state.system_proxy.reason; пусто — подавления нет.
func (s *Server) sysproxyBlockReasonText() string {
	s.sysproxyMu.Lock()
	defer s.sysproxyMu.Unlock()
	return s.sysproxyBlockText
}
