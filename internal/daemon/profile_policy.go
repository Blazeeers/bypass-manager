package daemon

import (
	"context"
	"fmt"
	"net"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/domain/automation"
	"github.com/Blazeeers/bypass-manager/internal/domain/config"
	d "github.com/Blazeeers/bypass-manager/internal/domain/reachability"
	"github.com/Blazeeers/bypass-manager/internal/domain/routing"
	"github.com/Blazeeers/bypass-manager/internal/service"
	"github.com/Blazeeers/bypass-manager/internal/service/tgwsproxy"
)

const policyStateMaxEntries = 4096

// policyMemory bounds per-destination ordered-policy evidence. Keys are the
// canonical endpoint keys (network, active policy digest, scope, transport,
// host, port), so evidence never crosses destinations, transports or networks.
type policyTrialKey struct {
	key string
	tag string
}

type policyFlowReservation struct {
	key        string
	primaryTag string
	tags       []string
	// used records candidates actually bound to the flow so a close does not
	// discard their bounded recovery trial.
	used map[string]bool
}

type policyMemory struct {
	mu      sync.Mutex
	entries map[string]*routing.PolicyDestinationState
	order   []string
	max     int
	flows   map[uint64]policyFlowReservation
	owners  map[policyTrialKey]uint64
}

func newPolicyMemory() *policyMemory {
	return &policyMemory{
		entries: map[string]*routing.PolicyDestinationState{}, max: policyStateMaxEntries,
		flows: map[uint64]policyFlowReservation{}, owners: map[policyTrialKey]uint64{},
	}
}

func (m *policyMemory) snapshot(key string) *routing.PolicyDestinationState {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.entries[key].Clone()
}

func (m *policyMemory) candidateSnapshot(key string) map[string]any {
	if m == nil {
		return map[string]any{}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.entries[key].CandidateSnapshot()
}

func (m *policyMemory) touchLocked(key string, now time.Time) (*routing.PolicyDestinationState, bool) {
	if m.entries == nil {
		m.entries = map[string]*routing.PolicyDestinationState{}
	}
	if st, ok := m.entries[key]; ok {
		for i, k := range m.order {
			if k == key {
				m.order = append(m.order[:i], m.order[i+1:]...)
				break
			}
		}
		m.order = append(m.order, key)
		return st, true
	}
	if m.max <= 0 {
		m.max = policyStateMaxEntries
	}
	pinned := func(st *routing.PolicyDestinationState) bool {
		if st == nil {
			return false
		}
		for _, c := range st.Candidates {
			if c.TrialUntil.After(now) {
				return true
			}
		}
		return false
	}
	for len(m.entries) >= m.max && len(m.order) > 0 {
		evict := -1
		for i, candidate := range m.order {
			if !pinned(m.entries[candidate]) {
				evict = i
				break
			}
		}
		if evict < 0 {
			break
		}
		oldest := m.order[evict]
		m.order = append(m.order[:evict], m.order[evict+1:]...)
		delete(m.entries, oldest)
	}
	if len(m.entries) >= m.max {
		return &routing.PolicyDestinationState{Candidates: map[string]routing.PolicyCandidateState{}}, false
	}
	st := &routing.PolicyDestinationState{Candidates: map[string]routing.PolicyCandidateState{}}
	m.entries[key] = st
	m.order = append(m.order, key)
	return st, true
}

func (m *policyMemory) record(key, tag string, ok bool, now time.Time, p routing.ProfilePolicy, opts routing.PolicyOptions) routing.PolicyTransition {
	if m == nil || key == "" || tag == "" {
		return routing.PolicyTransition{}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	st, _ := m.touchLocked(key, now)
	if ok {
		return st.RecordSuccessWithOptions(tag, now, p, opts)
	}
	return st.RecordFailure(tag, now, p)
}

// evaluate runs the pure evaluator and atomically reserves bounded recovery
// trials for a real new flow. Reservations are owned by the flow so unused
// secondary trials can be released when the primary succeeds.
func (m *policyMemory) evaluate(key string, policy routing.ProfilePolicy, caps routing.PolicyCapabilities, opts routing.PolicyOptions, now time.Time, reserve bool) routing.PolicyDecision {
	return m.evaluateFlow(0, key, policy, caps, opts, now, reserve)
}

func (m *policyMemory) evaluateFlow(flowID uint64, key string, policy routing.ProfilePolicy, caps routing.PolicyCapabilities, opts routing.PolicyOptions, now time.Time, reserve bool) routing.PolicyDecision {
	if m == nil {
		return routing.EvaluatePolicy(policy, caps, opts, nil, now)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	var state *routing.PolicyDestinationState
	stored := false
	if opts.UseState {
		if reserve {
			state, stored = m.touchLocked(key, now)
		} else {
			state = m.entries[key]
		}
	}
	dec := routing.EvaluatePolicy(policy, caps, opts, state, now)
	if reserve && opts.UseState && state != nil && stored && len(dec.Allowed) > 0 {
		ttl := time.Duration(policy.WithDefaults().CooldownSeconds) * time.Second
		var reserved []string
		for _, cand := range dec.Candidates {
			if !cand.Recovering || !slices.Contains(dec.Allowed, cand.Tag) {
				continue
			}
			c := state.Candidates[cand.Tag]
			if c.TrialUntil.IsZero() || !c.TrialUntil.After(now) {
				c.TrialUntil = now.Add(ttl)
				state.Candidates[cand.Tag] = c
				state.Updated = now
				reserved = append(reserved, cand.Tag)
				if flowID != 0 {
					m.owners[policyTrialKey{key: key, tag: cand.Tag}] = flowID
				}
			}
		}
		if flowID != 0 && len(reserved) > 0 {
			if m.flows == nil {
				m.flows = map[uint64]policyFlowReservation{}
			}
			f := m.flows[flowID]
			f.key = key
			f.primaryTag = dec.Primary
			for _, tag := range reserved {
				if !slices.Contains(f.tags, tag) {
					f.tags = append(f.tags, tag)
				}
			}
			m.flows[flowID] = f
		}
	}
	return dec
}

// evaluateFlowDetached evaluates policy without mutating state, ignoring only
// trial reservations owned by flowID so revalidating the same pending attempt
// does not treat its own recovery reservation as an unrelated active trial.
func (m *policyMemory) evaluateFlowDetached(flowID uint64, key string, policy routing.ProfilePolicy, caps routing.PolicyCapabilities, opts routing.PolicyOptions, now time.Time) routing.PolicyDecision {
	if m == nil {
		return routing.EvaluatePolicy(policy, caps, opts, nil, now)
	}
	var state *routing.PolicyDestinationState
	m.mu.Lock()
	if opts.UseState && m.entries != nil {
		if orig := m.entries[key]; orig != nil {
			state = orig.Clone()
			if flowID != 0 {
				for tag, c := range state.Candidates {
					if m.owners[policyTrialKey{key: key, tag: tag}] == flowID {
						c.TrialUntil = time.Time{}
						state.Candidates[tag] = c
					}
				}
			}
		}
	}
	m.mu.Unlock()
	return routing.EvaluatePolicy(policy, caps, opts, state, now)
}

func (m *policyMemory) releaseFlowLocked(flowID uint64, keepTag string) {
	f, ok := m.flows[flowID]
	if !ok {
		return
	}
	var remaining []string
	for _, tag := range f.tags {
		if tag == keepTag {
			if f.used == nil {
				f.used = map[string]bool{}
			}
			f.used[tag] = true
			remaining = append(remaining, tag)
			continue
		}
		k := policyTrialKey{key: f.key, tag: tag}
		if m.owners[k] != flowID {
			continue
		}
		delete(m.owners, k)
		if st := m.entries[f.key]; st != nil {
			if c, exists := st.Candidates[tag]; exists && c.Down && tag != f.primaryTag && !f.used[tag] {
				// Primary recovery trials and trials actually bound to the flow stay
				// bounded by TrialUntil until confirmation, failure or expiry; only
				// unused alternatives are released.
				c.TrialUntil = time.Time{}
				st.Candidates[tag] = c
			}
		}
	}
	if len(remaining) == 0 {
		delete(m.flows, flowID)
	} else {
		f.tags = remaining
		m.flows[flowID] = f
	}
}

func (m *policyMemory) releaseFlow(flowID uint64, keepTag string) {
	if m == nil || flowID == 0 {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.releaseFlowLocked(flowID, keepTag)
}

// discardFlowTag releases a reservation for a skipped candidate without
// recording any failure evidence for that tag.
func (m *policyMemory) discardFlowTag(flowID uint64, tag string) {
	if m == nil || flowID == 0 || tag == "" {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	f, ok := m.flows[flowID]
	if !ok {
		return
	}
	var remaining []string
	for _, t := range f.tags {
		if t != tag {
			remaining = append(remaining, t)
			continue
		}
		k := policyTrialKey{key: f.key, tag: t}
		if m.owners[k] != flowID {
			continue
		}
		delete(m.owners, k)
		if st := m.entries[f.key]; st != nil {
			if c, exists := st.Candidates[t]; exists && c.Down && !f.used[t] {
				c.TrialUntil = time.Time{}
				st.Candidates[t] = c
			}
		}
	}
	if len(remaining) == 0 {
		delete(m.flows, flowID)
	} else {
		f.tags = remaining
		m.flows[flowID] = f
	}
}

func (m *policyMemory) invalidateTags(tags map[string]bool) {
	if m == nil || len(tags) == 0 {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for key, st := range m.entries {
		if st == nil {
			continue
		}
		for tag := range tags {
			delete(st.Candidates, tag)
			if st.LastGood == tag {
				st.LastGood = ""
			}
		}
		if len(st.Candidates) > 0 {
			continue
		}
		delete(m.entries, key)
		for i, ordered := range m.order {
			if ordered == key {
				m.order = append(m.order[:i], m.order[i+1:]...)
				break
			}
		}
	}
	for flowID, f := range m.flows {
		remaining := make([]string, 0, len(f.tags))
		for _, tag := range f.tags {
			if tags[tag] {
				delete(m.owners, policyTrialKey{key: f.key, tag: tag})
				continue
			}
			remaining = append(remaining, tag)
		}
		if len(remaining) == 0 {
			delete(m.flows, flowID)
			continue
		}
		f.tags = remaining
		m.flows[flowID] = f
	}
	for owner := range m.owners {
		if tags[owner.tag] {
			delete(m.owners, owner)
		}
	}
}

func (m *policyMemory) reset() {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.entries = map[string]*routing.PolicyDestinationState{}
	m.order = nil
	m.flows = map[uint64]policyFlowReservation{}
	m.owners = map[policyTrialKey]uint64{}
	m.mu.Unlock()
}

type policyRouteMeta struct {
	RulePath string
	Policy   *routing.ProfilePolicy
	Source   string
	Service  string
	Enabled  bool
}

type policyChoice struct {
	Policy  *routing.ProfilePolicy
	Source  string
	Service string
	Static  string
	Rule    string
}

func findSourceRule(rules []routing.ProfileRule, route config.ProfileRoute) (routing.ProfileRule, bool) {
	for _, rule := range rules {
		if route.Process != "" {
			if rule.Process != "" && strings.EqualFold(rule.Process, route.Process) {
				return rule, true
			}
			continue
		}
		if route.GamePort != 0 {
			if rule.GamePort == route.GamePort {
				return rule, true
			}
			continue
		}
		if route.Target == "" {
			continue
		}
		for _, domain := range rule.Domains {
			if domain == route.Target {
				return rule, true
			}
		}
	}
	return routing.ProfileRule{}, false
}

func (a *AdaptiveSession) initPolicyRoutes(sel routing.Selection, selectPath bool) {
	if a == nil || len(a.rules) == 0 {
		return
	}
	meta := make([]policyRouteMeta, len(a.rules))
	for i, route := range a.rules {
		rule, ok := findSourceRule(sel.Rules, route)
		if !ok || (rule.Path != "auto" && rule.Path != "tgws") {
			continue
		}
		p, source := sel.RulePolicy(rule)
		if p == nil {
			continue
		}
		if !route.Auto && route.Path != "adaptive" {
			// Legacy forced-VPN overrides resolve to fixed proxy rules; policy
			// must not replace that stronger fixed route.
			continue
		}
		meta[i] = policyRouteMeta{RulePath: rule.Path, Policy: p, Source: source, Service: rule.Service, Enabled: route.Path == "adaptive" || selectPath}
	}
	a.routeMeta = meta
}

func (a *AdaptiveSession) inactiveTGWSRoute(route config.ProfileRoute, meta policyRouteMeta) config.ProfileRoute {
	if a == nil || route.Path != "adaptive" || meta.RulePath != "tgws" || meta.Policy == nil ||
		effectiveBool(a.switches(), automation.SwitchSelectPath) {
		return route
	}
	// A live select_path=false transition retains the adaptive rule entry;
	// restore the legacy compiled TGWS proxy semantics without mutating it.
	route.Path = "proxy"
	route.Auto = false
	route.Policy = false
	route.Forced = false
	route.RequiresVPN = true
	route.FallbackDirect = false
	return route
}

func (a *AdaptiveSession) matchExplicit(host, process string, game int) (config.ProfileRoute, policyRouteMeta, bool) {
	if a == nil {
		return config.ProfileRoute{}, policyRouteMeta{}, false
	}
	for i, r := range a.rules {
		if r.Process != "" && strings.EqualFold(process, r.Process) || r.GamePort != 0 && game == r.GamePort {
			var meta policyRouteMeta
			if i < len(a.routeMeta) {
				meta = a.routeMeta[i]
			}
			return a.inactiveTGWSRoute(r, meta), meta, true
		}
		if r.Target == "" {
			continue
		}
		if matched, _ := routing.MatchRuleDomain(r.Target, host); matched {
			meta := routeMetaAt(a.routeMeta, i)
			return a.inactiveTGWSRoute(r, meta), meta, true
		}
	}
	return config.ProfileRoute{}, policyRouteMeta{}, false
}

func routeMetaAt(meta []policyRouteMeta, i int) policyRouteMeta {
	if i >= 0 && i < len(meta) {
		return meta[i]
	}
	return policyRouteMeta{}
}

func (a *AdaptiveSession) match(host, process string, game int) string {
	if route, _, ok := a.matchExplicit(host, process, game); ok {
		return route.Path
	}
	if a != nil && a.Mode == "all_captured" {
		return "adaptive"
	}
	return ""
}

func (a *AdaptiveSession) resolvePolicyChoice(host, process string, game int) (policyChoice, config.ProfileRoute, policyRouteMeta, bool, bool) {
	if a == nil || a.profilePolicy == nil && len(a.selectionRules) == 0 {
		return policyChoice{}, config.ProfileRoute{}, policyRouteMeta{}, false, false
	}
	route, meta, matched := a.matchExplicit(host, process, game)
	if matched {
		if meta.Policy == nil || !meta.Enabled || meta.RulePath == "" {
			return policyChoice{}, route, meta, true, false
		}
		choice := policyChoice{Policy: meta.Policy, Source: meta.Source, Service: meta.Service, Rule: meta.RulePath}
		if route.Path != "adaptive" {
			choice.Static = route.Path
		}
		return choice, route, meta, true, true
	}
	if a.profilePolicy == nil {
		return policyChoice{}, route, meta, false, false
	}
	return policyChoice{Policy: a.profilePolicy, Source: "profile"}, route, meta, false, true
}

func (a *AdaptiveSession) releasePolicyFlowReservations(flowID uint64, keepTag string) {
	if a != nil && a.policyMemo != nil {
		a.policyMemo.releaseFlow(flowID, keepTag)
	}
}

func (a *AdaptiveSession) resetPolicyState() {
	if a != nil && a.policyMemo != nil {
		a.policyMemo.reset()
	}
}

func selectPathEnabled(data map[string]any, settings routing.Settings) bool {
	_, eff := adaptiveAutomation(data, settings)
	return effectiveBool(eff, automation.SwitchSelectPath)
}

func fallbackEnabled(data map[string]any, settings routing.Settings) bool {
	_, eff := adaptiveAutomation(data, settings)
	return effectiveBool(eff, automation.SwitchFallback)
}

func policyUsesStrategy(policy routing.ProfilePolicy, strategy string) bool {
	return slices.Contains(policy.WithDefaults().Strategies, strategy)
}

func policyNodeIDs(policy *routing.ProfilePolicy) []string {
	if policy == nil {
		return nil
	}
	var out []string
	for _, strategy := range policy.WithDefaults().Strategies {
		id, ok := strings.CutPrefix(strategy, "node:")
		if !ok || id == "" || slices.Contains(out, id) {
			continue
		}
		out = append(out, id)
	}
	return out
}

func policyDeclaresNode(policy *routing.ProfilePolicy, id string) bool {
	if policy == nil || id == "" {
		return false
	}
	return slices.Contains(policyNodeIDs(policy), id)
}

// requestedPolicyNodeIDs preserves the declaration order of explicit node
// strategies in the active profile and its rule-level exceptions.
func (a *AdaptiveSession) requestedPolicyNodeIDs() []string {
	if a == nil {
		return nil
	}
	var out []string
	add := func(p *routing.ProfilePolicy) {
		for _, id := range policyNodeIDs(p) {
			if !slices.Contains(out, id) {
				out = append(out, id)
			}
		}
	}
	add(a.profilePolicy)
	for _, rule := range a.selectionRules {
		if rule.Policy != nil && (rule.Path == "auto" || rule.Path == "tgws") {
			add(rule.Policy)
		}
	}
	return out
}

// UpstreamAuthorizedFor revalidates a pending candidate for the destination
// against current destination and automation permissions.
func (a *AdaptiveSession) UpstreamAuthorizedFor(target, tag string, udp bool) bool {
	return a.UpstreamAuthorizedAttempt(0, target, tag, udp)
}

// UpstreamAuthorizedAttempt revalidates a pending flow candidate immediately
// before a relay dial: live destination policy/fallback, current automation
// node gates, catalog/package/expiry/transport/explicit limits. It is
// read-only and never consumes allow_once or another recovery reservation.
func (a *AdaptiveSession) UpstreamAuthorizedAttempt(flowID uint64, target, tag string, udp bool) bool {
	if a == nil || tag == "" || !a.armed.Load() {
		// A retired/unarmed session must never authorize a pending dial.
		return false
	}
	if target != "" {
		if reason := a.flowTargetEligibility(target); reason != "" {
			return false
		}
		switch a.nativeAction(target) {
		case "block":
			return false
		case "proxy":
			if tag == "direct" {
				return false
			}
		}
		if effectiveBool(a.switches(), automation.SwitchSelectPath) {
			dec, choice, ok := a.policyDecisionFlow(flowID, target, "", 0, udp, false, true)
			if ok && choice.Policy != nil {
				final := a.finalizePolicyDecision(flowID, target, udp, dec, false)
				final.Primary, final.Allowed, final.Reason = a.applyNativeConstraint(target, final.Primary, final.Allowed, final.Reason, true)
				if final.Primary == "" || !slices.Contains(final.Allowed, tag) {
					return false
				}
				if tag == "direct" {
					return a.policy.DirectAllowed
				}
				if tag == "proxy" {
					return a.policy.ProxyAllowed && !a.mainOutboundIsDirect() && !(udp && a.mainOutboundUDPDisabled())
				}
				return a.UpstreamAuthorized(tag, udp)
			}
		}
		return a.routeAttemptAuthorized(flowID, target, udp, tag)
	}
	return a.UpstreamAuthorized(tag, udp)
}

// routeAttemptAuthorized resolves the same legacy candidate set as PlanFlow
// without consuming allowances, probing or mutating quality/rank state, then
// applies live upstream revocation checks.
func (a *AdaptiveSession) routeAttemptAuthorized(flowID uint64, target string, udp bool, tag string) bool {
	path, why, err := a.resolveRoute(target, udp, false, false)
	if err != nil {
		return false
	}
	primary, allowed, reason := a.resolveLegacyAttempts(target, udp, path, why,
		func() bool { return a.hasAllowOnce(target, udp) || a.hasFlowAllowOnce(flowID, target, udp) }, false)
	primary, allowed, _ = a.applyNativeConstraint(target, primary, allowed, reason, false)
	if primary == "" || !slices.Contains(allowed, tag) {
		return false
	}
	if tag == "proxy" && a.mainOutboundIsDirect() {
		// Fixed VPN/proxy restrictions were rejected by resolveLegacyAttempts;
		// an unrestricted legacy path may still revalidate its authorized tag.
		return a.policy.ProxyAllowed && !(udp && a.mainOutboundUDPDisabled())
	}
	return a.UpstreamAuthorized(tag, udp)
}

// resolveLegacyAttempts is the side-effect-free legacy candidate resolver
// shared by PlanFlow and pending-attempt authorization. allowOnce may consume
// (planning) or inspect (authorization); rankApply controls whether quality
// rank commits its hysteresis/switch state.
func (a *AdaptiveSession) resolveLegacyAttempts(target string, udp bool, path, why string, allowOnce func() bool, rankApply bool) (string, []string, string) {
	var primary string
	var allowed []string
	var reason string
	fixedRoute, fixedMatched := a.fixedProxyRoute(target)
	fixedProxy := fixedMatched ||
		why == d.ReasonPolicyForced && (path == "proxy" || path == "vpn" || path == "tgws")
	selectedDirect := a.mainOutboundIsDirect()
	fixedNamed := false
	fixedTag := "proxy"
	fixedBound := true
	if fixedProxy && fixedMatched && fixedRoute.Server != "" {
		if !a.isMainServer(fixedRoute.Server) {
			fixedNamed = true
		}
		selectedDirect = a.routeOutboundDirect(fixedRoute.Server)
		if tag, ok := a.fixedProxyServerTag(fixedRoute.Server); ok {
			fixedTag = tag
		} else {
			fixedBound = false
		}
	}
	proxyAvailable := a.policy.ProxyAllowed && !(selectedDirect && fixedProxy) && fixedBound
	if udp && a.mainOutboundUDPDisabled() && !fixedNamed {
		proxyAvailable = false
	}
	switch path {
	case "direct", "zapret":
		if !a.policy.DirectAllowed {
			return "", nil, "direct_forbidden"
		}
		if why == d.ReasonPolicyForced {
			primary, allowed, reason = "direct", []string{"direct"}, why
			break
		}
		if allowOnce != nil && allowOnce() && proxyAvailable {
			primary, allowed, reason = "proxy", []string{"proxy"}, actionReasonAllow
			break
		}
		if proxyAvailable && a.qualityPlanOverride(why, target, udp) {
			primary, allowed, reason = "proxy", []string{"proxy"}, reasonQualityDegraded
			break
		}
		if proxyAvailable && a.rankedPathMode("direct", target, udp, rankApply) == "proxy" {
			primary, allowed, reason = "proxy", []string{"proxy"}, reasonQualityRank
			break
		}
		primary = "direct"
		allowed = []string{"direct"}
		if effectiveBool(a.switches(), automation.SwitchFallback) && proxyAvailable {
			allowed = append(allowed, "proxy")
		}
		reason = why
	case "proxy", "vpn", "tgws":
		if !proxyAvailable {
			return "", nil, "proxy_forbidden"
		}
		if path == "proxy" && why != d.ReasonPolicyForced && a.policy.DirectAllowed &&
			a.rankedPathMode("proxy", target, udp, rankApply) == "direct" {
			primary = "direct"
			allowed = []string{"direct"}
			if effectiveBool(a.switches(), automation.SwitchFallback) {
				allowed = append(allowed, "proxy")
			}
			reason = reasonQualityRank
			break
		}
		primary, allowed, reason = "proxy", []string{"proxy"}, why
	case "block":
		return "", nil, "blocked"
	default:
		return "", nil, "no_path"
	}
	if fixedNamed && fixedTag != "" && primary != "" {
		if primary == "proxy" {
			primary = fixedTag
		}
		for i := range allowed {
			if allowed[i] == "proxy" {
				allowed[i] = fixedTag
			}
		}
	}
	if primary != "" && len(allowed) > 0 && allowed[len(allowed)-1] == "proxy" && reason != d.ReasonPolicyForced {
		if tag := a.selectedExit(target, udp); tag != "" {
			if primary == "proxy" {
				primary = tag
				allowed = []string{tag}
				if effectiveBool(a.switches(), automation.SwitchFallback) {
					allowed = append(allowed, "proxy")
				}
				reason = "confirmed_goodput"
			} else if primary == "direct" {
				allowed[len(allowed)-1] = tag
				allowed = append(allowed, "proxy")
			}
		}
	}
	return primary, allowed, reason
}

// UpstreamAuthorized revalidates a configured upstream tag using the live
// session snapshot (catalog, package/expiry, transport, explicit restrictions,
// automation node gates and the pool allowlist). Destination-aware fallback
// checks use UpstreamAuthorizedFor.
func (a *AdaptiveSession) UpstreamAuthorized(tag string, udp bool) bool {
	if a == nil || tag == "" {
		return false
	}
	if tag == "direct" {
		return a.policy.DirectAllowed
	}
	if tag == "proxy" {
		return a.policy.ProxyAllowed && !a.mainOutboundIsDirect() && !(udp && a.mainOutboundUDPDisabled())
	}
	if !a.nodeAlternatesAllowed() {
		return false
	}
	now := a.now()
	requested := a.requestedPolicyNodeIDs()
	for _, x := range a.altSnapshot().candidates {
		if x.Tag != tag {
			continue
		}
		if !a.permitsExit(x, now) {
			return false
		}
		if m, ok := a.nodeMetaSnapshot(x.ID); ok {
			if m.stale != "" || m.pinned || !m.packageOK {
				return false
			}
			if !m.expires.IsZero() && !now.Before(m.expires) {
				return false
			}
			if m.explicit && !slices.Contains(requested, x.ID) {
				return false
			}
			if !protocolsSupport(transportsForMeta(m), udp) {
				return false
			}
		}
		if a.isExplicitNode(x.ID) && !slices.Contains(requested, x.ID) {
			return false
		}
		return protocolsSupport(x.Protocols, udp)
	}
	return false
}

// ReleaseUpstreamReservation drops a skipped candidate reservation without
// recording failure evidence for the skipped tag.
func (a *AdaptiveSession) ReleaseUpstreamReservation(flowID uint64, upstream string) {
	if a == nil || flowID == 0 || upstream == "" {
		return
	}
	if a.policyMemo != nil {
		a.policyMemo.discardFlowTag(flowID, upstream)
	}
	if a.nr != nil {
		a.nr.failFlow(flowID, upstream)
	}
}

func (a *AdaptiveSession) isExplicitNode(id string) bool {
	if a == nil || a.nr == nil || id == "" {
		return false
	}
	a.nr.mu.Lock()
	defer a.nr.mu.Unlock()
	return a.nr.metas[id].explicit
}

func (a *AdaptiveSession) nodeMetaSnapshot(id string) (nodeMeta, bool) {
	if a == nil || a.nr == nil {
		return nodeMeta{}, false
	}
	a.nr.mu.Lock()
	defer a.nr.mu.Unlock()
	m, ok := a.nr.metas[id]
	return m, ok
}

func (a *AdaptiveSession) nodeMetasSnapshot() map[string]nodeMeta {
	if a == nil || a.nr == nil {
		return nil
	}
	a.nr.mu.Lock()
	defer a.nr.mu.Unlock()
	out := make(map[string]nodeMeta, len(a.nr.metas))
	for id, m := range a.nr.metas {
		out[id] = m
	}
	return out
}

// Module capability checks are refreshed on each decision so stopped or
// newly started modules and user-off toggles take effect without rebuilding
// the adaptive session. Managed modules use process state only (no sockets).
func (a *AdaptiveSession) policyZapretAvailable() bool {
	if a == nil || a.owner == nil || a.zapretUserOff.Load() {
		return false
	}
	return a.owner.zapretRunningForPlan()
}

func (s *Server) managedTGWSReady(m *managedTG) bool {
	if s == nil || m == nil || m.s == nil || s.moduleRT == nil {
		return false
	}
	rt := s.moduleRT
	ad, ok := rt.Adapter(m.id).(*tgwsproxy.Adapter)
	if !ok {
		return false
	}
	rt.mu.Lock()
	st := rt.states[m.id]
	if st == nil || st.proc == nil || st.observed != ModRTRunning {
		rt.mu.Unlock()
		return false
	}
	proc := st.proc
	rt.mu.Unlock()
	readiness, host, port, err := ad.CachedReadinessEndpoint(context.Background())
	if err != nil || readiness.State != service.ReadinessReady {
		return false
	}
	expected := s.tgSettings()
	if expected["host"] != host || fmt.Sprint(expected["port"]) != strconv.Itoa(port) {
		return false
	}
	rt.mu.Lock()
	st2 := rt.states[m.id]
	ready := st2 == st && st2 != nil && st2.proc == proc && st2.observed == ModRTRunning
	rt.mu.Unlock()
	return ready
}

func (a *AdaptiveSession) policyTGWSModuleAvailable() bool {
	if a == nil || a.owner == nil || a.tgwsManualOff.Load() {
		return false
	}
	tg := a.owner.tgwsController()
	if tg == nil {
		return false
	}
	if m, managed := tg.(*managedTG); managed {
		return a.owner.managedTGWSReady(m)
	}
	return tg.Status(context.Background()).Observed == "running"
}

func protocolsSupport(protocols []string, udp bool) bool {
	if len(protocols) == 0 {
		return true
	}
	required := "tcp"
	if udp {
		required = "udp"
	}
	return slices.Contains(protocols, required)
}

// mainOutboundUDPDisabled reports an explicit udp=false for the current main
// node. Missing metadata keeps the legacy default (UDP allowed).
func (a *AdaptiveSession) mainOutboundUDPDisabled() bool {
	if a == nil || a.nr == nil {
		return false
	}
	a.nr.mu.Lock()
	defer a.nr.mu.Unlock()
	return a.nr.mainUDPDisabled
}

// staticPolicyCapabilities describes the transports a static engine can
// actually emit. Node exits and TGWS remain adaptive-relay features, and full
// tunnel forbids direct/zapret even when a policy declares them.
func staticPolicyDecision(policy routing.ProfilePolicy, zapret, full, allowFallback bool, now time.Time) routing.PolicyDecision {
	return staticPolicyDecisionWithProxy(policy, zapret, full, allowFallback, true, now)
}

func staticPolicyDecisionWithProxy(policy routing.ProfilePolicy, zapret, full, allowFallback, proxyAllowed bool, now time.Time) routing.PolicyDecision {
	return staticPolicyDecisionWithCaps(policy, zapret, full, allowFallback, proxyAllowed, true, now)
}

func staticPolicyDecisionWithCaps(policy routing.ProfilePolicy, zapret, full, allowFallback, proxyAllowed, directAllowed bool, now time.Time) routing.PolicyDecision {
	caps := staticPolicyCapabilities(policy, zapret, full, proxyAllowed)
	caps.DirectAllowed = caps.DirectAllowed && directAllowed
	return routing.EvaluatePolicy(policy, caps, routing.PolicyOptions{AllowFallback: allowFallback}, nil, now)
}

func policyCandidateStrategy(dec routing.PolicyDecision, tag string) string {
	if tag == "" {
		return ""
	}
	for _, cand := range dec.Candidates {
		if cand.Tag == tag {
			return cand.Strategy
		}
	}
	return ""
}

func (a *AdaptiveSession) staticPolicyDecision(policy routing.ProfilePolicy) routing.PolicyDecision {
	return a.staticPolicyDecisionForServer(policy, "")
}

func (a *AdaptiveSession) staticPolicyDecisionForServer(policy routing.ProfilePolicy, server string) routing.PolicyDecision {
	zapret := false
	full := a != nil && !a.policy.DirectAllowed
	allowFallback := false
	if a != nil {
		allowFallback = effectiveBool(a.switches(), automation.SwitchFallback)
		if a.owner != nil && a.owner.store != nil {
			if st, err := a.owner.store.Load(); err == nil {
				settings := routing.SettingsFrom(st.Data)
				zapret = a.owner.zapretRunningForPlan() && !settings.ZapretUserOff
				full = settings.Mode == "all" || settings.TunFull()
				allowFallback = fallbackEnabled(st.Data, settings)
			}
		}
	}
	now := time.Time{}
	if a != nil {
		now = a.now()
	}
	proxyAllowed := !a.routeOutboundDirect(server)
	return staticPolicyDecisionWithProxy(policy, zapret, full, allowFallback, proxyAllowed, now)
}

func staticPolicyCapabilities(policy routing.ProfilePolicy, zapret, full, proxyAllowed bool) routing.PolicyCapabilities {
	caps := routing.PolicyCapabilities{
		DirectAllowed:   !full,
		ProxyAllowed:    proxyAllowed,
		ZapretAvailable: !full && zapret,
		Exits:           map[string]string{},
		AuthorizedNodes: map[string]bool{},
	}
	for _, strategy := range policy.WithDefaults().Strategies {
		if id, ok := strings.CutPrefix(strategy, "node:"); ok {
			caps.AuthorizedNodes[id] = true
		}
	}
	return caps
}

func (a *AdaptiveSession) policyCapabilities(udp bool, choice policyChoice) routing.PolicyCapabilities {
	caps := routing.PolicyCapabilities{
		DirectAllowed:   a.policy.DirectAllowed,
		ProxyAllowed:    a.policy.ProxyAllowed && !a.mainOutboundIsDirect() && !(udp && a.mainOutboundUDPDisabled()),
		Exits:           map[string]string{},
		AuthorizedNodes: map[string]bool{},
		TGWSClient:      false, // generic captured traffic is not the TGWS client context
	}
	if choice.Policy != nil && policyUsesStrategy(*choice.Policy, routing.StrategyTGWS) {
		if g, ok := a.serviceCatalog.Group(choice.Service); ok && g.UsesMechanism("tgws") {
			caps.TGWSContext = true
		}
		caps.TGWSModule = a.policyTGWSModuleAvailable()
	}
	if choice.Policy != nil && policyUsesStrategy(*choice.Policy, routing.StrategyZapret) {
		caps.ZapretAvailable = a.policyZapretAvailable()
	}
	if !effectiveBool(a.switches(), automation.SwitchSelectNode) ||
		!effectiveBool(a.switches(), automation.SwitchSwitchNode) ||
		!effectiveBool(a.switches(), automation.SwitchMultiNode) ||
		effectiveBool(a.switches(), automation.SwitchAskBeforeSwitch) ||
		a.nodeAutomation().Pool.MaxReady == 1 ||
		a.nr != nil && a.nr.pinnedID() != "" {
		caps.NodeSelectionBlocked = true
	}
	now := a.now()
	declared := map[string]bool{}
	for _, id := range policyNodeIDs(choice.Policy) {
		declared[id] = true
	}
	for _, x := range a.altSnapshot().candidates {
		if x.Tag == "" || x.Tag == "direct" || x.Tag == "proxy" {
			continue
		}
		if !a.permitsExit(x, now) {
			continue
		}
		if m, ok := a.nodeMetaSnapshot(x.ID); ok && m.stale != "" {
			continue
		}
		if a.isExplicitNode(x.ID) && !declared[x.ID] {
			continue
		}
		caps.AuthorizedNodes[x.ID] = true
		if !protocolsSupport(x.Protocols, udp) {
			continue
		}
		caps.Exits[x.ID] = x.Tag
	}
	if a.nr != nil {
		pool := a.nodeAutomation().Pool
		for id, m := range a.nodeMetasSnapshot() {
			if id == a.nr.engine || m.pinned || !m.packageOK {
				continue
			}
			if len(pool.Allow) > 0 && !slices.Contains(pool.Allow, id) {
				continue
			}
			if !m.expires.IsZero() && !now.Before(m.expires) {
				continue
			}
			if m.stale != "" {
				if m.stale == "node_unavailable" {
					caps.AuthorizedNodes[id] = true
				}
				continue
			}
			if m.explicit && !declared[id] {
				continue
			}
			caps.AuthorizedNodes[id] = true
		}
	}
	return caps
}

// policyDecisionReserve is the read-only deterministic decision shared by
// planning and diagnostics, except reserve=true atomically reserves a bounded
// recovery trial for a real new flow. The endpoint key is built before any
// matching so canonical DNS spelling is enforced everywhere.
func (a *AdaptiveSession) policyDecisionReserve(target string, process string, game int, udp bool, reserve bool) (routing.PolicyDecision, policyChoice, bool) {
	return a.policyDecisionReserveFlow(0, target, process, game, udp, reserve)
}

func (a *AdaptiveSession) policyDecisionReserveFlow(flowID uint64, target string, process string, game int, udp bool, reserve bool) (routing.PolicyDecision, policyChoice, bool) {
	return a.policyDecisionFlow(flowID, target, process, game, udp, reserve, false)
}

func (a *AdaptiveSession) policyDecisionFlow(flowID uint64, target string, process string, game int, udp bool, reserve, ignoreOwnTrials bool) (routing.PolicyDecision, policyChoice, bool) {
	var zero routing.PolicyDecision
	if a == nil || a.owner == nil || !a.armed.Load() {
		return zero, policyChoice{}, false
	}
	if !effectiveBool(a.switches(), automation.SwitchSelectPath) {
		return zero, policyChoice{}, false
	}
	key, err := a.key(target, udp)
	if err != nil {
		return zero, policyChoice{}, false
	}
	choice, route, _, matched, ok := a.resolvePolicyChoice(key.Host, process, game)
	if !ok || choice.Policy == nil {
		return zero, policyChoice{}, false
	}
	if !matched {
		// Unknown destinations reach the relay only in all_captured mode and
		// when automation permits automatic unknown selection.
		if a.Mode != "all_captured" || effectiveString(a.switches(), automation.SwitchUnknownDestinations) != automation.UnknownAuto {
			return zero, policyChoice{}, false
		}
	}
	if matched && choice.Static != "" {
		eval := a.staticPolicyDecisionForServer(*choice.Policy, route.Server)
		if udp && choice.Static == "proxy" && a.isMainServer(route.Server) && a.mainOutboundUDPDisabled() {
			eval.Primary = ""
			eval.Strategy = ""
			eval.Allowed = []string{}
			eval.Candidates = nil
			eval.Recovering = false
			eval.Trial = false
			eval.Exhausted = true
			eval.Reason = "policy_exhausted"
			return eval, choice, true
		}
		if route.RequiresVPN && a.routeOutboundDirect(route.Server) {
			// An explicit/protected proxy route cannot inherit an automatic
			// direct fallback when its selected outbound is physically direct.
			eval.Primary = ""
			eval.Strategy = ""
			eval.Allowed = []string{}
			eval.Candidates = nil
			eval.Recovering = false
			eval.Trial = false
			eval.Exhausted = true
			eval.Reason = "policy_exhausted"
			return eval, choice, true
		}
		if choice.Static == "block" {
			// A static block is an explicit restriction/exhaustion result even
			// when the policy itself would have succeeded statically. Never keep
			// success-only fields or a policy_primary reason on a blocked route.
			eval.Primary = ""
			eval.Strategy = ""
			eval.Allowed = []string{}
			eval.Candidates = nil
			eval.Reason = "policy_exhausted"
			eval.Exhausted = true
			eval.Recovering = false
			eval.Trial = false
			return eval, choice, true
		}
		if eval.Primary == "" {
			// Current capabilities exhausted every declared strategy (for
			// example a VPN-only policy on a direct-only main). Never expose a
			// stale static path that the evaluator did not authorize.
			eval.Primary = ""
			eval.Strategy = ""
			eval.Allowed = []string{}
			eval.Candidates = nil
			eval.Recovering = false
			eval.Trial = false
			eval.Exhausted = true
			if eval.Reason == "" {
				eval.Reason = "policy_exhausted"
			}
			return eval, choice, true
		}
		if eval.Primary == choice.Static {
			return routing.PolicyDecision{
				Primary: choice.Static, Allowed: []string{choice.Static},
				Reason: eval.Reason, Strategy: eval.Strategy,
				Skipped: eval.Skipped, Recovering: eval.Recovering, Trial: eval.Trial,
			}, choice, true
		}
		// A static override may only select a path the current evaluation
		// actually permits (e.g. an allowed fallback). Otherwise the policy
		// decision (including its fixed gates) is authoritative.
		if slices.Contains(eval.Allowed, choice.Static) {
			return routing.PolicyDecision{
				Primary: choice.Static, Allowed: []string{choice.Static},
				Reason: "policy_forced", Strategy: policyCandidateStrategy(eval, choice.Static),
				Skipped: eval.Skipped, Recovering: eval.Recovering, Trial: eval.Trial,
			}, choice, true
		}
		return eval, choice, true
	}
	caps := a.policyCapabilities(udp, choice)
	if a.nativeAction(target) == "proxy" {
		caps.DirectAllowed = false
	}
	useState := effectiveBool(a.switches(), automation.SwitchPassive)
	now := a.now()
	opts := routing.PolicyOptions{
		AllowFallback:         effectiveBool(a.switches(), automation.SwitchFallback),
		UseState:              useState,
		DirectRecoveryBlocked: !effectiveBool(a.switches(), automation.SwitchRestoreDirect),
	}
	var dec routing.PolicyDecision
	if ignoreOwnTrials {
		dec = a.policyMemo.evaluateFlowDetached(flowID, key.String(), *choice.Policy, caps, opts, now)
	} else {
		dec = a.policyMemo.evaluateFlow(flowID, key.String(), *choice.Policy, caps, opts, now, reserve && useState)
	}
	return dec, choice, true
}

func (a *AdaptiveSession) policyDecision(target string, process string, game int, udp bool) (routing.PolicyDecision, policyChoice, bool) {
	return a.policyDecisionReserve(target, process, game, udp, false)
}

func policyProxyDecision(dec routing.PolicyDecision, reason string) routing.PolicyDecision {
	dec.Primary = "proxy"
	dec.Allowed = []string{"proxy"}
	dec.Reason = reason
	dec.Strategy = routing.StrategyVPN
	dec.Recovering = false
	dec.Trial = false
	dec.Exhausted = false
	return dec
}

// finalizePolicyDecision applies quality/one-time transitions consistently for
// diagnostics (consume=false) and real flows (consume=true).
func (a *AdaptiveSession) finalizePolicyDecision(flowID uint64, target string, udp bool, dec routing.PolicyDecision, consume bool) routing.PolicyDecision {
	if dec.Primary != "direct" || !slices.Contains(dec.Allowed, "proxy") {
		return dec
	}
	if consume {
		if a.consumeAllowOnceFlow(flowID, target, udp) {
			return policyProxyDecision(dec, actionReasonAllow)
		}
	} else if a.hasAllowOnce(target, udp) || a.hasFlowAllowOnce(flowID, target, udp) {
		return policyProxyDecision(dec, actionReasonAllow)
	}
	if dec.Reason != d.ReasonPolicyForced && a.qualityPlanOverride(dec.Reason, target, udp) {
		return policyProxyDecision(dec, reasonQualityDegraded)
	}
	return dec
}

func (a *AdaptiveSession) policyObservation(key d.EndpointKey, tag string, ok bool) {
	if a == nil || a.policyMemo == nil || tag == "" {
		return
	}
	target := net.JoinHostPort(key.Host, strconv.Itoa(key.Port))
	_, choice, applies := a.policyDecisionReserve(target, "", 0, key.Transport == d.TransportUDP, false)
	if !applies || choice.Policy == nil || !effectiveBool(a.switches(), automation.SwitchSelectPath) {
		return
	}
	a.policyMemo.record(key.String(), tag, ok, a.now(), *choice.Policy, routing.PolicyOptions{
		DirectRecoveryBlocked: !effectiveBool(a.switches(), automation.SwitchRestoreDirect),
	})
}

func (a *AdaptiveSession) routeOutboundDirect(server string) bool {
	if a == nil {
		return false
	}
	if server != "" && a.owner != nil {
		return a.owner.outboundIsDirect(server)
	}
	return a.mainOutboundIsDirect()
}

func (a *AdaptiveSession) probePathAllowed(key d.EndpointKey, path d.Path) bool {
	if a == nil || (path != d.PathDirect && path != d.PathProxy) {
		return false
	}
	switch a.nativeAction(key.Host) {
	case "block":
		return false
	case "proxy":
		if path == d.PathDirect {
			return false
		}
	}
	route, meta, matched := a.matchExplicit(key.Host, "", 0)
	selectPath := effectiveBool(a.switches(), automation.SwitchSelectPath)
	policyMetaActive := matched && meta.Policy != nil && meta.Enabled && selectPath
	if matched && !policyMetaActive {
		if meta.Policy != nil && (meta.RulePath == "auto" || meta.RulePath == "tgws") && route.Path != "block" {
			if meta.RulePath == "auto" {
				// Policy is inactive (e.g. select_path=false): ignore its probe
				// preferences for this automatic rule and keep legacy paths.
				return true
			}
			// An adaptive TGWS rule deactivated live preserves the compiled legacy
			// tgws route (proxy), never widening probes to direct.
			if route.Path == "adaptive" {
				route.Path = "proxy"
			}
		}
		switch route.Path {
		case "adaptive":
			return true
		case "direct", "zapret":
			return path == d.PathDirect
		case "vpn", "proxy":
			return path == d.PathProxy && !a.routeOutboundDirect(route.Server)
		case "block":
			return false
		default:
			return false
		}
	}
	if !selectPath {
		// select_path=false: policy preferences are ignored for legacy probes.
		return true
	}
	target := net.JoinHostPort(key.Host, strconv.Itoa(key.Port))
	if matched || a.profilePolicy != nil {
		if !matched && effectiveString(a.switches(), automation.SwitchUnknownDestinations) != automation.UnknownAuto {
			return false
		}
		dec, _, ok := a.policyDecisionReserve(target, "", 0, key.Transport == d.TransportUDP, false)
		if !ok || len(dec.Allowed) == 0 {
			return false
		}
		return slices.Contains(dec.Allowed, string(path))
	}
	return true
}

func (a *AdaptiveSession) policyDiagnostics(target string, process string, game int, udp bool) (map[string]any, *routing.PolicyDecision, bool) {
	base, choice, ok := a.policyDecisionReserve(target, process, game, udp, false)
	if !ok {
		return nil, nil, false
	}
	dec := a.finalizePolicyDecision(0, target, udp, base, false)
	a.constrainPolicyDecision(target, &dec, true)
	view := choice.Policy.WithDefaults().View()
	view["source"] = choice.Source
	if choice.Service != "" {
		view["service"] = choice.Service
	}
	if choice.Rule != "" {
		view["rule_path"] = choice.Rule
	}
	skipped := make([]any, 0, len(dec.Skipped))
	for _, s := range dec.Skipped {
		skipped = append(skipped, map[string]any{"strategy": s.Strategy, "reason": s.Reason})
	}
	view["skipped"] = skipped
	view["primary"] = dec.Primary
	view["allowed"] = append([]string{}, dec.Allowed...)
	view["reason"] = dec.Reason
	view["exhausted"] = dec.Exhausted
	if dec.Strategy != "" {
		view["strategy"] = dec.Strategy
	} else {
		delete(view, "strategy")
	}
	state := map[string]any{}
	if key, err := a.key(target, udp); err == nil && a.policyMemo != nil {
		state = a.policyMemo.candidateSnapshot(key.String())
	}
	view["state"] = state
	return view, &dec, true
}

// The SOCKS relay gets only the target. A process supplied to explain
// describes a hypothetical match and is not evidence of process attribution.
func (a *AdaptiveSession) relayPolicyStatus(target, host string, udp bool) map[string]any {
	view := map[string]any{"process_available": false}
	choice, _, _, matched, ok := a.resolvePolicyChoice(host, "", 0)
	switch {
	case !a.armed.Load():
		view["reason"] = "relay_not_ready"
	case !effectiveBool(a.switches(), automation.SwitchSelectPath):
		view["reason"] = "select_path_disabled"
	case !ok || choice.Policy == nil:
		view["reason"] = "no_applicable_policy"
	case !matched && a.Mode != "all_captured":
		view["reason"] = "no_matching_target_rule"
	case !matched && effectiveString(a.switches(), automation.SwitchUnknownDestinations) != automation.UnknownAuto:
		view["reason"] = "unknown_destinations_not_auto"
	default:
		if decision, _, active := a.policyDiagnostics(target, "", 0, udp); active {
			view["decision"] = decision
		}
		switch {
		case !a.policy.ProxyAllowed:
			view["vpn_skip"] = "proxy_not_allowed"
		case a.mainOutboundIsDirect():
			view["vpn_skip"] = "main_outbound_direct"
		case udp && a.mainOutboundUDPDisabled():
			view["vpn_skip"] = "udp_disabled"
		}
	}
	return view
}
