package routing

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"time"
)

// Ordered profile policy strategies. A strategy is a declaration, not a promise
// that the mechanism is installed: the runtime adapter checks actual
// capabilities and skips unavailable steps with a reason.
const (
	StrategyDirect = "direct"
	StrategyZapret = "zapret"
	StrategyVPN    = "vpn"
	StrategyTGWS   = "tgws"
	strategyNode   = "node:"
)

// Bounds for editable profile policy values. They keep per-destination state
// and recovery bounded and reject accidental explosive configurations.
const (
	DefaultPolicyFailureThreshold  = 2
	DefaultPolicyCooldownSeconds   = 30
	DefaultPolicyRecoverySuccesses = 2
	MinPolicyFailureThreshold      = 1
	MaxPolicyFailureThreshold      = 8
	MinPolicyCooldownSeconds       = 5
	MaxPolicyCooldownSeconds       = 600
	MinPolicyRecoverySuccesses     = 1
	MaxPolicyRecoverySuccesses     = 8
	MaxPolicyStrategies            = 8
)

// ProfilePolicy is an optional typed policy on a routing profile (or an
// explicit auto/tgws rule exception). Absent policy preserves legacy behavior.
type ProfilePolicy struct {
	Strategies        []string `json:"strategies"`
	FailureThreshold  int      `json:"failure_threshold,omitempty"`
	CooldownSeconds   int      `json:"cooldown_seconds,omitempty"`
	Return            *bool    `json:"return,omitempty"`
	RecoverySuccesses int      `json:"recovery_successes,omitempty"`
	Exhaustion        string   `json:"exhaustion,omitempty"`

	failureThresholdSet  bool
	cooldownSecondsSet   bool
	recoverySuccessesSet bool
	exhaustionSet        bool
}

func decodeStrictPolicyValue(raw json.RawMessage, dst any) error {
	b := bytes.TrimSpace(raw)
	if len(b) == 0 || bytes.Equal(b, []byte("null")) {
		return fmt.Errorf("null value")
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	if err := dec.Decode(dst); err != nil {
		return err
	}
	if err := dec.Decode(new(json.RawMessage)); err != io.EOF {
		return fmt.Errorf("trailing data")
	}
	return nil
}

// UnmarshalJSON distinguishes omitted fields from explicit values, including
// zero and null, so validation can reject out-of-range explicit settings.
func (p *ProfilePolicy) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return fmt.Errorf("policy: требуется объект")
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	var raw map[string]json.RawMessage
	if err := dec.Decode(&raw); err != nil {
		return err
	}
	if err := dec.Decode(new(json.RawMessage)); err != io.EOF {
		return fmt.Errorf("policy: лишние данные")
	}
	var out ProfilePolicy
	for key, value := range raw {
		switch key {
		case "strategies":
			var list []string
			if err := decodeStrictPolicyValue(value, &list); err != nil {
				return fmt.Errorf("policy strategies: %v", err)
			}
			out.Strategies = list
		case "failure_threshold":
			var n int
			if err := decodeStrictPolicyValue(value, &n); err != nil {
				return fmt.Errorf("policy failure_threshold: %v", err)
			}
			out.FailureThreshold = n
			out.failureThresholdSet = true
		case "cooldown_seconds":
			var n int
			if err := decodeStrictPolicyValue(value, &n); err != nil {
				return fmt.Errorf("policy cooldown_seconds: %v", err)
			}
			out.CooldownSeconds = n
			out.cooldownSecondsSet = true
		case "return":
			var b bool
			if err := decodeStrictPolicyValue(value, &b); err != nil {
				return fmt.Errorf("policy return: %v", err)
			}
			out.Return = &b
		case "recovery_successes":
			var n int
			if err := decodeStrictPolicyValue(value, &n); err != nil {
				return fmt.Errorf("policy recovery_successes: %v", err)
			}
			out.RecoverySuccesses = n
			out.recoverySuccessesSet = true
		case "exhaustion":
			var s string
			if err := decodeStrictPolicyValue(value, &s); err != nil {
				return fmt.Errorf("policy exhaustion: %v", err)
			}
			out.Exhaustion = s
			out.exhaustionSet = true
		default:
			return fmt.Errorf("policy: неизвестный ключ %q", key)
		}
	}
	*p = out
	return nil
}

// Returns reports whether a failed earlier strategy may be retried after its
// cooldown. Returning is enabled unless explicitly disabled.
func (p ProfilePolicy) Returns() bool {
	return p.Return == nil || *p.Return
}

// WithDefaults returns a normalized copy with bounded defaults filled.
func (p ProfilePolicy) WithDefaults() ProfilePolicy {
	out := p
	out.Strategies = append([]string(nil), p.Strategies...)
	if out.FailureThreshold == 0 {
		out.FailureThreshold = DefaultPolicyFailureThreshold
	}
	if out.CooldownSeconds == 0 {
		out.CooldownSeconds = DefaultPolicyCooldownSeconds
	}
	if out.RecoverySuccesses == 0 {
		out.RecoverySuccesses = DefaultPolicyRecoverySuccesses
	}
	if out.Exhaustion == "" {
		out.Exhaustion = "block"
	}
	return out
}

// View returns the effective policy suitable for diagnostics.
func (p ProfilePolicy) View() map[string]any {
	eff := p.WithDefaults()
	return map[string]any{
		"strategies":         append([]string(nil), eff.Strategies...),
		"failure_threshold":  eff.FailureThreshold,
		"cooldown_seconds":   eff.CooldownSeconds,
		"return":             eff.Returns(),
		"recovery_successes": eff.RecoverySuccesses,
		"exhaustion":         eff.Exhaustion,
	}
}

// ValidateProfilePolicy rejects unsupported or ambiguous policies instead of
// silently mapping them to a direct route.
func ValidateProfilePolicy(p *ProfilePolicy) error {
	if p == nil {
		return nil
	}
	if len(p.Strategies) == 0 || len(p.Strategies) > MaxPolicyStrategies {
		return fmt.Errorf("policy strategies: требуется от 1 до %d шагов", MaxPolicyStrategies)
	}
	seen := map[string]bool{}
	for _, s := range p.Strategies {
		if s == "" || !strings.HasPrefix(s, strategyNode) && strings.TrimSpace(s) != s {
			return fmt.Errorf("policy strategies: пустой или некорректный шаг")
		}
		if !validPolicyStrategy(s) {
			return fmt.Errorf("policy strategies: неизвестный шаг %q", s)
		}
		if seen[s] {
			return fmt.Errorf("policy strategies: повтор шага %q", s)
		}
		seen[s] = true
	}
	if (p.failureThresholdSet || p.FailureThreshold != 0) && (p.FailureThreshold < MinPolicyFailureThreshold || p.FailureThreshold > MaxPolicyFailureThreshold) {
		return fmt.Errorf("policy failure_threshold вне %d..%d", MinPolicyFailureThreshold, MaxPolicyFailureThreshold)
	}
	if (p.cooldownSecondsSet || p.CooldownSeconds != 0) && (p.CooldownSeconds < MinPolicyCooldownSeconds || p.CooldownSeconds > MaxPolicyCooldownSeconds) {
		return fmt.Errorf("policy cooldown_seconds вне %d..%d", MinPolicyCooldownSeconds, MaxPolicyCooldownSeconds)
	}
	if (p.recoverySuccessesSet || p.RecoverySuccesses != 0) && (p.RecoverySuccesses < MinPolicyRecoverySuccesses || p.RecoverySuccesses > MaxPolicyRecoverySuccesses) {
		return fmt.Errorf("policy recovery_successes вне %d..%d", MinPolicyRecoverySuccesses, MaxPolicyRecoverySuccesses)
	}
	if p.exhaustionSet {
		switch p.Exhaustion {
		case "block", "last":
		default:
			return fmt.Errorf("policy exhaustion: требуется block или last")
		}
	} else {
		switch p.Exhaustion {
		case "", "block", "last":
		default:
			return fmt.Errorf("policy exhaustion: требуется block или last")
		}
	}
	return nil
}

func validPolicyStrategy(s string) bool {
	switch s {
	case StrategyDirect, StrategyZapret, StrategyVPN, StrategyTGWS:
		return true
	}
	if id, ok := strings.CutPrefix(s, strategyNode); ok {
		// Catalog node IDs are opaque user-supplied strings, not profile/catalog
		// slug IDs: uppercase and internal spaces are valid up to 256 bytes.
		return len(id) > 0 && len(id) <= 256 && strings.TrimSpace(id) != ""
	}
	return false
}

// PolicyCapabilities describes real, currently available mechanisms. Direct
// and Zapret share one physical transport: Zapret only changes how that direct
// transport is intercepted. TGWS is only eligible in its own module and client
// context. Exits maps authorized node IDs to already configured runtime tags.
type PolicyCapabilities struct {
	DirectAllowed        bool
	ProxyAllowed         bool
	ZapretAvailable      bool
	Exits                map[string]string
	AuthorizedNodes      map[string]bool
	NodeSelectionBlocked bool
	TGWSModule           bool
	TGWSClient           bool
	TGWSContext          bool
}

// PolicyOptions are automation gates applied before preferences.
type PolicyOptions struct {
	AllowFallback         bool
	UseState              bool
	DirectRecoveryBlocked bool
}

// PolicySkip explains why a declared step was not attempted.
type PolicySkip struct {
	Strategy string
	Reason   string
}

// PolicyCandidate is a resolved runtime attempt.
type PolicyCandidate struct {
	Strategy   string
	Tag        string
	Recovering bool
}

// PolicyDecision is the single deterministic result used by the relay and by
// diagnostics. Allowed never contains a route absent from the policy.
type PolicyDecision struct {
	Primary    string
	Allowed    []string
	Reason     string
	Strategy   string
	Candidates []PolicyCandidate
	Skipped    []PolicySkip
	Exhausted  bool
	Recovering bool
	Trial      bool
}

// PolicyCandidateState is bounded per-destination evidence for one runtime
// candidate tag.
type PolicyCandidateState struct {
	Failures    int
	Successes   int
	Down        bool
	DownUntil   time.Time
	TrialUntil  time.Time
	LastFailure time.Time
	LastSuccess time.Time
}

// PolicyDestinationState holds evidence only for one destination key (network,
// active policy, transport, host, port).
type PolicyDestinationState struct {
	Candidates map[string]PolicyCandidateState
	LastGood   string
	Updated    time.Time
}

// Clone returns an independent copy for lock-free evaluation/diagnostics.
func (s *PolicyDestinationState) Clone() *PolicyDestinationState {
	if s == nil {
		return nil
	}
	out := &PolicyDestinationState{LastGood: s.LastGood, Updated: s.Updated, Candidates: make(map[string]PolicyCandidateState, len(s.Candidates))}
	for k, v := range s.Candidates {
		out.Candidates[k] = v
	}
	return out
}

// CandidateSnapshot returns a stable view of one destination's evidence.
func (s *PolicyDestinationState) CandidateSnapshot() map[string]any {
	if s == nil {
		return map[string]any{}
	}
	out := make(map[string]any, len(s.Candidates))
	for tag, c := range s.Candidates {
		item := map[string]any{
			"failures": c.Failures, "successes": c.Successes, "down": c.Down,
		}
		if !c.DownUntil.IsZero() {
			item["down_until_ms"] = c.DownUntil.UnixMilli()
		}
		if !c.TrialUntil.IsZero() {
			item["trial_until_ms"] = c.TrialUntil.UnixMilli()
		}
		if !c.LastFailure.IsZero() {
			item["last_failure_ms"] = c.LastFailure.UnixMilli()
		}
		if !c.LastSuccess.IsZero() {
			item["last_success_ms"] = c.LastSuccess.UnixMilli()
		}
		out[tag] = item
	}
	return out
}

// PolicyTransition describes one state change for diagnostics/events.
type PolicyTransition struct {
	Tag        string
	Down       bool
	Recovered  bool
	Recovering bool
	Reason     string
}

// RecordFailure updates one candidate. Reaching the threshold puts only that
// candidate into bounded cooldown; it never affects another destination.
func (s *PolicyDestinationState) RecordFailure(tag string, now time.Time, p ProfilePolicy) PolicyTransition {
	eff := p.WithDefaults()
	if s.Candidates == nil {
		s.Candidates = map[string]PolicyCandidateState{}
	}
	c := s.Candidates[tag]
	window := time.Duration(eff.CooldownSeconds) * time.Second
	// Consecutive failures are reset only by a successful observation (or an
	// explicit state reset), not by elapsed time without success.
	c.Failures++
	c.Successes = 0
	c.TrialUntil = time.Time{}
	c.LastFailure = now
	tr := PolicyTransition{Tag: tag}
	if c.Down || c.Failures >= eff.FailureThreshold {
		c.Down = true
		c.DownUntil = now.Add(window)
		tr.Down = true
		tr.Reason = "policy_candidate_failed"
	} else {
		tr.Reason = "policy_candidate_suspect"
	}
	s.Candidates[tag] = c
	s.Updated = now
	return tr
}

// RecordSuccess updates recovery only from authorized evidence. With return
// enabled a down candidate is restored after the configured number of
// successful observations; existing flows are never moved.
func (s *PolicyDestinationState) RecordSuccess(tag string, now time.Time, p ProfilePolicy) PolicyTransition {
	return s.RecordSuccessWithOptions(tag, now, p, PolicyOptions{})
}

// RecordSuccessWithOptions gates recovery state transitions by the same
// authorization as candidate selection: cooldown/late evidence and disabled
// direct restoration cannot restore a failed path.
func (s *PolicyDestinationState) RecordSuccessWithOptions(tag string, now time.Time, p ProfilePolicy, opts PolicyOptions) PolicyTransition {
	eff := p.WithDefaults()
	if s.Candidates == nil {
		s.Candidates = map[string]PolicyCandidateState{}
	}
	c := s.Candidates[tag]
	tr := PolicyTransition{Tag: tag}
	if c.Down {
		if !eff.Returns() {
			s.Candidates[tag] = c
			s.Updated = now
			tr.Reason = "policy_return_disabled"
			return tr
		}
		if tag == "direct" && opts.DirectRecoveryBlocked {
			s.Candidates[tag] = c
			s.Updated = now
			tr.Reason = "restore_direct_disabled"
			return tr
		}
		if now.Before(c.DownUntil) {
			s.Candidates[tag] = c
			s.Updated = now
			tr.Reason = "policy_recovery_cooldown"
			return tr
		}
		c.LastSuccess = now
		c.LastFailure = time.Time{}
		c.Successes++
		if c.Successes >= eff.RecoverySuccesses {
			c.Down = false
			c.DownUntil = time.Time{}
			c.TrialUntil = time.Time{}
			c.Failures = 0
			c.Successes = 0
			tr.Recovered = true
			tr.Reason = "policy_recovered"
		} else {
			// Keep the outstanding trial bound until confirmation reaches the
			// threshold or the bounded timeout expires; ordinary new flows stay
			// on the healthy fallback meanwhile.
			tr.Recovering = true
			tr.Reason = "policy_recovering"
		}
	} else {
		c.LastSuccess = now
		c.LastFailure = time.Time{}
		c.Failures = 0
		c.Successes = 0
		c.TrialUntil = time.Time{}
		tr.Reason = "policy_success"
	}
	s.Candidates[tag] = c
	if !c.Down {
		s.LastGood = tag
	}
	s.Updated = now
	return tr
}

// EvaluatePolicy is a pure ordered evaluator. It resolves real capabilities,
// skips unsupported or forbidden steps with reasons, applies per-destination
// failover/recovery evidence, and never adds a route outside the policy.
func EvaluatePolicy(policy ProfilePolicy, caps PolicyCapabilities, opts PolicyOptions, state *PolicyDestinationState, now time.Time) PolicyDecision {
	eff := policy.WithDefaults()
	dec := PolicyDecision{}
	if !opts.UseState {
		state = nil
	}
	strategies := eff.Strategies
	seen := map[string]bool{}
	hardBlocked := map[string]bool{}
	type resolved struct {
		strategy string
		tag      string
	}
	var configured []resolved
	var available []PolicyCandidate
	for i, strategy := range strategies {
		if !opts.AllowFallback && i > 0 {
			// fallback=false forbids promotion of every lower-priority step,
			// including after cooldown, capability skips or exhaustion=last.
			dec.Skipped = append(dec.Skipped, PolicySkip{Strategy: strategy, Reason: "fallback_disabled"})
			continue
		}
		tag, skip, kind := resolvePolicyStrategy(strategy, caps)
		if skip != "" {
			dec.Skipped = append(dec.Skipped, PolicySkip{Strategy: strategy, Reason: skip})
			continue
		}
		if seen[tag] {
			reason := "duplicate_candidate"
			if kind == "direct" {
				reason = "same_transport_interceptor"
			}
			dec.Skipped = append(dec.Skipped, PolicySkip{Strategy: strategy, Reason: reason})
			continue
		}
		seen[tag] = true
		configured = append(configured, resolved{strategy: strategy, tag: tag})
		recovering := false
		if state != nil {
			c := state.Candidates[tag]
			if c.Down {
				if !eff.Returns() {
					hardBlocked[tag] = true
					dec.Skipped = append(dec.Skipped, PolicySkip{Strategy: strategy, Reason: "return_disabled"})
					continue
				}
				if tag == "direct" && opts.DirectRecoveryBlocked {
					hardBlocked[tag] = true
					dec.Skipped = append(dec.Skipped, PolicySkip{Strategy: strategy, Reason: "restore_direct_disabled"})
					continue
				}
				if c.TrialUntil.After(now) {
					hardBlocked[tag] = true
					dec.Skipped = append(dec.Skipped, PolicySkip{Strategy: strategy, Reason: "recovery_trial_active"})
					continue
				}
				if now.Before(c.DownUntil) {
					dec.Skipped = append(dec.Skipped, PolicySkip{Strategy: strategy, Reason: "cooldown"})
					continue
				}
				recovering = true
			}
		}
		available = append(available, PolicyCandidate{Strategy: strategy, Tag: tag, Recovering: recovering})
	}
	if len(available) == 0 {
		dec.Exhausted = true
		if eff.Exhaustion == "last" && len(configured) > 0 {
			last := configured[len(configured)-1]
			if !hardBlocked[last.tag] {
				dec.Primary = last.tag
				dec.Strategy = last.strategy
				dec.Allowed = []string{last.tag}
				dec.Reason = "policy_exhausted_last"
				dec.Candidates = []PolicyCandidate{{Strategy: last.strategy, Tag: last.tag, Recovering: true}}
				dec.Recovering = true
				dec.Trial = true
				return dec
			}
		}
		dec.Reason = "policy_exhausted"
		return dec
	}
	first := available[0]
	dec.Primary = first.Tag
	dec.Strategy = first.Strategy
	dec.Candidates = append([]PolicyCandidate(nil), available...)
	dec.Recovering = first.Recovering
	dec.Trial = first.Recovering
	switch {
	case first.Recovering:
		dec.Reason = "policy_recovering"
	case first.Strategy == eff.Strategies[0]:
		dec.Reason = "policy_primary"
	default:
		dec.Reason = "policy_failover"
	}
	if opts.AllowFallback {
		for _, c := range available {
			dec.Allowed = append(dec.Allowed, c.Tag)
		}
	} else {
		dec.Allowed = []string{first.Tag}
	}
	return dec
}

// resolvePolicyStrategy maps one declaration to a runtime tag. Empty skip means
// the step is currently available.
func resolvePolicyStrategy(strategy string, caps PolicyCapabilities) (tag, skip, kind string) {
	switch strategy {
	case StrategyDirect:
		if !caps.DirectAllowed {
			return "", "direct_forbidden", "direct"
		}
		return "direct", "", "direct"
	case StrategyZapret:
		if !caps.DirectAllowed {
			return "", "direct_forbidden", "direct"
		}
		if !caps.ZapretAvailable {
			return "", "module_unavailable", "direct"
		}
		// Zapret modifies the same direct transport; it is never a second
		// independent transport alongside direct.
		return "direct", "", "direct"
	case StrategyVPN:
		if !caps.ProxyAllowed {
			return "", "vpn_forbidden", "vpn"
		}
		return "proxy", "", "vpn"
	case StrategyTGWS:
		if !caps.TGWSContext {
			return "", "tgws_unsupported_context", "tgws"
		}
		if !caps.TGWSModule {
			return "", "tgws_module_unavailable", "tgws"
		}
		if !caps.TGWSClient {
			return "", "tgws_client_scoped", "tgws"
		}
		return "tgws", "", "tgws"
	default:
		if id, ok := strings.CutPrefix(strategy, strategyNode); ok {
			if caps.NodeSelectionBlocked {
				return "", "node_selection_disabled", "node"
			}
			if tag, ok := caps.Exits[id]; ok && tag != "" {
				return tag, "", "node"
			}
			if !caps.AuthorizedNodes[id] {
				return "", "node_unauthorized", "node"
			}
			return "", "node_unavailable", "node"
		}
	}
	return "", "unsupported_strategy", ""
}

// StaticPolicyPath resolves a policy for configurations without an adaptive
// relay. Unavailable declared steps are skipped; if no permitted step remains
// the result is block, never an unlisted direct route.
func StaticPolicyPath(policy ProfilePolicy, zapret, full bool) string {
	return StaticPolicyPathWithFallback(policy, zapret, full, true)
}

// StaticPolicyPathWithFallback resolves a static profile path with the
// automation fallback gate applied before availability/exhaustion handling.
func StaticPolicyPathWithFallback(policy ProfilePolicy, zapret, full, allowFallback bool) string {
	eff := policy.WithDefaults()
	strategies := eff.Strategies
	if !allowFallback && len(strategies) > 1 {
		strategies = strategies[:1]
	}
	for _, strategy := range strategies {
		switch strategy {
		case StrategyDirect:
			if !full {
				return "direct"
			}
		case StrategyZapret:
			if !full && zapret {
				return "direct"
			}
		case StrategyVPN:
			return "proxy"
		case StrategyTGWS:
			// TGWS is an application-specific client module, not a captured
			// static engine outbound. Without an adaptive relay it is skipped.
			continue
		default:
			if strings.HasPrefix(strategy, strategyNode) {
				// Named alternate exits are configured by the adaptive relay;
				// static compilation must not substitute the main provider.
				continue
			}
		}
	}
	return "block"
}

// SelectionPolicy returns the inherited policy for an automatic rule, or a
// rule-level exception policy. Explicit fixed paths remain stronger and are
// not replaced by the profile policy.
func (s Selection) RulePolicy(r ProfileRule) (*ProfilePolicy, string) {
	switch r.Path {
	case "auto":
		if r.Policy != nil {
			return r.Policy, "rule"
		}
		return s.Policy, "profile"
	case "tgws":
		if r.Policy != nil {
			return r.Policy, "rule"
		}
	}
	return nil, ""
}

// PolicyView returns the active profile policy, including rule exceptions, for
// diagnostics. Nil means no policy is configured.
func (s Selection) PolicyView() map[string]any {
	if s.Policy == nil {
		exceptions := []any{}
		for _, r := range s.Rules {
			if r.Policy != nil {
				exceptions = append(exceptions, map[string]any{
					"service": r.Service, "process": r.Process, "game_port": r.GamePort,
					"domains": append([]string(nil), r.Domains...), "path": r.Path,
					"policy": r.Policy.View(),
				})
			}
		}
		if len(exceptions) == 0 {
			return nil
		}
		return map[string]any{"source": "rule", "exceptions": exceptions}
	}
	view := s.Policy.View()
	view["source"] = "profile"
	exceptions := []any{}
	for _, r := range s.Rules {
		if r.Policy != nil {
			exceptions = append(exceptions, map[string]any{
				"service": r.Service, "process": r.Process, "game_port": r.GamePort,
				"domains": append([]string(nil), r.Domains...), "path": r.Path,
				"policy": r.Policy.View(),
			})
		}
	}
	if len(exceptions) > 0 {
		view["exceptions"] = exceptions
	}
	return view
}
