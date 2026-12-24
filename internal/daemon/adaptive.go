package daemon

import (
	"context"
	"github.com/Blazeeers/bypass-manager/internal/domain/automation"
	"github.com/Blazeeers/bypass-manager/internal/domain/config"
	"github.com/Blazeeers/bypass-manager/internal/domain/quality"
	d "github.com/Blazeeers/bypass-manager/internal/domain/reachability"
	"github.com/Blazeeers/bypass-manager/internal/domain/routes"
	"github.com/Blazeeers/bypass-manager/internal/domain/routing"
	"github.com/Blazeeers/bypass-manager/internal/domain/servicecatalog"
	kr "github.com/Blazeeers/bypass-manager/internal/kernel/reachability"
	"github.com/Blazeeers/bypass-manager/internal/storage"
	"net"
	"net/netip"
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
	// CheckPinned probes an already resolved and policy-authorized numeric
	// address. When set, Probe resolves and authorizes once and never asks
	// the probe path to resolve the host again.
	CheckPinned func(context.Context, string, netip.Addr, string) (bool, bool)
	sched       *kr.Scheduler
	probes      atomic.Int64
	dropped     atomic.Int64
	qstats      qualityProbeStats
	lastEvent   atomic.Int64
	mu          sync.Mutex
	targets     map[string]time.Time
	epoch       atomic.Uint64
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
	actionFlow   map[uint64]routeAllowance
	actionEvents map[string]time.Time
	// nr — пул узлов каталога и качественный выбор выхода новых потоков
	// (node_router.go): создаётся вместе с сессией, закрывается в Retire/Stop.
	nr *nodeRouter
	// profilePolicy — необязательная политика активного профиля и правил;
	// selectionRules сохраняет порядок правил для разрешения исключений.
	profilePolicy  *routing.ProfilePolicy
	selectionRules []routing.ProfileRule
	serviceCatalog servicecatalog.Catalog
	zapretUserOff  atomic.Bool
	tgwsManualOff  atomic.Bool
	policyMemo     *policyMemory
	routeMeta      []policyRouteMeta
	nativeMu       sync.RWMutex
	nativeRules    []NativePolicyRule
	nativeActive   atomic.Bool
	mainDirectOnly atomic.Bool
	mainOwner      atomic.Uint64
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
	a := &AdaptiveSession{owner: s, Mode: rc.Mode, Idle: rc.UDPIdleSeconds, policyID: s.routingSettingsKey(st) + ":" + node, policy: reachPolicyFromSettings(cfg), auto: autoSettings, effective: eff,
		profilePolicy: cfg.Selection.Policy, selectionRules: append([]routing.ProfileRule(nil), cfg.Selection.Rules...),
		serviceCatalog: cfg.ServiceCatalog, policyMemo: newPolicyMemory()}
	a.zapretUserOff.Store(cfg.ZapretUserOff)
	a.tgwsManualOff.Store(cfg.TgwsManualOff)
	a.nr = newAdaptiveNodeRouter(a, st, in, node)
	a.initAlternates(st)
	a.rules = adaptiveRoutes(in)
	a.initPolicyRoutes(cfg.Selection, effectiveBool(eff, automation.SwitchSelectPath))
	a.network.Store(s.reachNetworkID())
	if directOnlyOutboundMap(in.Server.Outbound) {
		a.SetMainOutboundDirect(true)
	}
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

// adaptiveRoutes adds explicit user routes from Input.UserRoutes to the
// session matcher even when the profile has no rules, preserving the same
// precedence tiers as engine compilation.
func adaptiveRoutes(in *config.Input) []config.ProfileRoute {
	rulesOut := append([]config.ProfileRoute(nil), in.ProfileRoutes...)
	needOrder := !in.ProfilePreserveOrder && (in.ProfileOrdered || config.ProfileNeedsOrder(rulesOut))
	seenRaw := func(target, path string) bool {
		for _, r := range rulesOut {
			if r.Raw && r.Target == target && r.Path == path {
				return true
			}
		}
		return false
	}
	for _, r := range routes.NormaliseRoutes(in.UserRoutes) {
		if r.Route != "direct" && r.Route != "proxy" {
			continue
		}
		if seenRaw(r.Domain, r.Route) {
			continue
		}
		rulesOut = append(rulesOut, config.ProfileRoute{
			Target: r.Domain, Path: r.Route, Server: r.Server, Raw: true,
		})
	}
	if needOrder {
		config.OrderProfile(rulesOut)
	}
	return rulesOut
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
		a.owner.clearMainOutboundDirect(a.mainOwner.Swap(0))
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
	primary, allowed, reason, _ = a.planFlowWith(0, target, udp, false, false)
	return
}

// PlanFlow — решение для конкретного нового потока relay (FlowID из
// flowproxy.Request): для пути proxy потоку выдаётся lease на узел пула,
// освобождаемый при закрытии потока (ReleaseFlow). Plan — тот же выбор без
// lease (диагностика/совместимость).
func (a *AdaptiveSession) PlanFlow(flowID uint64, target string, udp bool) (primary string, allowed []string, reason string) {
	primary, allowed, reason, _ = a.PlanFlowOwned(flowID, target, udp)
	return
}

// PolicyManagedUnknown reports whether all_captured unknown destinations are
// governed by an active profile policy in this session.
func (a *AdaptiveSession) PolicyManagedUnknown() bool {
	if a == nil || a.Mode != "all_captured" || a.profilePolicy == nil {
		return false
	}
	return effectiveBool(a.switches(), automation.SwitchSelectPath) &&
		effectiveString(a.switches(), automation.SwitchUnknownDestinations) == automation.UnknownAuto
}

// PlanFlowOwned is PlanFlow retaining explicit policy ownership for adapters.
func (a *AdaptiveSession) PlanFlowOwned(flowID uint64, target string, udp bool) (primary string, allowed []string, reason string, policyOwned bool) {
	primary, allowed, reason, policyOwned = a.planFlowWith(flowID, target, udp, true, true)
	if a != nil && !policyOwned && len(allowed) > 0 && allowed[len(allowed)-1] == "proxy" && reason != d.ReasonPolicyForced {
		if tag := a.selectedExit(target, udp); tag == "" {
			snap := a.altSnapshot()
			if udp && snap.dial != nil && len(snap.candidates) > 0 {
				// Для UDP-назначения подтверждённый выбор запрашивается по его
				// собственному ключу (транспорт udp), не по TCP-статистике.
				if k, ok := a.qualityKey(target, "proxy", true); ok {
					a.compareVPN(k)
				}
			}
		}
	}
	return
}

// flowTargetEligibility is the shared read-only gate between new-flow
// planning and diagnostics: session readiness, target syntax, reserved ports.
func (a *AdaptiveSession) flowTargetEligibility(target string) string {
	if a == nil || a.owner == nil || !a.armed.Load() {
		return "not_ready"
	}
	_, portStr, err := net.SplitHostPort(target)
	if err != nil {
		return "invalid_target"
	}
	port, err := strconv.Atoi(portStr)
	if err != nil {
		return "invalid_target"
	}
	a.mu.Lock()
	reserved := a.reserved[port]
	a.mu.Unlock()
	if reserved {
		return "reserved_port"
	}
	return ""
}

func (a *AdaptiveSession) planFlowWith(flowID uint64, target string, udp bool, reserve, consume bool) (primary string, allowed []string, reason string, policyOwned bool) {
	if reason := a.flowTargetEligibility(target); reason != "" {
		return "", nil, reason, false
	}
	if dec, _, ok := a.policyDecisionReserveFlow(flowID, target, "", 0, udp, reserve); ok {
		if key, kerr := a.key(target, udp); kerr == nil {
			a.scheduleActiveProbe(key, udp)
		}
		final := a.finalizePolicyDecision(flowID, target, udp, dec, consume)
		if final.Primary == "" {
			return "", nil, final.Reason, true
		}
		primary := final.Primary
		allowed := append([]string(nil), final.Allowed...)
		reason := final.Reason
		primary, allowed, reason = a.applyNativeConstraint(target, primary, allowed, reason, true)
		if primary == "" {
			return "", nil, reason, true
		}
		if primary == "proxy" && !final.Recovering {
			a.acquireProxyLease(flowID)
		}
		return primary, allowed, reason, true
	}
	path, why, err := a.route(target, udp)
	if err != nil {
		return "", nil, "invalid_target", false
	}
	// Side-effect-free candidate resolution is shared with pre-dial
	// revalidation; planning alone consumes allow_once and mutates rank/leases.
	primary, allowedList, reason := a.resolveLegacyAttempts(target, udp, path, why,
		func() bool { return a.consumeAllowOnceFlow(flowID, target, udp) }, true)
	primary, allowedList, reason = a.applyNativeConstraint(target, primary, allowedList, reason, false)
	if primary == "" {
		return "", nil, reason, false
	}
	switch primary {
	case "proxy":
		a.acquireProxyLease(flowID)
	case "direct":
	default:
		// A confirmed measured alternate exit is reserved when the flow binds
		// its actual upstream, not as a proxy lease up front.
	}
	return primary, allowedList, reason, false
}

func (a *AdaptiveSession) scheduleActiveProbe(key d.EndpointKey, udp bool) {
	if a == nil || a.sched == nil || udp || key.Port != 443 || key.Family != d.FamilyName {
		return
	}
	if effectiveString(a.switches(), automation.SwitchActiveChecks) != automation.ActiveChecksConfigured {
		return
	}
	if a.match(key.Host, "", 0) != "adaptive" || !a.probePathAllowed(key, d.PathDirect) {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	next, exists := a.targets[key.Host]
	now := time.Now()
	if exists && !now.Before(next) {
		a.targets[key.Host] = now.Add(5 * time.Minute)
		if !a.sched.Schedule(key, d.PathDirect, now) {
			a.dropped.Add(1)
		}
	}
}

// automationDefaultGateActive mirrors the planFlowWith/route gate that
// resolves automatic defaults by default_path before evidence-based decisions.
func (a *AdaptiveSession) automationDefaultGateActive() bool {
	return !effectiveBool(a.switches(), automation.SwitchPassive) ||
		(a.nodeAutomation().Preset == automation.PresetAutomatic && !effectiveBool(a.switches(), automation.SwitchSelectPath))
}

// automationFallbackPath returns the forced policy path or automation default.
func (a *AdaptiveSession) automationFallbackPath() (string, string) {
	if a.policy.Forced.Valid() {
		return string(a.policy.Forced), d.ReasonPolicyForced
	}
	return string(a.defaultPath()), reasonDefaultPath
}

// route — выбор пути и причина: явное правило или политика (policy_forced),
// default_path автоматики либо причина решения координатора.
func (a *AdaptiveSession) route(target string, udp bool) (string, string, error) {
	return a.resolveRoute(target, udp, true, true)
}

// resolveRoute is shared by planning and pending-attempt revalidation. Probe
// scheduling and cached-seed restoration are side effects enabled only when
// planning a new route.
func (a *AdaptiveSession) resolveRoute(target string, udp, probe, restoreSeed bool) (string, string, error) {
	key, err := a.key(target, udp)
	if err != nil {
		return "", "", err
	}
	if restoreSeed {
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
	}
	if probe {
		a.scheduleActiveProbe(key, udp)
	}
	if dec, _, ok := a.policyDecision(target, "", 0, udp); ok {
		if dec.Primary == "" {
			return "", dec.Reason, nil
		}
		return dec.Primary, dec.Reason, nil
	}
	route, _, matched := a.matchExplicit(key.Host, "", 0)
	winner := ""
	if matched {
		winner = route.Path
	} else if a.Mode == "all_captured" {
		winner = "adaptive"
	}
	// Гейт passive=false: пассивные наблюдения не меняют маршрут; выбор —
	// по политике (forced), иначе default_path из automation.
	if winner != "" && winner != "adaptive" {
		return winner, d.ReasonPolicyForced, nil
	}
	if a.automationDefaultGateActive() {
		path, reason := a.automationFallbackPath()
		return path, reason, nil
	}
	// Гейт unknown_destinations: unmatched catch-all (all_captured) is not an
	// explicit rule; default_path must win before policy, probes and fallback.
	if !matched && effectiveString(a.switches(), automation.SwitchUnknownDestinations) != automation.UnknownAuto {
		path, reason := a.automationFallbackPath()
		return path, reason, nil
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
	a.policyObservation(key, tag, ok)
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

var adaptiveProbeLookupIP = func(ctx context.Context, host string) ([]netip.Addr, error) {
	return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
}

func publicAdaptiveProbeAddr(ip netip.Addr) bool {
	ip = ip.Unmap()
	if !ip.IsValid() || !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.IsLoopback() {
		return false
	}
	return !netip.MustParsePrefix("100.64.0.0/10").Contains(ip)
}

// resolveProbeAddrs resolves the probe host once. The returned first address
// is the pinned numeric target.
func (a *AdaptiveSession) resolveProbeAddrs(ctx context.Context, host string) ([]netip.Addr, bool) {
	var addrs []netip.Addr
	if addr, err := netip.ParseAddr(host); err == nil {
		addrs = append(addrs, addr.Unmap())
	} else {
		ips, err := adaptiveProbeLookupIP(ctx, host)
		if err != nil || len(ips) == 0 {
			return nil, false
		}
		for _, ip := range ips {
			addrs = append(addrs, ip.Unmap())
		}
	}
	if len(addrs) == 0 {
		return nil, false
	}
	for _, ip := range addrs {
		if !publicAdaptiveProbeAddr(ip) {
			return nil, false
		}
	}
	return addrs, true
}

// probeAddrsAllowed checks explicit address/CIDR restrictions for the chosen
// path before any private upstream dial.
func (a *AdaptiveSession) probeAddrsAllowed(host string, addrs []netip.Addr, path d.Path) bool {
	if a == nil || a.owner == nil || a.owner.store == nil || len(addrs) == 0 {
		return false
	}
	st, err := a.owner.store.Load()
	if err != nil || st == nil {
		return false
	}
	settings := routing.SettingsFrom(st.Data)
	hp := a.owner.newHealthProbePolicy(st, settings, a.owner.zapretRunningForPlan() && !settings.ZapretUserOff)
	viaProxy := path == d.PathProxy
	for _, ip := range addrs {
		unmapped := ip.Unmap()
		if !hp.routeAllowedResolvedMainOnly(host, unmapped.String(), viaProxy) {
			return false
		}
		switch a.nativeAction(unmapped.String()) {
		case "block":
			return false
		case "proxy":
			if !viaProxy {
				return false
			}
		}
	}
	return true
}

// Probe is invoked only for exact, configured HTTPS names used this session.
func (a *AdaptiveSession) Probe(ctx context.Context, key d.EndpointKey, path d.Path) kr.ProbeResult {
	result := kr.ProbeResult{Key: key, Path: path}
	epoch := a.epoch.Load()
	current := func() bool {
		return effectiveString(a.switches(), automation.SwitchActiveChecks) == automation.ActiveChecksConfigured &&
			a.owner.liveReach.Load() == a && a.epoch.Load() == epoch && a.network.Load() == key.NetworkID &&
			a.probePathAllowed(key, path)
	}
	if !current() || (a.Check == nil && a.CheckPinned == nil) {
		return result
	}
	var pinned netip.Addr
	if a.CheckPinned != nil {
		addrs, resolved := a.resolveProbeAddrs(ctx, key.Host)
		if !resolved || !a.probeAddrsAllowed(key.Host, addrs, path) {
			return result
		}
		pinned = addrs[0]
	}
	if !current() {
		return result
	}
	start := time.Now()
	var ok, measured bool
	if a.CheckPinned != nil {
		ok, measured = a.CheckPinned(ctx, key.Host, pinned, string(path))
	} else {
		// Legacy/test Check seam is independent of DNS; production installs
		// CheckPinned and retains full resolved-address authorization above.
		ok, measured = a.Check(ctx, key.Host, string(path))
	}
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
	a.policyObservation(key, string(path), ok)
	a.mu.Unlock()
	if path == d.PathDirect && !ok && a.probePathAllowed(key, d.PathProxy) {
		a.sched.Schedule(key, d.PathProxy, time.Now())
		a.mu.Lock()
		a.targets[key.Host] = time.Now().Add(30 * time.Second)
		a.mu.Unlock()
	}
	return result
}
