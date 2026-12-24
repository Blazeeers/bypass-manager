package routing

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/netip"
	"sort"
	"strings"

	"github.com/Blazeeers/bypass-manager/internal/domain/config"
	"github.com/Blazeeers/bypass-manager/internal/domain/servicecatalog"
)

type ProfileRule struct {
	Process  string         `json:"process,omitempty"`
	Service  string         `json:"service,omitempty"`
	Domains  []string       `json:"domains,omitempty"`
	Path     string         `json:"path"`
	Server   string         `json:"server,omitempty"`
	GamePort int            `json:"game_port,omitempty"`
	Policy   *ProfilePolicy `json:"policy,omitempty"`
}
type RouteProfile struct {
	Name   string         `json:"name,omitempty"`
	Rules  []ProfileRule  `json:"rules"`
	Policy *ProfilePolicy `json:"policy,omitempty"`
}
type Selection struct {
	ID     string
	Rules  []ProfileRule
	Policy *ProfilePolicy
}

func decodeField(data map[string]any, key string, dst any) error {
	value, ok := data[key]
	if !ok {
		return nil
	}
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	if len(raw) > 256*1024 || string(raw) == "null" {
		return fmt.Errorf("invalid %s", key)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	return dec.Decode(dst)
}
func validTarget(domain string) bool {
	if _, err := netip.ParsePrefix(domain); err == nil {
		return true
	}
	if _, err := netip.ParseAddr(domain); err == nil {
		return true
	}
	if !asciiName(domain) || len(domain) > 253 || !strings.Contains(domain, ".") {
		return false
	}
	for _, part := range strings.Split(domain, ".") {
		if len(part) == 0 || len(part) > 63 || part[0] == '-' || part[len(part)-1] == '-' {
			return false
		}
	}
	return true
}
func validID(s string) bool { return len(s) <= 64 && asciiName(s) }

// effectiveTunFull mirrors routing.Settings capture-mode semantics without
// calling SettingsFrom (which itself resolves profiles).
func effectiveTunFull(data map[string]any) bool {
	capture := ""
	if v, ok := data["capture_mode"].(string); ok && validCaptureMode(v) {
		capture = v
	}
	if capture != "" {
		return capture == CaptureTunFull
	}
	v, _ := data["tun_enabled"].(bool)
	return v
}

func rejectNullProfilePolicies(data map[string]any) error {
	profiles, ok := data["routing_profiles"].(map[string]any)
	if !ok {
		return nil
	}
	validateContainer := func(label string, obj map[string]any) error {
		for key, value := range obj {
			if !strings.EqualFold(key, "policy") {
				continue
			}
			if key != "policy" {
				return fmt.Errorf("%s: неканонический ключ policy %q", label, key)
			}
			if value == nil {
				return fmt.Errorf("%s: policy: требуется объект", label)
			}
		}
		return nil
	}
	for id, raw := range profiles {
		profile, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		if err := validateContainer(fmt.Sprintf("profile %q", id), profile); err != nil {
			return err
		}
		for key, rawRules := range profile {
			if !strings.EqualFold(key, "rules") {
				continue
			}
			var ruleList []map[string]any
			switch rules := rawRules.(type) {
			case []any:
				for _, rawRule := range rules {
					if rule, ok := rawRule.(map[string]any); ok {
						ruleList = append(ruleList, rule)
					}
				}
			case []map[string]any:
				ruleList = rules
			}
			for i, rule := range ruleList {
				if err := validateContainer(fmt.Sprintf("profile %q rule %d", id, i), rule); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// ResolveProfiles validates the whole candidate, including inactive profiles,
// before settings.patch commits a catalog or selection change.
func ResolveProfiles(data map[string]any) (Selection, error) {
	var empty Selection
	rc, _ := NormaliseReachability(data["reachability"])
	adaptive := data["reachability"] != nil && rc.Mode != "" && rc.Mode != "off"
	var active string
	catalog := map[string][]string{}
	profiles := map[string]RouteProfile{}
	if err := decodeField(data, "routing_catalog", &catalog); err != nil {
		return empty, err
	}
	if err := rejectNullProfilePolicies(data); err != nil {
		return empty, err
	}
	if err := decodeField(data, "routing_profiles", &profiles); err != nil {
		return empty, err
	}
	if err := decodeField(data, "routing_active", &active); err != nil {
		return empty, err
	}
	if len(profiles) > 64 || len(catalog) > 256 {
		return empty, fmt.Errorf("routing limits exceeded")
	}
	effectiveCatalog, err := servicecatalog.Compile(data["service_catalog"])
	if err != nil {
		return empty, err
	}
	for id, domains := range catalog {
		if len(ServiceDomains(id)) > 0 || effectiveCatalog.HasGroup(id) {
			return empty, fmt.Errorf("reserved service %q", id)
		}
		if !validID(id) || len(domains) == 0 || len(domains) > 256 {
			return empty, fmt.Errorf("invalid catalog service %q", id)
		}
		for _, domain := range domains {
			if !validTarget(domain) {
				return empty, fmt.Errorf("invalid target %q", domain)
			}
		}
	}
	for id, profile := range profiles {
		if !validID(id) || len(profile.Name) > 128 || len(profile.Rules) > 256 {
			return empty, fmt.Errorf("invalid profile %q", id)
		}
		if err := ValidateProfilePolicy(profile.Policy); err != nil {
			return empty, fmt.Errorf("profile %q: %w", id, err)
		}
		used := map[string]bool{}
		ports := map[int]bool{DefaultXrayStatsPort: true, DefaultDRouteSocksPort: true, DefaultTgwsPort: true}
		for _, key := range []string{"xray_stats_port", "droute_socks_port", "tgws_port", "xray_port"} {
			if n, ok := toInt(data[key]); ok {
				ports[n] = true
			}
		}
		for i := range profile.Rules {
			r := &profile.Rules[i]
			if r.Service != "" {
				if !validID(r.Service) {
					return empty, fmt.Errorf("invalid service")
				}
				targets, ok := catalog[r.Service]
				if !ok {
					targets = effectiveCatalog.Targets(r.Service)
				}
				if len(targets) == 0 {
					targets = ServiceDomains(r.Service)
				}
				if len(targets) == 0 {
					return empty, fmt.Errorf("unknown service %q", r.Service)
				}
				r.Domains = append(r.Domains, targets...)
			}
			if r.Process != "" {
				if len(r.Process) > 128 || strings.TrimSpace(r.Process) != r.Process || strings.ContainsAny(r.Process, "/\\:*?<>|\x00\r\n") || used["process:"+strings.ToLower(r.Process)] {
					return empty, fmt.Errorf("invalid or duplicate process name")
				}
				used["process:"+strings.ToLower(r.Process)] = true
			}
			if len(r.Domains) == 0 && r.GamePort == 0 && r.Process == "" {
				return empty, fmt.Errorf("empty rule")
			}
			if r.GamePort != 0 {
				if r.GamePort < 1024 || r.GamePort > 65535 || ports[r.GamePort] || len(ports) > 40 {
					return empty, fmt.Errorf("invalid or duplicate game port")
				}
				ports[r.GamePort] = true
			}
			switch r.Path {
			case "direct", "vpn", "block":
			case "auto", "zapret":
				hasDomain := false
				for _, domain := range r.Domains {
					if _, err := netip.ParseAddr(domain); err != nil && !strings.Contains(domain, "/") {
						hasDomain = true
					}
				}
				if !hasDomain && !(adaptive && r.Path == "auto" && (r.Process != "" || r.GamePort != 0)) {
					return empty, fmt.Errorf("automatic path requires targets")
				}
			case "tgws":
				g, ok := effectiveCatalog.Group(r.Service)
				if !ok || !g.UsesMechanism("tgws") || r.Process != "" || r.GamePort != 0 || len(r.Domains) != len(effectiveCatalog.Targets(g.ID)) {
					return empty, fmt.Errorf("TGWS requires a tgws group")
				}
			default:
				return empty, fmt.Errorf("unknown route path")
			}
			if r.Policy != nil {
				if err := ValidateProfilePolicy(r.Policy); err != nil {
					return empty, fmt.Errorf("profile %q rule: %w", id, err)
				}
				if r.Path != "auto" && r.Path != "tgws" {
					return empty, fmt.Errorf("profile %q: rule policy requires auto or tgws path", id)
				}
			}
			if r.Server != "" && (r.Path != "vpn" || strings.TrimSpace(r.Server) != r.Server || len(r.Server) > 128 || strings.ContainsAny(r.Server, "\r\n\x00")) {
				return empty, fmt.Errorf("invalid VPN server")
			}
			if id == active && effectiveTunFull(data) && (r.Path == "direct" || r.Path == "zapret") {
				return empty, fmt.Errorf("direct routing conflicts with full TUN")
			}
			for _, target := range r.Domains {
				if !validTarget(target) || used[target] || len(used) >= 2048 {
					return empty, fmt.Errorf("invalid or repeated target %q", target)
				}
				used[target] = true
			}
		}
	}
	if active == "" {
		return empty, nil
	}
	selected, ok := profiles[active]
	if !ok {
		return empty, fmt.Errorf("unknown routing profile %q", active)
	}
	return Selection{ID: active, Rules: selected.Rules, Policy: selected.Policy}, nil
}

func (s Selection) AuditTargets(dynamic ...bool) []string {
	var out []string
	for _, r := range s.Rules {
		if len(dynamic) > 0 && dynamic[0] && r.Path == "auto" {
			continue
		}
		if r.Path == "auto" || r.Path == "zapret" {
			for _, target := range r.Domains {
				if _, err := netip.ParseAddr(target); err == nil || strings.Contains(target, "/") {
					continue
				}
				out = append(out, target)
			}
		}
	}
	sort.Strings(out)
	return out
}

func normalizeMatchAddr(raw string) (netip.Addr, bool) {
	s := strings.TrimSpace(raw)
	if len(s) >= 2 && s[0] == '[' && s[len(s)-1] == ']' {
		s = s[1 : len(s)-1]
	}
	addr, err := netip.ParseAddr(s)
	if err != nil {
		return netip.Addr{}, false
	}
	return addr.Unmap().WithZone(""), true
}

func normalizeMatchPrefix(raw string) (netip.Prefix, bool) {
	prefix, err := netip.ParsePrefix(strings.TrimSpace(raw))
	if err != nil {
		return netip.Prefix{}, false
	}
	if prefix.Addr().Is4In6() && prefix.Bits() >= 96 {
		prefix = netip.PrefixFrom(prefix.Addr().Unmap(), prefix.Bits()-96)
	}
	return prefix.Masked(), true
}

// MatchRuleDomain reports whether a rule target (domain, IP literal or CIDR)
// matches destination and returns a specificity rank for ordering. IPv6,
// IPv4-mapped IPv6 and mixed-case/trailing-dot forms are normalized before
// comparison in runtime matching and diagnostics alike.
func MatchRuleDomain(ruleTarget, target string) (bool, int) {
	host := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(target), "."))
	if host == "" {
		return false, 0
	}
	addr, hasAddr := normalizeMatchAddr(host)
	rawRule := strings.TrimSpace(ruleTarget)
	if prefix, ok := normalizeMatchPrefix(rawRule); ok {
		if hasAddr && prefix.Contains(addr) {
			return true, prefix.Bits()
		}
		return false, 0
	}
	if ruleAddr, ok := normalizeMatchAddr(rawRule); ok {
		if hasAddr && addr == ruleAddr {
			return true, 129
		}
		return false, 0
	}
	d := strings.ToLower(strings.TrimSuffix(rawRule, "."))
	if d == "" {
		return false, 0
	}
	if host == d {
		return true, len(d)
	}
	if !hasAddr && strings.HasSuffix(host, "."+d) {
		return true, len(d)
	}
	return false, 0
}

func targetMatchesRule(rule ProfileRule, target string) bool {
	for _, raw := range rule.Domains {
		if matched, _ := MatchRuleDomain(raw, target); matched {
			return true
		}
	}
	return false
}

func (s Selection) matchRuleForTarget(target string, process string, game int) (ProfileRule, bool) {
	for _, r := range s.Rules {
		if r.Process != "" && strings.EqualFold(process, r.Process) || r.GamePort != 0 && game == r.GamePort {
			return r, true
		}
		if targetMatchesRule(r, target) {
			return r, true
		}
	}
	return ProfileRule{}, false
}

func policyProbePermissions(p ProfilePolicy, zapret, full, fallbackDisabled bool) (direct, proxy bool) {
	strategies := p.WithDefaults().Strategies
	if fallbackDisabled && len(strategies) > 1 {
		strategies = strategies[:1]
	}
	for _, strategy := range strategies {
		switch strategy {
		case StrategyDirect:
			if !full {
				direct = true
			}
		case StrategyZapret:
			if !full && zapret {
				direct = true
			}
		case StrategyVPN:
			proxy = true
		default:
			// node:<id> is an alternate VPN exit, TGWS is application-specific;
			// neither authorizes a main-provider proxy probe by itself.
		}
	}
	return direct, proxy
}

func overrideMatches(domain, target string) bool {
	matched, _ := MatchRuleDomain(domain, target)
	return matched
}

func layerVerdictFor(l Layers, target string) (Path, Source) {
	path, source, _ := layerVerdictEntryFor(l, target)
	return path, source
}

// layerVerdictEntryFor also returns the winning entry's domain so callers can
// carry explicit user-route attributes (such as a named server) forward.
func layerVerdictEntryFor(l Layers, target string) (Path, Source, string) {
	var path Path
	var source Source
	var domain string
	for _, o := range l.Audit {
		if overrideMatches(o.Domain, target) {
			path, source, domain = o.Path, o.Source, o.Domain
			if source == "" {
				source = SourceAudit
			}
		}
	}
	for _, o := range l.Escalation {
		if overrideMatches(o.Domain, target) {
			path, source, domain = o.Path, o.Source, o.Domain
			if source == "" {
				source = SourceEscalation
			}
		}
	}
	for _, o := range l.ZapretOff {
		if overrideMatches(o.Domain, target) {
			path, source, domain = o.Path, o.Source, o.Domain
			if source == "" {
				source = SourceZapretOff
			}
		}
	}
	bestLen := -1
	for userDomain, p := range l.User {
		if overrideMatches(userDomain, target) && len(userDomain) > bestLen {
			path, source, domain, bestLen = p, SourceUser, userDomain, len(userDomain)
		}
	}
	return path, source, domain
}

func policyAllowsStaticTransport(p ProfilePolicy, path Path, zapret, full, allowFallback bool) bool {
	if path == PathBlock {
		return true
	}
	strategies := p.WithDefaults().Strategies
	if !allowFallback && len(strategies) > 1 {
		strategies = strategies[:1]
	}
	for _, strategy := range strategies {
		switch path {
		case PathDirect:
			if full {
				continue
			}
			if strategy == StrategyDirect || strategy == StrategyZapret && zapret {
				return true
			}
		case PathProxy:
			if strategy == StrategyVPN {
				return true
			}
		}
	}
	return false
}

// PolicyApplies reports whether at least one automatic rule has an effective
// policy preference (inherited profile policy or its own rule-level policy).
func (s Selection) PolicyApplies() bool {
	for _, r := range s.Rules {
		if r.Path != "auto" && r.Path != "tgws" {
			continue
		}
		if p, _ := s.RulePolicy(r); p != nil {
			return true
		}
	}
	return false
}

// matchRuleForProbe mirrors the effective compiled route precedence for a
// target. Canonical ordering uses policy tiers plus specificity; legacy
// static profiles preserve declaration order.
func (s Selection) matchRuleForProbe(target string, canonical bool) (ProfileRule, bool) {
	if !canonical {
		for i, r := range s.Rules {
			for _, raw := range r.Domains {
				if matched, _ := MatchRuleDomain(raw, target); matched {
					return s.Rules[i], true
				}
			}
		}
		return ProfileRule{}, false
	}
	bestIdx := -1
	bestPrio := 0
	bestSpec := 0
	for i, r := range s.Rules {
		prio := 1
		switch {
		case r.Path == "block":
			prio = 0
		case r.Policy != nil && (r.Path == "auto" || r.Path == "tgws"):
			prio = 3
		case r.Path == "auto":
			prio = 5
		}
		bestMatchSpec := -1
		for _, raw := range r.Domains {
			if matched, spec := MatchRuleDomain(raw, target); matched && spec > bestMatchSpec {
				bestMatchSpec = spec
			}
		}
		if bestMatchSpec < 0 {
			continue
		}
		if bestIdx < 0 || prio < bestPrio || prio == bestPrio && bestMatchSpec > bestSpec {
			bestIdx, bestPrio, bestSpec = i, prio, bestMatchSpec
		}
	}
	if bestIdx < 0 {
		return ProfileRule{}, false
	}
	return s.Rules[bestIdx], true
}

// RuleForProbeTarget returns the rule that governs target using the same
// normalized matching and precedence as probe authorization and diagnostics.
func (s Selection) RuleForProbeTarget(target string) (ProfileRule, bool) {
	return s.matchRuleForProbe(target, s.probeCanonicalOrder(ProbePermissionOptions{PolicyActive: true}))
}

// RuleForProbeTargetWithOptions resolves the governing rule under the same
// ordering mode as probe authorization.
func (s Selection) RuleForProbeTargetWithOptions(target string, opt ProbePermissionOptions) (ProfileRule, bool) {
	return s.matchRuleForProbe(target, s.probeCanonicalOrder(opt))
}

// ProbePermissionOptions carries effective automation gates into probe
// authorization. Zero value preserves legacy policy-active/fallback behavior
// for direct callers.
const (
	ProbeOrderAuto      = ""
	ProbeOrderCanonical = "canonical"
	ProbeOrderLegacy    = "legacy"
)

type ProbePermissionOptions struct {
	PolicyActive     bool
	FallbackDisabled bool
	// PolicyZapret overrides zapret readiness for policy strategies only.
	// Nil preserves the legacy single-boolean behavior.
	PolicyZapret *bool
	// UnknownMode/UnknownPath carry the effective unknown_destinations gate:
	// "default_path" applies UnknownPath (direct/proxy/block) instead of the
	// inherited profile policy; empty or "auto" preserves policy behavior.
	UnknownMode string
	UnknownPath string
	// Ordering overrides rule matching order: canonical tiers/specificity or
	// legacy declaration order. Empty derives it from the active rule policy.
	Ordering string
}

func (s Selection) probeCanonicalOrder(opt ProbePermissionOptions) bool {
	switch opt.Ordering {
	case ProbeOrderCanonical:
		return true
	case ProbeOrderLegacy:
		return false
	}
	return opt.PolicyActive && s.PolicyApplies()
}

// ProbePermissions reports which capture/audit probe paths the effective
// profile and stronger policy constraints permit for a destination.
func (s Selection) ProbePermissions(target string, zapret, full bool) (direct, proxy bool) {
	return s.ProbePermissionsWithOptions(target, zapret, full, ProbePermissionOptions{PolicyActive: true})
}

func (s Selection) ProbePermissionsWithOptions(target string, zapret, full bool, opt ProbePermissionOptions) (direct, proxy bool) {
	policyZapret := zapret
	if opt.PolicyZapret != nil {
		policyZapret = *opt.PolicyZapret
	}
	r, ok := s.matchRuleForProbe(target, s.probeCanonicalOrder(opt))
	if !ok {
		if opt.UnknownMode == "default_path" {
			switch opt.UnknownPath {
			case "block":
				return false, false
			case "proxy":
				return false, true
			case "direct":
				return !full, !opt.FallbackDisabled
			default:
				return false, false
			}
		}
		if s.Policy != nil && opt.PolicyActive {
			return policyProbePermissions(*s.Policy, policyZapret, full, opt.FallbackDisabled)
		}
		return !full, true
	}
	switch r.Path {
	case "direct":
		return !full, true
	case "zapret":
		return !full && zapret, true
	case "vpn":
		return false, true
	case "block":
		return false, false
	case "tgws":
		if opt.PolicyActive && r.Policy != nil {
			return policyProbePermissions(*r.Policy, policyZapret, full, opt.FallbackDisabled)
		}
		return false, true
	case "auto":
		if !opt.PolicyActive {
			return !full, true
		}
		p, _ := s.RulePolicy(r)
		if p == nil {
			return !full, true
		}
		return policyProbePermissions(*p, policyZapret, full, opt.FallbackDisabled)
	}
	return !full, true
}

// ProbePermissionsForDomains intersects probe permissions across a group.
func (s Selection) ProbePermissionsForDomains(domains []string, zapret, full bool) (direct, proxy bool) {
	return s.ProbePermissionsForDomainsWithOptions(domains, zapret, full, ProbePermissionOptions{PolicyActive: true})
}

func (s Selection) ProbePermissionsForDomainsWithOptions(domains []string, zapret, full bool, opt ProbePermissionOptions) (direct, proxy bool) {
	if len(domains) == 0 {
		return !full, true
	}
	direct, proxy = true, true
	for _, domain := range domains {
		d, p := s.ProbePermissionsWithOptions(domain, zapret, full, opt)
		direct = direct && d
		proxy = proxy && p
	}
	return direct, proxy
}

// CompileOptions are the automation gates visible to static compilation.
type CompileOptions struct {
	Dynamic          bool
	SelectPath       bool
	FallbackDisabled bool
	// PolicyZapretAvailable overrides zapret readiness for policy strategies
	// only; nil preserves the legacy shared zapret boolean.
	PolicyZapretAvailable *bool
	// ForcedVPN lists domains whose automatic rules must resolve to proxy
	// (legacy youtube_via_vpn/discord_via=vpn groups). Synthetic forced entries
	// stay below explicit fixed rules and above automatic selectors.
	ForcedVPN []string
	// UserServers maps raw user-route targets to their explicitly selected
	// named server so compatible overrides keep the complete raw route.
	UserServers map[string]string
}

func forcedVPNTarget(target string, forced []string) bool {
	if target == "" {
		return false
	}
	for _, domain := range forced {
		if matched, _ := MatchRuleDomain(domain, target); matched {
			return true
		}
	}
	return false
}

func policyAllowsExplicitRawPath(p ProfilePolicy, path string, zapret, full, allowFallback bool) bool {
	strategies := p.WithDefaults().Strategies
	if !allowFallback && len(strategies) > 1 {
		strategies = strategies[:1]
	}
	switch path {
	case "direct":
		if full {
			return false
		}
		for _, strategy := range strategies {
			if strategy == StrategyDirect || strategy == StrategyZapret && zapret {
				return true
			}
		}
		return false
	case "proxy":
		for _, strategy := range strategies {
			if strategy == StrategyVPN {
				return true
			}
		}
		return false
	}
	return true
}

func ruleOverlapsRawTarget(rule ProfileRule, rawTarget string) bool {
	for _, domain := range rule.Domains {
		if matched, _ := MatchRuleDomain(domain, rawTarget); matched {
			return true
		}
		if matched, _ := MatchRuleDomain(rawTarget, domain); matched {
			return true
		}
	}
	return false
}

// RawRouteAllowedByRules reports whether a raw user route may keep precedence
// over any overlapping rule-level policy exception (auto/tgws with own policy).
func RawRouteAllowedByRules(rules []ProfileRule, rawTarget, rawPath string, zapret, full, allowFallback bool) bool {
	for _, rule := range rules {
		if rule.Policy == nil || (rule.Path != "auto" && rule.Path != "tgws") {
			continue
		}
		if !ruleCoversRawTarget(rule, rawTarget) {
			continue
		}
		if !policyAllowsExplicitRawPath(*rule.Policy, rawPath, zapret, full, allowFallback) {
			return false
		}
	}
	return true
}

// ruleCoversRawTarget reports whether rule's target governs the raw route's
// own target (equal or broader). A narrower conflicting policy only restricts
// its own subtree and must not demote the raw route for siblings.
func ruleCoversRawTarget(rule ProfileRule, rawTarget string) bool {
	for _, pattern := range rule.Domains {
		if matched, _ := MatchRuleDomain(pattern, rawTarget); matched {
			return true
		}
		if rawPrefix, ok := normalizeMatchPrefix(rawTarget); ok {
			if patPrefix, ok := normalizeMatchPrefix(pattern); ok {
				if patPrefix.Bits() <= rawPrefix.Bits() && patPrefix.Contains(rawPrefix.Addr()) {
					return true
				}
			}
		}
	}
	return false
}

// RawRouteBlockedByRules reports whether a raw route is incompatible with a
// rule-level policy that covers the raw route's entire target.
func RawRouteBlockedByRules(rules []ProfileRule, rawTarget, rawPath string, zapret, full, allowFallback bool) bool {
	for _, rule := range rules {
		if rule.Policy == nil || (rule.Path != "auto" && rule.Path != "tgws") {
			continue
		}
		if !ruleCoversRawTarget(rule, rawTarget) {
			continue
		}
		if !policyAllowsExplicitRawPath(*rule.Policy, rawPath, zapret, full, allowFallback) {
			return true
		}
	}
	return false
}

func autoRuleCoversForced(forcedDomain string, rules []ProfileRule) bool {
	for _, rule := range rules {
		if rule.Path != "auto" {
			continue
		}
		// Automatic process/game selectors are broad destination matchers.
		if rule.Process != "" || rule.GamePort != 0 {
			return true
		}
		for _, pattern := range rule.Domains {
			if matched, _ := MatchRuleDomain(pattern, forcedDomain); matched {
				return true
			}
		}
	}
	return false
}

// Compile resolves the chosen profile into ordered rules. Automatic choices
// are per destination, not shared between applications.
func (s Selection) Compile(layers Layers, zapret, full bool, dynamic ...bool) []config.ProfileRoute {
	return s.CompileWithOptions(layers, zapret, full, CompileOptions{
		Dynamic: len(dynamic) > 0 && dynamic[0], SelectPath: true,
	})
}

// CompileWithOptions applies the policy preference only when automatic path
// selection is enabled; stronger effective layers and full-tunnel safety are
// enforced before profile policy preferences.
func policyAllowsStaticDirectFallback(p ProfilePolicy, forced, fallbackDisabled, full, zapret bool) bool {
	if forced || full || fallbackDisabled {
		return false
	}
	for _, strategy := range p.WithDefaults().Strategies {
		if strategy == StrategyDirect || strategy == StrategyZapret && zapret {
			return true
		}
	}
	return false
}

func (s Selection) CompileWithOptions(layers Layers, zapret, full bool, opt CompileOptions) []config.ProfileRoute {
	effective := layers.Effective()
	policyZapret := zapret
	if opt.PolicyZapretAvailable != nil {
		policyZapret = *opt.PolicyZapretAvailable
	}
	type built struct {
		route    config.ProfileRoute
		selector string
	}
	var out []built
	sortPolicy := false
	forcedEmitted := map[string]bool{}
	for _, r := range s.Rules {
		rulePolicy, _ := s.RulePolicy(r)
		applyPolicy := opt.SelectPath && rulePolicy != nil && (r.Path == "auto" || r.Path == "tgws")
		if applyPolicy {
			sortPolicy = true
		}
		allowFallback := !opt.FallbackDisabled
		staticPolicyPath := func() string {
			if rulePolicy == nil {
				return ""
			}
			return StaticPolicyPathWithFallback(*rulePolicy, policyZapret, full, allowFallback)
		}
		resolve := func(target string) string {
			if applyPolicy && target != "" {
				if verdict, source := layerVerdictFor(layers, target); verdict != "" {
					if source == SourceUser {
						if r.Policy != nil {
							if policyAllowsStaticTransport(*rulePolicy, verdict, policyZapret, full, allowFallback) {
								return string(verdict)
							}
						} else if !(full && verdict == PathDirect) {
							return string(verdict)
						}
					} else if !(opt.Dynamic && !full && applyPolicy) && policyAllowsStaticTransport(*rulePolicy, verdict, policyZapret, full, allowFallback) {
						// Automatic observation layers may select only a
						// transport listed by the profile policy. Dynamic
						// policy-managed auto/tgws rules stay on the relay, where
						// current evidence and per-destination failover/recovery
						// apply.
						return string(verdict)
					}
				}
			}
			if opt.Dynamic && !full && r.Path == "auto" {
				return "adaptive"
			}
			if applyPolicy {
				if r.Path == "tgws" && opt.Dynamic && !full {
					return "adaptive"
				}
				return staticPolicyPath()
			}
			switch r.Path {
			case "vpn", "tgws":
				return "proxy"
			case "zapret":
				if full || !zapret {
					return "proxy"
				}
				if verdict, source := layerVerdictFor(layers, target); verdict == PathProxy && source != SourceUser {
					return "proxy"
				}
				return "direct"
			case "auto":
				if full || effective[target] == PathProxy {
					return "proxy"
				}
				return "direct"
			case "direct":
				if full {
					return "block"
				}
				return "direct"
			default:
				return r.Path
			}
		}
		autoOrigin := r.Path == "auto" || applyPolicy && r.Path == "tgws"
		selector := func() string {
			if autoOrigin {
				return "adaptive-selector"
			}
			return r.Path
		}()
		rulePolicyFlag := opt.SelectPath && r.Policy != nil && (r.Path == "auto" || r.Path == "tgws")
		for _, target := range r.Domains {
			path := resolve(target)
			explicitProxy := false
			if applyPolicy && target != "" && path == "proxy" {
				if verdict, source := layerVerdictFor(layers, target); source == SourceUser && verdict == PathProxy {
					explicitProxy = true
				}
			}
			routeAuto := autoOrigin
			routeSelector := selector
			routePolicy := rulePolicyFlag
			routeForced := false
			if r.Path == "auto" && forcedVPNTarget(target, opt.ForcedVPN) {
				path = "proxy"
				routeAuto = false
				routeSelector = "forced-vpn"
				routePolicy = false
				routeForced = true
				sortPolicy = true
				forcedEmitted[target] = true
			}
			server := r.Server
			if applyPolicy && target != "" && len(opt.UserServers) > 0 {
				if verdict, source, domain := layerVerdictEntryFor(layers, target); source == SourceUser && string(verdict) == path {
					if named := opt.UserServers[domain]; named != "" {
						server = named
					}
				}
			}
			fallbackDirect := applyPolicy && rulePolicy != nil && !routeForced && !explicitProxy && path == "proxy" && policyAllowsStaticDirectFallback(*rulePolicy, routeForced, opt.FallbackDisabled, full, policyZapret)
			policyVPNFallback := false
			if applyPolicy && rulePolicy != nil && !routeForced && path == "direct" {
				explicitDirect := false
				if verdict, source := layerVerdictFor(layers, target); verdict == PathDirect && source == SourceUser {
					explicitDirect = true
				}
				policyVPNFallback = !explicitDirect && policyAllowsStaticTransport(*rulePolicy, PathProxy, policyZapret, full, allowFallback)
			}
			out = append(out, built{config.ProfileRoute{Target: target, Path: path, Server: server, Auto: routeAuto, Policy: routePolicy, Forced: routeForced, RequiresVPN: path == "proxy" && !fallbackDirect, FallbackDirect: fallbackDirect, PolicyVPNFallback: policyVPNFallback}, routeSelector})
		}
		if r.GamePort != 0 || r.Process != "" {
			var path string
			if applyPolicy && r.Path == "auto" {
				path = staticPolicyPath()
			} else {
				path = resolve("")
				if r.Path == "auto" || r.Path == "zapret" {
					for _, target := range r.Domains {
						if resolve(target) == "proxy" {
							path = "proxy"
							break
						}
					}
				}
			}
			selectorFallback := applyPolicy && rulePolicy != nil && path == "proxy" && policyAllowsStaticDirectFallback(*rulePolicy, false, opt.FallbackDisabled, full, policyZapret)
			if r.GamePort != 0 {
				out = append(out, built{config.ProfileRoute{GamePort: r.GamePort, Path: path, Server: r.Server, Auto: autoOrigin, Policy: rulePolicyFlag, RequiresVPN: path == "proxy" && !selectorFallback, FallbackDirect: selectorFallback}, selector})
			}
			if r.Process != "" {
				out = append(out, built{config.ProfileRoute{Process: r.Process, Path: path, Server: r.Server, Auto: autoOrigin, Policy: rulePolicyFlag, RequiresVPN: path == "proxy" && !selectorFallback, FallbackDirect: selectorFallback}, selector})
			}
		}
	}
	// A broader automatic selector (e.g. googleapis.com) may cover a forced
	// legacy VPN child (e.g. youtube.googleapis.com). Emit an explicit fixed
	// proxy entry for that child before any automatic match, while leaving
	// unrelated siblings under the broader selector untouched.
	for _, domain := range opt.ForcedVPN {
		if forcedEmitted[domain] || !autoRuleCoversForced(domain, s.Rules) {
			continue
		}
		if rule, ok := s.RuleForProbeTargetWithOptions(domain, ProbePermissionOptions{PolicyActive: true, Ordering: ProbeOrderCanonical}); ok && rule.Path != "auto" {
			continue
		}
		out = append(out, built{config.ProfileRoute{Target: domain, Path: "proxy", Auto: false, Forced: true, RequiresVPN: true}, "forced-vpn"})
		forcedEmitted[domain] = true
		sortPolicy = true
	}
	if sortPolicy {
		rank := func(r config.ProfileRoute, selector string) (int, int) {
			priority := 1
			switch {
			case selector == "block":
				priority = 0
			case r.Forced:
				priority = 2
			case r.Policy:
				priority = 3
			case selector == "adaptive-selector" || r.Path == "adaptive":
				priority = 5
			}
			if r.Process != "" {
				if r.Policy {
					return priority, 1 << 30
				}
				return priority, -2
			}
			if r.GamePort != 0 {
				if r.Policy {
					return priority, 1<<30 - 1
				}
				return priority, -1
			}
			if p, ok := normalizeMatchPrefix(r.Target); ok {
				return priority, p.Bits()
			}
			if _, ok := normalizeMatchAddr(r.Target); ok {
				return priority, 129
			}
			return priority, len(strings.ToLower(strings.TrimSuffix(r.Target, ".")))
		}
		sort.SliceStable(out, func(i, j int) bool {
			pi, si := rank(out[i].route, out[i].selector)
			pj, sj := rank(out[j].route, out[j].selector)
			return pi < pj || pi == pj && si > sj
		})
	}
	routes := make([]config.ProfileRoute, len(out))
	for i := range out {
		routes[i] = out[i].route
	}
	return routes
}
