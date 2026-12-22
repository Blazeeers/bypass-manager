package daemon

import (
	"context"
	"github.com/Blazeeers/bypass-manager/internal/domain/automation"
	"github.com/Blazeeers/bypass-manager/internal/domain/config"
	"github.com/Blazeeers/bypass-manager/internal/domain/quality"
	d "github.com/Blazeeers/bypass-manager/internal/domain/reachability"
	"github.com/Blazeeers/bypass-manager/internal/domain/routing"
	kr "github.com/Blazeeers/bypass-manager/internal/kernel/reachability"
	"github.com/Blazeeers/bypass-manager/internal/storage"
	"net"
	"strconv"
	"sync"
	"sync/atomic"
	"time"
)

// AdaptiveSession owns decisions for one confirmed external executor.
type liveAutomation struct {
	settings automation.Settings
	switches map[automation.Switch]automation.State
}

func (a *AdaptiveSession) switches() map[automation.Switch]automation.State {
	if v := a.live.Load(); v != nil {
		return v.switches
	}
	return a.effective
}

type AdaptiveSession struct {
	alt       alternateState
	live      atomic.Pointer[liveAutomation]
	owner     *Server
	seed      map[string]storage.ReachabilityCacheEntry
	rules     []config.ProfileRoute
	auto      automation.Settings
	effective map[automation.Switch]automation.State
	Mode      string
	Idle      int
	policyID  string
	network   atomic.Value
	counter   atomic.Uint64
	Counts    func() (int64, int64)
	policy    d.Policy
	Check     func(context.Context, string, string) (bool, bool)
	sched     *kr.Scheduler
	probes    atomic.Int64
	dropped   atomic.Int64
	qstats    qualityProbeStats
	lastEvent atomic.Int64
	mu        sync.Mutex
	targets   map[string]time.Time
	epoch     atomic.Uint64
	// armed — приватный relay смонтирован в конфиг движка (Arm/Ready).
	armed atomic.Bool
	// reserved — порты входов и релеев, которые не маршрутизируются (под mu).
	reserved map[int]bool
	// Flows — снимок активных потоков relay для connections.list; ставит
	// cmd при монтировании flowproxy (nil — relay не смонтирован).
	Flows func() []ConnectionInfo
	// tracker — пассивная аналитика качества (ленивое создание через qonce).
	qonce      sync.Once
	tracker    *quality.Tracker
	classifier *quality.Classifier
	switchBud  *quality.SwitchBudget
	// sampleMu/sampleDemand — спрос по ключам от посекундного сэмплирования
	// Flows() (quality_sample.go); защищено отдельно от degraded-состояния.
	sampleMu     sync.Mutex
	sampleDemand map[quality.Key][2]bool
	// sampleBulk/sampleBulkAt — признак объёма по КОНКРЕТНОМУ потоку
	// (FlowID → направления, показавшие прирост за такт не ниже минимального
	// уровня класса, и время последнего такого прироста). Живёт только пока
	// поток открыт и виден в Flows(); при исчезновении потока или TTL без
	// объёмного прироста (больше qualityDegradeHold) сбрасывается, поэтому
	// новый малый поток на том же ключе не наследует спрос. Таблица
	// ограничена числом активных потоков и жёстким cap sampleBulkMaxFlows.
	sampleBulk   map[uint64][2]bool
	sampleBulkAt map[uint64][2]time.Time
	// closeSeq — синтетические FlowID для ObserveClose без идентификатора потока.
	closeSeq atomic.Uint64
	// clock — источник времени сессии качества (nil — time.Now); подмена в тестах.
	clock func() time.Time
	// qualityEvery — период фоновой оценки деградации (0 — qualityTickInterval).
	qualityEvery time.Duration
	// qualityNoLoop — тесты двигают оценку вручную через evaluateQuality.
	qualityNoLoop bool
	// qualityCfg — единая конфигурация классификатора и бюджета переключений
	// (qualityConfig: не задана — DefaultClassifierConfig). Задаётся до Ready
	// (стенд §4 — StarterClassifierConfig) или тестом; меняется под qualityMu
	// только пока фоновый цикл оценки не запущен (setQualityConfig отказывает
	// при qualStop != nil). classifier/switchBud после старта цикла не
	// переприсваиваются, поэтому горутина evaluateQuality читает их без
	// qualityMu (happens-before: запуск горутины, sync.Once, ожидание выхода).
	qualityCfg    quality.ClassifierConfig
	qualityCfgSet bool
	qualityMu     sync.Mutex
	qualStop      chan struct{}
	qualDone      chan struct{}
	degradations  map[quality.Key]degradation
	corrSeq       atomic.Uint64
	lastEvents    map[string]time.Time
	// actionMu/actionTokens/actionAllow/actionEvents — токены подтверждения
	// routing.action_required, одноразовые разрешения allow_once и дедупликация
	// события 10 минут (routing_respond.go).
	actionMu     sync.Mutex
	actionTokens map[string]*routeActionToken
	actionAllow  []routeAllowance
	actionEvents map[string]time.Time
	// nr — пул узлов каталога и качественный выбор выхода новых потоков
	// (node_router.go): создаётся вместе с сессией, закрывается в Retire/Stop.
	nr *nodeRouter
}

func (s *Server) newAdaptive(st *storage.State, node string, in *config.Input) *AdaptiveSession {
	cfg := routing.SettingsFrom(st.Data)
	rc := cfg.Reachability
	// Full tunnel stays strict (no adaptive session, everything via proxy).
	// Split capture routes new TUN flows through the policy entry, so it needs
	// a session even when reachability automation is off: manual policy keeps
	// its own switches and is never promoted to automatic here.
	if cfg.Mode == "all" || cfg.TunFull() {
		return nil
	}
	split := cfg.TunSplit() || in.CaptureMode() == "tun_split"
	if !split && (rc.Mode == "off" || rc.Mode == "") {
		return nil
	}
	needed := split || rc.Mode == "all_captured"
	for _, v := range in.ProfileRoutes {
		if v.Path == "adaptive" {
			needed = true
		}
	}
	if !needed {
		return nil
	}
	s.reachCoord.Configure(rc.MaxEntries, rc.Persist)
	autoSettings, eff := adaptiveAutomation(st.Data, cfg)
	a := &AdaptiveSession{owner: s, Mode: rc.Mode, Idle: rc.UDPIdleSeconds, policyID: s.routingSettingsKey(st) + ":" + node, policy: reachPolicyFromSettings(cfg), auto: autoSettings, effective: eff}
	a.nr = newAdaptiveNodeRouter(a, st, in, node)
	a.initAlternates(st)
	a.rules = append([]config.ProfileRoute(nil), in.ProfileRoutes...)
	a.network.Store(s.reachNetworkID())
	if rc.Persist && s.reachCache != nil {
		if disk, err := s.reachCache.Load(); err == nil {
			a.seed = map[string]storage.ReachabilityCacheEntry{}
			for _, e := range disk.Entries {
				if validCached(e, time.Now()) && len(a.seed) < rc.MaxEntries {
					a.seed[e.KeyHMAC] = e
				}
			}
		}
	}
	// Гейт active_checks: планировщик проб создаётся и стартует только при
	// эффективном значении configured.
	if effectiveString(eff, automation.SwitchActiveChecks) == automation.ActiveChecksConfigured {
		a.targets = map[string]time.Time{}
		for _, v := range in.ProfileRoutes {
			if v.Path == "adaptive" && v.Target != "" {
				a.targets[v.Target] = time.Time{}
			}
		}
		a.sched = kr.NewScheduler(kr.SchedulerOptions{Workers: rc.ProbeWorkers, ProbesPerMinute: rc.ProbesPerMinute, Probe: a})
	}
	return a
}

// adaptiveAutomation — настройки автоматики и эффективные переключатели
// сессии. Для legacy-состояния без "automation" слой profile сохраняет
// прежнее поведение reachability: неизвестные назначения идут в adaptive-
// решение (auto), активные проверки следуют reachability.active_checks.
func adaptiveAutomation(data map[string]any, cfg routing.Settings) (automation.Settings, map[automation.Switch]automation.State) {
	settings := automation.FromLegacy(data)
	var c automation.Constraints
	if _, hasAuto := data["automation"]; !hasAuto && cfg.Reachability.Mode == "profiles" {
		prof := map[automation.Switch]automation.Constraint{
			automation.SwitchUnknownDestinations: {Value: automation.UnknownAuto, Reason: "legacy reachability.mode=profiles"},
		}
		if cfg.Reachability.ActiveChecks == automation.ActiveChecksConfigured {
			prof[automation.SwitchActiveChecks] = automation.Constraint{Value: automation.ActiveChecksConfigured, Reason: "legacy reachability.active_checks=configured"}
		}
		c.Profile = prof
	}
	return settings, settings.EffectiveWith(c)
}

func effectiveBool(eff map[automation.Switch]automation.State, sw automation.Switch) bool {
	b, _ := eff[sw].Effective.(bool)
	return b
}

func effectiveString(eff map[automation.Switch]automation.State, sw automation.Switch) string {
	s, _ := eff[sw].Effective.(string)
	return s
}

// defaultPath — путь по умолчанию из automation для неизвестных назначений.
func (a *AdaptiveSession) defaultPath() automation.Path {
	path := a.auto.DefaultPath
	if v := a.live.Load(); v != nil {
		path = v.settings.DefaultPath
	}
	switch path {
	case automation.PathDirect, automation.PathProxy, automation.PathBlock:
		return path
	}
	if a.policy.DirectAllowed {
		return automation.PathDirect
	}
	return automation.PathProxy
}

// Arm фиксирует, что приватные входы уже в конфиге движка: с этого момента
// Plan выдаёт маршруты, а зарезервированные порты (основной вход, приватные
// выходы и сам relay) отклоняются как reserved_port.
func (a *AdaptiveSession) Arm(reserved map[int]bool) {
	ports := make(map[int]bool, len(reserved))
	for p, on := range reserved {
		if on {
			ports[p] = true
		}
	}
	a.mu.Lock()
	a.reserved = ports
	a.mu.Unlock()
	a.armed.Store(true)
}

// PolicyRevision — ревизия политики, к которой привязаны решения сессии.
func (a *AdaptiveSession) PolicyRevision() string { return a.policyID }

func (a *AdaptiveSession) Ready() {
	a.armed.Store(true)
	a.owner.liveReach.Store(a)
	if a.nr != nil {
		// Движок подтверждён (старт + проверка пути): только теперь узел
		// пула становится Ready; без подтверждения передачи — degraded.
		a.nr.engineReady(a)
	}
	if a.sched != nil {
		a.sched.Start()
	}
	a.startQualityLoop()
}
func (a *AdaptiveSession) Retire() {
	a.stopQualityLoop()
	a.stopComparison()
	a.armed.Store(false)
	a.closeRouter()
	if a.owner != nil {
		a.owner.liveReach.CompareAndSwap(a, nil)
	}
	if a.sched != nil {
		a.sched.Stop()
	}
}
func (a *AdaptiveSession) key(target string, udp bool) (d.EndpointKey, error) {
	host, p, err := net.SplitHostPort(target)
	if err != nil {
		return d.EndpointKey{}, err
	}
	port, err := strconv.Atoi(p)
	if err != nil {
		return d.EndpointKey{}, err
	}
	transport := d.TransportTCP
	if udp {
		transport = d.TransportUDP
	}
	return d.NewEndpointKey(a.network.Load().(string), a.policyID, "default", transport, host, port)
}

// reasonDefaultPath — путь взят из default_path автоматики, не из правила
// и не из решения по доказательствам.
const reasonDefaultPath = "default_path"

func (a *AdaptiveSession) Route(target string, udp bool) (string, error) {
	path, _, err := a.route(target, udp)
	return path, err
}

// Plan — маршрут адаптивного назначения как явный список разрешённых
// выходов, без безусловного резерва direct→proxy: движок пробует только
// allowed (primary первым), пустой allowed — отказ. Резерв ["direct","proxy"]
// появляется лишь при effective fallback=true и только для primary=direct;
// для primary=proxy резерва нет. Политика, запрещающая direct (VPN-only),
// не выпускает direct в allowed никогда.
func (a *AdaptiveSession) Plan(target string, udp bool) (primary string, allowed []string, reason string) {
	return a.planFlow(0, target, udp)
}

// PlanFlow — решение для конкретного нового потока relay (FlowID из
// flowproxy.Request): для пути proxy потоку выдаётся lease на узел пула,
// освобождаемый при закрытии потока (ReleaseFlow). Plan — тот же выбор без
// lease (диагностика/совместимость).
func (a *AdaptiveSession) PlanFlow(flowID uint64, target string, udp bool) (primary string, allowed []string, reason string) {
	primary, allowed, reason = a.planFlow(flowID, target, udp)
	if a != nil && len(allowed) > 0 && allowed[len(allowed)-1] == "proxy" && reason != d.ReasonPolicyForced {
		if tag := a.selectedExit(target, udp); tag == "" {
			snap := a.altSnapshot()
			if udp && snap.dial != nil && len(snap.candidates) > 0 {
				// Для UDP-назначения подтверждённый выбор запрашивается по его
				// собственному ключу (транспорт udp), не по TCP-статистике.
				if k, ok := a.qualityKey(target, "proxy", true); ok {
					a.compareVPN(k)
				}
			}
		} else if primary == "proxy" {
			a.ReleaseFlow(flowID)
			primary = tag
			allowed = []string{tag}
			if effectiveBool(a.switches(), automation.SwitchFallback) {
				allowed = append(allowed, "proxy")
			}
			reason = "confirmed_goodput"
		} else {
			// primary=direct: подтверждённый альтернативный выход — первый
			// резерв после direct, исходный proxy остаётся резервом.
			allowed[len(allowed)-1] = tag
			allowed = append(allowed, "proxy")
		}
	}
	return
}

func (a *AdaptiveSession) planFlow(flowID uint64, target string, udp bool) (primary string, allowed []string, reason string) {
	if a == nil || a.owner == nil || !a.armed.Load() {
		return "", nil, "not_ready"
	}
	_, portStr, err := net.SplitHostPort(target)
	if err != nil {
		return "", nil, "invalid_target"
	}
	port, err := strconv.Atoi(portStr)
	if err != nil {
		return "", nil, "invalid_target"
	}
	a.mu.Lock()
	reserved := a.reserved[port]
	a.mu.Unlock()
	if reserved {
		return "", nil, "reserved_port"
	}
	path, why, err := a.route(target, udp)
	if err != nil {
		return "", nil, "invalid_target"
	}
	switch path {
	case "direct":
		if !a.policy.DirectAllowed {
			return "", nil, "direct_forbidden"
		}
		// Одноразовое разрешение allow_once (routing.respond): только для
		// следующего нового потока указанного scope, потребляется здесь.
		if why == d.ReasonPolicyForced {
			return "direct", []string{"direct"}, why
		}
		if a.consumeAllowOnce(target, udp) {
			return "proxy", []string{"proxy"}, actionReasonAllow
		}
		// Деградация direct (пассивный классификатор): новые потоки — на
		// разрешённый резерв proxy; открытые потоки не затрагиваются.
		if a.qualityPlanOverride(why, target, udp) {
			a.acquireProxyLease(flowID)
			return "proxy", []string{"proxy"}, reasonQualityDegraded
		}
		// quality.Rank: новый поток выбирает выход (direct/proxy) по реальным
		// метрикам Tracker (3 оценки, выигрыш ≥20% и ≥5 пунктов, бюджет,
		// automation-гейты). Открытые потоки уже закреплены на своём входе.
		// Явное правило профиля (policy_forced) сильнее автоматики.
		if why != d.ReasonPolicyForced && a.rankedPath("direct", target, udp) == "proxy" {
			a.acquireProxyLease(flowID)
			return "proxy", []string{"proxy"}, reasonQualityRank
		}
		allowed = []string{"direct"}
		if effectiveBool(a.switches(), automation.SwitchFallback) && a.policy.ProxyAllowed {
			allowed = append(allowed, "proxy")
		}
		return "direct", allowed, why
	case "proxy":
		if !a.policy.ProxyAllowed {
			return "", nil, "proxy_forbidden"
		}
		if why != d.ReasonPolicyForced && a.rankedPath("proxy", target, udp) == "direct" {
			allowed = []string{"direct"}
			if effectiveBool(a.switches(), automation.SwitchFallback) {
				allowed = append(allowed, "proxy")
			}
			return "direct", allowed, reasonQualityRank
		}
		a.acquireProxyLease(flowID)
		return "proxy", []string{"proxy"}, why
	case "block":
		return "", nil, "blocked"
	default:
		return "", nil, "no_path"
	}
}

// route — выбор пути и причина: явное правило или политика (policy_forced),
// default_path автоматики либо причина решения координатора.
func (a *AdaptiveSession) route(target string, udp bool) (string, string, error) {
	key, err := a.key(target, udp)
	if err != nil {
		return "", "", err
	}
	a.mu.Lock()
	if len(a.seed) > 0 {
		h := a.owner.reachCache.KeyHMAC(key.String())
		if e, ok := a.seed[h]; ok {
			delete(a.seed, h)
			if validCached(e, time.Now()) && (e.State == "direct_ok" || e.State == "proxy_ok") {
				a.owner.reachCoord.Restore(key, d.Path(e.Preferred), time.UnixMilli(e.LastGoodMS), time.Duration(e.TTLMs)*time.Millisecond)
			}
		}
	}
	a.mu.Unlock()
	if a.sched != nil && effectiveString(a.switches(), automation.SwitchActiveChecks) == automation.ActiveChecksConfigured && !udp && key.Port == 443 && key.Family == d.FamilyName {
		a.mu.Lock()
		next, exists := a.targets[key.Host]
		now := time.Now()
		if exists && !now.Before(next) && a.match(key.Host, "", 0) == "adaptive" {
			a.targets[key.Host] = now.Add(5 * time.Minute)
			if !a.sched.Schedule(key, d.PathDirect, now) {
				a.dropped.Add(1)
			}
		}
		a.mu.Unlock()
	}
	winner := a.match(key.Host, "", 0)
	// Гейт passive=false: пассивные наблюдения не меняют маршрут; выбор —
	// по политике (forced), иначе default_path из automation.
	if winner != "" && winner != "adaptive" {
		return winner, d.ReasonPolicyForced, nil
	}
	if !effectiveBool(a.switches(), automation.SwitchPassive) || (a.nodeAutomation().Preset == automation.PresetAutomatic && !effectiveBool(a.switches(), automation.SwitchSelectPath)) {
		if a.policy.Forced.Valid() {
			return string(a.policy.Forced), d.ReasonPolicyForced, nil
		}
		return string(a.defaultPath()), reasonDefaultPath, nil
	}
	// Гейт unknown_destinations: неизвестное назначение без правила при
	// default_path сразу получает путь по умолчанию; при auto — adaptive.
	if winner == "" && effectiveString(a.switches(), automation.SwitchUnknownDestinations) != automation.UnknownAuto {
		if a.policy.Forced.Valid() {
			return string(a.policy.Forced), d.ReasonPolicyForced, nil
		}
		return string(a.defaultPath()), reasonDefaultPath, nil
	}
	result := a.owner.reachCoord.Decide(key, a.policy, d.Availability{DirectOK: true, ProxyOK: true})
	return string(result.Route), result.Reason, nil
}
func (a *AdaptiveSession) Epoch() uint64 { return a.epoch.Load() }
func (a *AdaptiveSession) ObserveAt(epoch uint64, target, tag string, udp, ok bool) {
	// passive=false: пассивные наблюдения не меняют маршрут (активные пробы
	// пишут через record напрямую).
	if !effectiveBool(a.switches(), automation.SwitchPassive) {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if epoch != a.Epoch() {
		return
	}
	if a.owner.liveReach.Load() != a {
		return
	}
	key, err := a.key(target, udp)
	if err != nil {
		return
	}
	reachTag := tag
	for _, x := range a.altSnapshot().candidates {
		if x.Tag != "" && x.Tag == tag {
			reachTag = "proxy"
			break
		}
	}
	a.record(key, reachTag, ok, -1)
	a.recordQuality(key, tag, ok, -1)
}
func (a *AdaptiveSession) record(key d.EndpointKey, tag string, ok bool, rtt float64) {
	ev := d.Event{RTTMS: rtt, Type: d.EventFirstReply, Now: time.Now(), Path: d.Path(tag), Quality: d.QualityStrong, FlowID: a.counter.Add(1)}
	if !ok {
		ev.Type = d.EventConnectError
		ev.ErrorClass = d.ErrClassReset
	}
	st := a.owner.reachCoord.RecordEvent(key, ev)
	now := time.Now().Unix()
	if prev := a.lastEvent.Load(); prev < now && a.lastEvent.CompareAndSwap(prev, now) {
		a.owner.bus.Publish("reachability.changed", map[string]any{"state": st.String()})
	}
}

// Probe is invoked only for exact, configured HTTPS names used this session.
func (a *AdaptiveSession) Probe(ctx context.Context, key d.EndpointKey, path d.Path) kr.ProbeResult {
	result := kr.ProbeResult{Key: key, Path: path}
	epoch := a.epoch.Load()
	current := func() bool {
		return effectiveString(a.switches(), automation.SwitchActiveChecks) == automation.ActiveChecksConfigured && a.owner.liveReach.Load() == a && a.epoch.Load() == epoch && a.network.Load() == key.NetworkID
	}
	if !current() || a.Check == nil {
		return result
	}
	start := time.Now()
	ok, measured := a.Check(ctx, key.Host, string(path))
	a.probes.Add(1)
	if !measured || !current() || ctx.Err() == context.Canceled {
		return result
	}
	result.RTTMS = float64(time.Since(start).Microseconds()) / 1000
	result.OK = ok
	a.mu.Lock()
	if !current() {
		a.mu.Unlock()
		return result
	}
	a.record(key, string(path), ok, result.RTTMS)
	a.recordQuality(key, string(path), ok, result.RTTMS)
	a.mu.Unlock()
	if path == d.PathDirect && !ok {
		a.sched.Schedule(key, d.PathProxy, time.Now())
		a.mu.Lock()
		a.targets[key.Host] = time.Now().Add(30 * time.Second)
		a.mu.Unlock()
	}
	return result
}
