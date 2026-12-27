package daemon

import (
	"net"
	"net/netip"
	"slices"
	"strings"

	"github.com/Blazeeers/bypass-manager/internal/domain/config"
	"github.com/Blazeeers/bypass-manager/internal/domain/routing"
)

func directOnlyOutboundMap(out map[string]any) bool {
	if len(out) == 0 {
		return false
	}
	if protocol, _ := out["protocol"].(string); strings.EqualFold(strings.TrimSpace(protocol), "freedom") {
		return true
	}
	if kind, _ := out["type"].(string); strings.EqualFold(strings.TrimSpace(kind), "direct") {
		return true
	}
	return false
}

// SetMainOutboundDirect marks the main proxy-tagged outbound as physically
// direct-only so VPN strategies are not advertised or dialed as real VPN.
func (a *AdaptiveSession) SetMainOutboundDirect(direct bool) {
	if a == nil {
		return
	}
	a.mainDirectOnly.Store(direct)
	if a.owner != nil {
		a.mainOwner.Store(a.owner.publishMainOutboundDirect(direct))
	}
}

func (s *Server) publishMainOutboundDirect(direct bool) uint64 {
	if s == nil {
		return 0
	}
	s.mainOutboundMu.Lock()
	s.mainOutboundSeq++
	token := s.mainOutboundSeq
	s.mainOutboundDirect.Store(direct)
	s.mainOutboundServers = nil
	s.mainOutboundNative = nil
	s.mainOutboundOwner = token
	s.mainOutboundMu.Unlock()
	return token
}

func (s *Server) clearMainOutboundDirect(token uint64) {
	if s == nil || token == 0 {
		return
	}
	s.mainOutboundMu.Lock()
	if s.mainOutboundOwner == token {
		s.mainOutboundDirect.Store(false)
		s.mainOutboundServers = nil
		s.mainOutboundNative = nil
		s.mainOutboundOwner = 0
	}
	s.mainOutboundMu.Unlock()
}

func (s *Server) publishExecutorMainOutbound(direct bool) {
	s.publishExecutorOutboundCapabilities(direct, nil)
}

func cloneNativePolicyRules(rules []NativePolicyRule) []NativePolicyRule {
	if rules == nil {
		return nil
	}
	out := make([]NativePolicyRule, len(rules))
	for i, rule := range rules {
		out[i] = rule
		out[i].ExactDomains = append([]string(nil), rule.ExactDomains...)
		out[i].SuffixDomains = append([]string(nil), rule.SuffixDomains...)
		out[i].Prefixes = append([]netip.Prefix(nil), rule.Prefixes...)
	}
	return out
}

func (s *Server) publishExecutorOutboundCapabilities(direct bool, servers map[string]bool) {
	s.publishExecutorOutboundCapabilitiesWithNative(direct, servers, nil)
}

func (s *Server) publishExecutorOutboundCapabilitiesWithNative(direct bool, servers map[string]bool, native []NativePolicyRule) {
	if s == nil {
		return
	}
	var copied map[string]bool
	if servers != nil {
		copied = make(map[string]bool, len(servers))
		for name, value := range servers {
			copied[name] = value
		}
	}
	s.mainOutboundMu.Lock()
	s.mainOutboundSeq++
	token := s.mainOutboundSeq
	s.mainOutboundDirect.Store(direct)
	s.mainOutboundServers = copied
	s.mainOutboundNative = cloneNativePolicyRules(native)
	s.mainOutboundOwner = token
	s.executorMainOwner = token
	s.mainOutboundMu.Unlock()
}

// nativePolicyRulesSnapshot returns the applied native policy restrictions for
// the running session without disk I/O. A live adaptive session owns the same
// rules installed into the engine; static executors publish them via
// ExecutorStatus.
func (s *Server) nativePolicyRulesSnapshot() []NativePolicyRule {
	if s == nil {
		return nil
	}
	if a := s.liveReach.Load(); a != nil {
		return cloneNativePolicyRules(a.nativeRulesSnapshot())
	}
	s.mainOutboundMu.Lock()
	defer s.mainOutboundMu.Unlock()
	return cloneNativePolicyRules(s.mainOutboundNative)
}

func (s *Server) clearExecutorMainOutbound() {
	if s == nil {
		return
	}
	s.mainOutboundMu.Lock()
	token := s.executorMainOwner
	s.executorMainOwner = 0
	if token == 0 || s.mainOutboundOwner == token {
		s.mainOutboundDirect.Store(false)
		s.mainOutboundServers = nil
		s.mainOutboundNative = nil
		s.mainOutboundOwner = 0
	}
	s.mainOutboundMu.Unlock()
}

func (s *Server) mainOutboundIsDirect() bool {
	if s == nil {
		return false
	}
	if ex := s.currentExecutor(); ex != nil {
		st := ex.Status()
		if st.MainOutboundKnown {
			return st.Running && st.MainOutboundDirect
		}
	}
	s.mainOutboundMu.Lock()
	defer s.mainOutboundMu.Unlock()
	return s.mainOutboundDirect.Load()
}

func (s *Server) outboundIsDirect(server string) bool {
	if s == nil {
		return false
	}
	server = strings.TrimSpace(server)
	if ex := s.currentExecutor(); ex != nil {
		st := ex.Status()
		if st.MainOutboundKnown {
			if server == "" {
				return st.Running && st.MainOutboundDirect
			}
			if direct, ok := st.OutboundDirect[server]; ok {
				return st.Running && direct
			}
			return st.Running && st.MainOutboundDirect
		}
	}
	s.mainOutboundMu.Lock()
	defer s.mainOutboundMu.Unlock()
	if server != "" {
		if direct, ok := s.mainOutboundServers[server]; ok {
			return direct
		}
	}
	return s.mainOutboundDirect.Load()
}

func (a *AdaptiveSession) mainOutboundIsDirect() bool {
	return a != nil && a.mainDirectOnly.Load()
}

// NativePolicyRule is the ordered, effective node-policy restriction passed to
// adaptive decisioning. Only the actual destination match and action are kept.
type NativePolicyRule struct {
	Action        string
	ExactDomains  []string
	SuffixDomains []string
	Prefixes      []netip.Prefix
}

// SetNativePolicyRules installs node-policy restrictions used to intersect
// adaptive candidates before any dial or probe. Rules remain in native
// priority order.
func (a *AdaptiveSession) SetNativePolicyRules(rules []NativePolicyRule) {
	if a == nil {
		return
	}
	cloned := make([]NativePolicyRule, len(rules))
	copy(cloned, rules)
	a.nativeMu.Lock()
	a.nativeRules = cloned
	a.nativeActive.Store(len(cloned) > 0)
	a.nativeMu.Unlock()
}

func nativeTargetHost(target string) string {
	host := target
	if h, _, err := net.SplitHostPort(target); err == nil {
		host = h
	}
	host = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
	host = strings.TrimPrefix(strings.TrimSuffix(host, "]"), "[")
	return host
}

func (a *AdaptiveSession) nativeRulesSnapshot() []NativePolicyRule {
	if a == nil {
		return nil
	}
	a.nativeMu.RLock()
	defer a.nativeMu.RUnlock()
	return append([]NativePolicyRule(nil), a.nativeRules...)
}

func nativeRulesAction(rules []NativePolicyRule, target string) string {
	if len(rules) == 0 {
		return ""
	}
	host := nativeTargetHost(target)
	addr, addrErr := netip.ParseAddr(host)
	isIP := addrErr == nil
	if isIP {
		addr = addr.Unmap()
	}
	for _, rule := range rules {
		matched := false
		if isIP {
			for _, prefix := range rule.Prefixes {
				if prefix.Contains(addr) {
					matched = true
					break
				}
			}
		} else {
			for _, exact := range rule.ExactDomains {
				if host == strings.ToLower(strings.TrimSuffix(exact, ".")) {
					matched = true
					break
				}
			}
			if !matched {
				for _, suffix := range rule.SuffixDomains {
					d := strings.ToLower(strings.TrimPrefix(strings.TrimSuffix(suffix, "."), "."))
					if d != "" && (host == d || strings.HasSuffix(host, "."+d)) {
						matched = true
						break
					}
				}
			}
		}
		if matched {
			return rule.Action
		}
	}
	return ""
}

func (a *AdaptiveSession) nativeAction(target string) string {
	if a == nil || !a.nativeActive.Load() {
		return ""
	}
	return nativeRulesAction(a.nativeRulesSnapshot(), target)
}

// isMainServer reports whether server names the engine's main outbound alias.
func (a *AdaptiveSession) isMainServer(server string) bool {
	if server == "" {
		return true
	}
	if a == nil || a.nr == nil {
		return false
	}
	if server == a.nr.engine {
		return true
	}
	if m, ok := a.nodeMetaSnapshot(a.nr.engine); ok {
		if alias, cut := strings.CutPrefix(m.endpoint, "external:"); cut && alias == server {
			return true
		}
	}
	return false
}

// fixedProxyServerTag resolves the private relay upstream that actually maps
// to a named fixed proxy server. The generic "proxy" tag is only the main
// engine outbound; a named alternate must be bound to its configured exit tag
// or rejected instead of being inferred from the logical proxy path.
func (a *AdaptiveSession) fixedProxyServerTag(server string) (string, bool) {
	if a.isMainServer(server) {
		return "proxy", true
	}
	if a == nil {
		return "", false
	}
	for _, x := range a.altSnapshot().candidates {
		if x.Tag == "" || x.Tag == "proxy" {
			// The generic proxy tag is the main engine outbound, never a
			// named alternate binding.
			continue
		}
		if x.ID == server || x.Alias == server {
			return x.Tag, true
		}
	}
	return "", false
}

// fixedProxyRestriction reports whether the target is governed by an explicit
// fixed profile/legacy/raw proxy route. Native direct exceptions must not
// weaken such an explicit VPN requirement.
func (a *AdaptiveSession) fixedProxyRoute(target string) (config.ProfileRoute, bool) {
	if a == nil {
		return config.ProfileRoute{}, false
	}
	route, _, matched := a.matchExplicit(nativeTargetHost(target), "", 0)
	if !matched || route.Process != "" || route.GamePort != 0 {
		return config.ProfileRoute{}, false
	}
	if route.Path != "proxy" || route.Auto || route.Policy {
		return config.ProfileRoute{}, false
	}
	return route, true
}

func (a *AdaptiveSession) fixedProxyRestriction(target string) bool {
	_, ok := a.fixedProxyRoute(target)
	return ok
}

// applyNativeConstraint intersects a planned candidate set with the effective
// node policy. A mandatory proxy removes direct candidates and blocks when
// none remain; a native block terminates the decision.
func (a *AdaptiveSession) applyNativeConstraint(target, primary string, allowed []string, reason string, policyOwned bool) (string, []string, string) {
	if primary == "" {
		return "", allowed, reason
	}
	switch a.nativeAction(target) {
	case "block":
		return "", nil, "blocked"
	case "direct":
		if !policyOwned {
			if a.fixedProxyRestriction(target) && primary != "direct" && primary != "" {
				return primary, allowed, reason
			}
			if primary != "direct" {
				reason = "policy_forced"
			}
			return "direct", []string{"direct"}, reason
		}
		return primary, allowed, reason
	case "proxy":
		filtered := make([]string, 0, len(allowed))
		for _, tag := range allowed {
			if tag == "direct" {
				continue
			}
			if tag == "proxy" && a.mainOutboundIsDirect() {
				// A physically direct main cannot satisfy a native mandatory
				// proxy requirement; do not dial it under the proxy label.
				continue
			}
			filtered = append(filtered, tag)
		}
		if len(filtered) == 0 {
			if policyOwned {
				return "", nil, "policy_exhausted"
			}
			return "", nil, "blocked"
		}
		if primary == "direct" || primary == "" {
			primary = filtered[0]
			if policyOwned {
				reason = "policy_failover"
			} else if reason == "" || reason == "policy_primary" || reason == "confirmed_goodput" {
				reason = "policy_forced"
			}
		} else if !slices.Contains(filtered, primary) {
			primary = filtered[0]
			if policyOwned {
				reason = "policy_failover"
			}
		}
		return primary, filtered, reason
	default:
		return primary, allowed, reason
	}
}

// constrainPolicyDecision applies native restrictions to a finalized policy
// decision and updates its diagnostic fields consistently with planning.
func (a *AdaptiveSession) constrainPolicyDecision(target string, dec *routing.PolicyDecision, policyOwned bool) {
	if dec == nil {
		return
	}
	oldPrimary := dec.Primary
	primary, allowed, reason := a.applyNativeConstraint(target, dec.Primary, dec.Allowed, dec.Reason, policyOwned)
	dec.Primary = primary
	dec.Allowed = allowed
	dec.Reason = reason
	if primary == "" {
		dec.Strategy = ""
		dec.Recovering = false
		dec.Trial = false
		dec.Exhausted = (policyOwned && reason == "policy_exhausted") || reason == "blocked"
		return
	}
	if primary != oldPrimary {
		dec.Exhausted = false
		dec.Recovering = false
		dec.Trial = false
		strategy := policyCandidateStrategy(*dec, primary)
		switch {
		case strategy != "":
			dec.Strategy = strategy
		case primary == "direct" || primary == "zapret":
			dec.Strategy = routing.StrategyDirect
		case primary == "proxy":
			dec.Strategy = routing.StrategyVPN
		}
	}
	if len(dec.Allowed) == 1 && dec.Allowed[0] == "proxy" && dec.Strategy == routing.StrategyDirect {
		dec.Strategy = routing.StrategyVPN
	}
}
