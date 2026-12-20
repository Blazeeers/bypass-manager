package daemon

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/domain/config"
	"github.com/Blazeeers/bypass-manager/internal/domain/routing"
	"github.com/Blazeeers/bypass-manager/internal/storage"
)

// routingTickEvery — период такта оркестратора маршрутизации (P0.4.3).
const routingTickEvery = 5 * time.Second

// routingLoop — такт оркестратора: тикер плюс пробуждение после мутаций
// настроек (routingWake, P0.2.2). P0.4: эффект системного прокси.
func (s *Server) routingLoop() {
	t := time.NewTicker(routingTickEvery)
	defer t.Stop()
	for {
		select {
		case <-s.stopCh:
			return
		case <-s.routingWake:
			s.routingTick()
		case <-t.C:
			s.routingTick()
		}
	}
}

// routingTick — один такт: TryLock (такты не перекрываются); при остановке
// или panic_disabled — только безопасное состояние (снять прокси, если он
// наш, по сохранённому previous); иначе — эффект system_proxy.
func (s *Server) routingTick() {
	if !s.routingRun.TryLock() {
		return
	}
	defer s.routingRun.Unlock()
	if s.stopping() {
		s.systemProxySafeOff()
		return
	}
	st, err := s.store.Load()
	if err != nil {
		return
	}
	panicDisabled, _ := st.Data["panic_disabled"].(bool)
	if panicDisabled {
		s.systemProxySafeOff()
		return
	}
	s.maybeHealthCycle(st)
	s.networkTick()
	s.routingTickPlanner(st)
	s.routingTickProxy(st)
}

// routingTickProxy — эффект системного прокси (P0.4): desired из настроек
// и состояния сеанса/исполнителя; сравнение с наблюдаемым; Apply/Restore
// через порт. TUN-флага в настройках P0 нет (TunEnabled=false до P1.4).
func (s *Server) routingTickProxy(st *storage.State) {
	port := s.sysproxyPort()
	if port == nil {
		return
	}
	settings := routing.SettingsFrom(st.Data)
	ex := s.currentExecutor()
	var x ExecutorStatus
	if ex != nil {
		x = ex.Status()
	}
	// Полный туннель (P1.4): пока TUN наблюдён, системный прокси не
	// включается (трафик уже захвачен TUN-интерфейсом).
	desired := settings.SystemProxy && !x.TUN &&
		normalizeSessionState(connStatus(st)) == SessionRunning &&
		ex != nil && x.Running && x.Path == "verified"
	obs, err := port.Read()
	if err != nil {
		return
	}
	observed := obs.Enabled
	if desired {
		observed = obs.Enabled && obs.Server == x.ListenAddr
	}
	if desired == observed {
		return // уже в желаемом состоянии: повторный Apply не нужен
	}
	if desired {
		s.applySystemProxy(port, st, settings, x, obs)
		return
	}
	s.removeSystemProxy(port)
}

// applySystemProxy — включение: bypass-лист из direct/stream-direct доменов;
// Foreign/Denied не повторяются до изменения состояния (подавление с причиной
// для routing.state); Previous сохраняется в routing-хранилище.
func (s *Server) applySystemProxy(port SystemProxyPort, st *storage.State, settings routing.Settings, x ExecutorStatus, obs SystemProxyView) {
	if s.sysproxyBlocked(obs) {
		return
	}
	eff := s.effectiveRouting(st)
	youtubeProxied := eff.YouTubeViaVPN || settings.StreamFallback
	discordProxied := eff.DiscordViaVPN || settings.StreamFallback || settings.DiscordVia != "zapret"
	var streamDirect []string
	if !youtubeProxied {
		streamDirect = append(streamDirect, config.YoutubeStreamDomains...)
	}
	if !discordProxied {
		streamDirect = append(streamDirect, config.DiscordStreamDomains...)
	}
	// P0: direct-списки аудита пусты (появятся в P1.1).
	bypass := routing.BypassEntries(nil, streamDirect)
	out, err := port.Apply(SystemProxyView{Enabled: true, Server: x.ListenAddr, Bypass: strings.Join(bypass, ";")})
	if err != nil {
		return
	}
	if out.Foreign || out.Denied {
		s.setSysproxyBlock(obs, out.Reason)
		return
	}
	if out.OK {
		s.saveProxyPrevious(out.Previous)
	}
}

// removeSystemProxy — выключение: восстанавливаем сохранённое Previous
// (трогаем только то, что включали сами); ключ очищается.
func (s *Server) removeSystemProxy(port SystemProxyPort) {
	prev, ok := s.loadProxyPrevious()
	if !ok {
		return // не включали нами: чужой прокси не трогаем
	}
	out, err := port.Restore(prev)
	if err == nil && out.OK {
		s.clearProxyPrevious()
	}
}

// systemProxySafeOff — безопасное состояние при остановке/панике: снять
// прокси, если он наш (по сохранённому previous).
func (s *Server) systemProxySafeOff() {
	port := s.sysproxyPort()
	if port == nil {
		return
	}
	prev, ok := s.loadProxyPrevious()
	if !ok {
		return
	}
	out, err := port.Restore(prev)
	if err == nil && out.OK {
		s.clearProxyPrevious()
	}
}

// sysproxyBlocked — подавление повторов: причина активна и наблюдаемое
// состояние не изменилось — Apply не повторяем; изменение — снимаем.
func (s *Server) sysproxyBlocked(obs SystemProxyView) bool {
	s.sysproxyMu.Lock()
	defer s.sysproxyMu.Unlock()
	if s.sysproxyBlockText == "" {
		return false
	}
	if s.sysproxyBlockObs == obs {
		return true
	}
	s.sysproxyBlockText, s.sysproxyBlockObs = "", SystemProxyView{}
	return false
}

func (s *Server) setSysproxyBlock(obs SystemProxyView, reason string) {
	s.sysproxyMu.Lock()
	defer s.sysproxyMu.Unlock()
	s.sysproxyBlockText, s.sysproxyBlockObs = reason, obs
}

// routingStore — отдельное хранилище оркестратора (не двигает ревизию
// пользовательских настроек; образец — recovery-хранилище).
func (s *Server) routingStore() *storage.Store {
	return storage.NewStore(filepath.Join(s.dataDir, "routing"))
}

func (s *Server) saveProxyPrevious(prev SystemProxyView) {
	raw, err := json.Marshal(prev)
	if err != nil {
		return
	}
	db := s.routingStore()
	saved, err := db.Load()
	if err != nil {
		return
	}
	if saved.Data["proxy_previous"] == string(raw) {
		return
	}
	_, _ = db.Save(func(st *storage.State) { st.Data["proxy_previous"] = string(raw) })
}

func (s *Server) loadProxyPrevious() (SystemProxyView, bool) {
	db := s.routingStore()
	saved, err := db.Load()
	if err != nil {
		return SystemProxyView{}, false
	}
	raw, ok := saved.Data["proxy_previous"].(string)
	if !ok || raw == "" {
		return SystemProxyView{}, false
	}
	var prev SystemProxyView
	if json.Unmarshal([]byte(raw), &prev) != nil {
		return SystemProxyView{}, false
	}
	return prev, true
}

func (s *Server) clearProxyPrevious() {
	_, _ = s.routingStore().Save(func(st *storage.State) { delete(st.Data, "proxy_previous") })
}
