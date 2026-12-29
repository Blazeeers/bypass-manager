package daemon

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/domain/automation"
	"github.com/Blazeeers/bypass-manager/internal/domain/config"
	domainreach "github.com/Blazeeers/bypass-manager/internal/domain/reachability"
	domainroutes "github.com/Blazeeers/bypass-manager/internal/domain/routes"
	"github.com/Blazeeers/bypass-manager/internal/domain/routing"
	"github.com/Blazeeers/bypass-manager/internal/kernel/operations"
	kreach "github.com/Blazeeers/bypass-manager/internal/kernel/reachability"
	"github.com/Blazeeers/bypass-manager/internal/protocol"
	"github.com/Blazeeers/bypass-manager/internal/storage"
)

// A separate private secret store keeps cache keys outside exported settings.
func (s *Server) initReachabilityCache(dataDir string) {
	hmacKey := make([]byte, 32)
	rand.Read(hmacKey)
	s.reachSession = hex.EncodeToString(hmacKey[:12])
	secrets := storage.NewFileSecretsStore(filepath.Join(dataDir, "reachability-secrets"))
	st, err := s.store.Load()
	persist := true
	if err == nil && st.Data["reachability"] != nil {
		persist = routing.SettingsFrom(st.Data).Reachability.Persist
	}
	if persist && err == nil && st.Data["reachability"] != nil {
		if raw, e := secrets.Get("index"); e == nil {
			key, e := hex.DecodeString(raw)
			if e != nil || len(key) != 32 {
				return
			}
			hmacKey = key
		} else if !errors.Is(e, storage.ErrSecretsNotFound) || secrets.Set("index", hex.EncodeToString(hmacKey)) != nil {
			return
		}
	}
	s.reachCache = storage.NewReachabilityCache(dataDir, hmacKey)
	if _, err := s.reachCache.Load(); err != nil {
		return
	}
	s.reachCoord.SetStore(&reachStoreAdapter{cache: s.reachCache, secret: secrets, indexKey: hex.EncodeToString(hmacKey)}, persist)
}

// reachStoreAdapter — мост координатора (SnapshotStore) и персистентного кеша.
// Save пишет записи с HMAC канонических ключей (открытые адреса не
// сериализуются). Load возвращает пустой набор: HMAC односторонний, массовое
// восстановление ключей невозможно — кеш служит индексом поиска по известному
// ключу (см. reachCachedRecord в explain).
type reachStoreAdapter struct {
	cache    *storage.ReachabilityCache
	secret   storage.SecretsStore
	indexKey string
}

func (a *reachStoreAdapter) Save(records map[domainreach.EndpointKey]kreach.PersistedRecord) error {
	if a.secret != nil && len(records) > 0 {
		if value, err := a.secret.Get("index"); errors.Is(err, storage.ErrSecretsNotFound) {
			if err := a.secret.Set("index", a.indexKey); err != nil {
				return err
			}
		} else if err != nil || value != a.indexKey {
			return errors.New("cache key unavailable")
		}
	}
	entries := make([]storage.ReachabilityCacheEntry, 0, len(records))
	for key, rec := range records {
		entries = append(entries, storage.ReachabilityCacheEntry{
			KeyHMAC:    a.cache.KeyHMAC(key.String()),
			State:      rec.State.String(),
			Preferred:  string(rec.Preferred),
			LastGoodMS: rec.LastGood.UnixMilli(),
			TTLMs:      rec.TTL.Milliseconds(),
		})
	}
	return a.cache.Save(&storage.ReachabilityCacheData{
		Version: storage.ReachabilityCacheVersion, Entries: entries,
	})
}

func (a *reachStoreAdapter) Load() (map[domainreach.EndpointKey]kreach.PersistedRecord, error) {
	return map[domainreach.EndpointKey]kreach.PersistedRecord{}, nil
}

// reachCachedRecord — поиск записи кеша по известному ключу (HMAC). Возвращает
// состояние и метку, или false если записи нет/секрет недоступен.
func (s *Server) reachCachedRecord(key domainreach.EndpointKey) (string, int64, bool) {
	if s.reachCache == nil {
		return "", 0, false
	}
	hmac := s.reachCache.KeyHMAC(key.String())
	if hmac == "" {
		return "", 0, false
	}
	data, err := s.reachCache.Load()
	if err != nil {
		return "", 0, false
	}
	for _, e := range data.Entries {
		if e.KeyHMAC == hmac && validCached(e, time.Now()) {
			return e.State, e.LastGoodMS, true
		}
	}
	return "", 0, false
}

// handleReachabilityStatus — сводка адаптивной маршрутизации (reachability.status).
// Чистое чтение: mode, effective_mode, generation, cache_size, active_tcp,
// active_udp, queue_depth, dropped, probe_counts, last_flush, capabilities.
func (s *Server) handleReachabilityStatus(params map[string]any) (map[string]any, *protocol.Error) {
	st, err := s.store.Load()
	if err != nil {
		return nil, protocol.InternalError("чтение состояния")
	}
	settings := routing.SettingsFrom(st.Data)
	rc := settings.Reachability
	autoSettings := automation.FromLegacy(st.Data)
	effective := "off"
	reasons := []string{}
	var tcp, udp int64
	if a := s.liveReach.Load(); a != nil {
		effective = a.Mode
		tcp, udp = a.Counts()
	} else if rc.Mode != "off" {
		reasons = append(reasons, "no_active_relay")
	}
	out := map[string]any{
		"mode":             rc.Mode,
		"effective_mode":   effective,
		"generation":       connGeneration(st),
		"cache_size":       0,
		"active_tcp":       tcp,
		"active_udp":       udp,
		"queue_depth":      0,
		"dropped":          0,
		"probe_counts":     map[string]any{"run": 0},
		"last_flush":       nil,
		"degraded_reasons": reasons,
		"capabilities": map[string]any{
			"tcp":     effective != "off",
			"udp":     effective != "off",
			"process": false, // SOCKS relay has no originating PID.
			"pin":     effective != "off",
		},
	}
	out["automation"] = map[string]any{
		"preset":    string(autoSettings.Preset),
		"custom":    autoSettings.Custom,
		"effective": automationEffectiveView(autoSettings.Effective()),
	}
	out["budget_bytes"] = automation.BudgetBytes(autoSettings.Budget)
	out["effective_policy"] = settings.Selection.PolicyView()
	// Состояние пула узлов (node_router.go): active_node/ready/draining.
	out["pool"] = s.poolStateSnapshot()
	if s.reachCoord != nil {
		status := s.reachCoord.Status(rc.Mode, int64(connGeneration(st)), 0, 0)
		out["cache_size"] = status.CacheSize
		out["queue_depth"] = status.QueueDepth
		out["dropped"] = status.Dropped
		out["probe_counts"] = map[string]any{"run": status.ProbesRun}
		if !status.LastFlush.IsZero() {
			out["last_flush"] = status.LastFlush.UnixMilli()
		}
		if a := s.liveReach.Load(); a != nil && a.sched != nil {
			out["queue_depth"] = a.sched.Pending()
			out["dropped"] = a.dropped.Load()
			out["probe_counts"] = map[string]any{"run": a.probes.Load()}
		}
	}
	return out, nil
}

// effectiveReachabilityMode — фактический режим с учётом совместимости:
// отсутствующий/некорректный объект на старой установке — off.
func effectiveReachabilityMode(mode string) string {
	switch mode {
	case "off", "profiles", "all_captured":
		return mode
	}
	return "off"
}

// handleReachabilityExplain — объяснение решения для назначения
// (reachability.explain). Чистое чтение без DNS, записи и сетевого
// соединения. Возвращает статического победителя, предпочтение для нового
// потока, причину, возраст и TTL.
func (s *Server) handleReachabilityExplain(params map[string]any) (map[string]any, *protocol.Error) {
	host, _ := params["host"].(string)
	transport, _ := params["transport"].(string)
	portNumber, ok := params["port"].(json.Number)
	if !ok {
		return nil, protocol.InvalidParams("нужны host, port и transport")
	}
	portVal, perr := portNumber.Int64()
	if perr != nil {
		return nil, protocol.InvalidParams("port: требуется целое")
	}
	if transport != "tcp" && transport != "udp" {
		return nil, protocol.InvalidParams("transport: требуется tcp или udp")
	}
	key, kerr := domainreach.NewEndpointKey(s.reachNetworkID(), s.reachPolicyID(), "default",
		domainreach.Transport(transport), host, int(portVal))
	if kerr != nil {
		return map[string]any{"route": "", "reason": "unknown", "confidence": "none"}, nil
	}
	autoSettings := automation.Settings{}
	if st, serr := s.store.Load(); serr == nil {
		autoSettings = automation.FromLegacy(st.Data)
	}
	process, _ := params["process"].(string)
	game, _ := intParam(params, "game_port")
	out := map[string]any{
		"host":              key.Host,
		"port":              key.Port,
		"transport":         string(key.Transport),
		"family":            string(key.Family),
		"scope":             "default",
		"route":             "",
		"reason":            "unknown",
		"confidence":        "none",
		"age_ms":            0,
		"ttl_ms":            0,
		"active_pins":       0,
		"automation_preset": string(autoSettings.Preset),
	}
	handled := false
	if process != "" {
		out["relay_policy"] = map[string]any{"process_available": false, "reason": "relay_inactive"}
	}
	if a := s.liveReach.Load(); a != nil {
		target := net.JoinHostPort(key.Host, strconv.Itoa(key.Port))
		if reason := a.flowTargetEligibility(target); reason != "" {
			out["route"] = ""
			out["reason"] = reason
			out["confidence"] = "none"
			return out, nil
		}
		if process != "" || a.profilePolicy != nil || len(a.selectionRules) > 0 {
			out["relay_policy"] = a.relayPolicyStatus(target, key.Host, key.Transport == domainreach.TransportUDP)
		}
		if view, dec, ok := a.policyDiagnostics(target, process, int(game), key.Transport == domainreach.TransportUDP); ok {
			if activeKey, kerr := a.key(target, key.Transport == domainreach.TransportUDP); kerr == nil {
				key = activeKey
			}
			out["effective_policy"] = view
			out["decision_source"] = "profile_policy"
			out["policy_source"] = view["source"]
			out["route"] = dec.Primary
			out["reason"] = dec.Reason
			out["allowed"] = append([]string{}, dec.Allowed...)
			out["exhausted"] = dec.Exhausted
			if dec.Strategy != "" {
				out["strategy"] = dec.Strategy
			}
			out["confidence"], out["state"] = policyEvidenceStatus(view, dec)
			handled = true
		} else if a.profilePolicy != nil && effectiveBool(a.switches(), automation.SwitchSelectPath) {
			view := a.profilePolicy.WithDefaults().View()
			view["source"] = "profile"
			if activeKey, kerr := a.key(target, key.Transport == domainreach.TransportUDP); kerr == nil {
				key = activeKey
			}
			_, _, matched := a.matchExplicit(key.Host, process, int(game))
			unknown := effectiveString(a.switches(), automation.SwitchUnknownDestinations)
			if !matched && unknown != automation.UnknownAuto {
				path, reason := a.automationFallbackPath()
				applyExplainAutomationFallback(out, a, path, reason)
				allowed := []string{}
				if list, ok := out["allowed"].([]string); ok {
					allowed = append(allowed, list...)
				}
				view["skipped"] = []any{}
				view["primary"] = out["route"]
				view["allowed"] = allowed
				view["reason"] = out["reason"]
				view["state"] = map[string]any{}
				out["effective_policy"] = view
				handled = true
			} else if !matched && a.Mode == "all_captured" && unknown == automation.UnknownAuto {
				// Only unmatched captured traffic inherits the profile policy.
				// Matched fixed/raw rules use explicit policy_forced handling
				// below and must not advertise an unapplied profile policy.
				out["effective_policy"] = view
			}
		}
		if !handled {
			_, _, matched := a.matchExplicit(key.Host, process, int(game))
			if !matched && effectiveString(a.switches(), automation.SwitchUnknownDestinations) != automation.UnknownAuto {
				path, reason := a.automationFallbackPath()
				applyExplainAutomationFallback(out, a, path, reason)
				handled = true
			}
		}
		if !handled {
			winner := a.match(key.Host, process, int(game))
			if a.automationDefaultGateActive() && (winner == "" || winner == "adaptive") {
				path, reason := a.automationFallbackPath()
				applyExplainAutomationFallback(out, a, path, reason)
				handled = true
			}
			if !handled {
				switch winner {
				case "":
					// No live adaptive rule; static profile resolution below may
					// still explain the effective rule.
				case "adaptive":
					if passive, ok := autoSettings.Effective()[automation.SwitchPassive].Effective.(bool); ok && passive {
						out["decision_source"] = "passive"
					} else {
						out["decision_source"] = "automation"
					}
					key.NetworkID = a.network.Load().(string)
					key.PolicyID = a.policyID
					st, err := s.store.Load()
					if err == nil {
						settings := routing.SettingsFrom(st.Data)
						policy := reachPolicyFromSettings(settings)
						avail := domainreach.Availability{DirectOK: true, ProxyOK: true}
						d := s.reachCoord.Decide(key, policy, avail)
						state, preferred, lastConfirmed := s.reachCoord.Snapshot(key)
						out["route"] = string(d.Route)
						out["reason"] = d.Reason
						out["age_ms"] = max(int64(0), d.EvidenceAge.Milliseconds())
						if !d.ValidUntil.IsZero() {
							out["ttl_ms"] = max(int64(0), time.Until(d.ValidUntil).Milliseconds())
						}
						out["confidence"] = confidenceFor(state)
						out["preferred"] = string(preferred)
						out["last_confirmed"] = string(lastConfirmed)
						out["state"] = state.String()
					}
					handled = true
				default:
					if winner == "block" {
						out["route"] = ""
						out["allowed"] = []string{}
						out["reason"] = "blocked"
						out["confidence"] = "none"
					} else {
						out["route"] = winner
						out["reason"] = "policy_forced"
						if winner == "direct" || winner == "proxy" {
							out["allowed"] = []string{winner}
						}
						out["confidence"] = "confirmed"
					}
					out["decision_source"] = "policy"
					handled = true
				}
			}
		}
	}
	if !handled {
		if st, err := s.store.Load(); err == nil {
			handled = s.explainStaticProfile(st, key.Host, process, int(game), out)
		}
	}
	if a := s.liveReach.Load(); a != nil {
		if handled {
			route, _ := out["route"].(string)
			allowed, _ := out["allowed"].([]string)
			reason, _ := out["reason"].(string)
			policyOwned := out["decision_source"] == "profile_policy"
			primary, nextAllowed, nextReason := a.applyNativeConstraint(key.Host, route, allowed, reason, policyOwned)
			if primary != route || nextReason != reason || !slices.Equal(nextAllowed, allowed) {
				out["route"] = primary
				out["allowed"] = append([]string{}, nextAllowed...)
				out["reason"] = nextReason
				if primary == "" {
					out["confidence"] = "none"
					if policyOwned {
						out["state"] = "unavailable"
						out["exhausted"] = true
					}
				}
				if view, ok := out["effective_policy"].(map[string]any); ok {
					view["primary"] = primary
					view["allowed"] = append([]string{}, nextAllowed...)
					view["reason"] = nextReason
					if primary == "" {
						delete(view, "strategy")
						view["exhausted"] = policyOwned && nextReason == "policy_exhausted" || nextReason == "blocked"
					}
				}
			}
		}
	} else if rules := s.nativePolicyRulesSnapshot(); len(rules) > 0 {
		applyStaticNativeExplain(rules, key.Host, out, s.selectedRouteOutboundDirect(key.Host, process, int(game)))
	}
	if handled {
		if s.selectedRouteOutboundDirect(key.Host, process, int(game)) {
			route, _ := out["route"].(string)
			source, _ := out["decision_source"].(string)
			if route == "proxy" && (source == "policy" || source == "profile_policy") {
				out["route"] = ""
				out["allowed"] = []string{}
				out["reason"] = "proxy_forbidden"
				out["confidence"] = "none"
				if view, ok := out["effective_policy"].(map[string]any); ok {
					view["primary"] = ""
					view["allowed"] = []string{}
					view["reason"] = "proxy_forbidden"
					delete(view, "strategy")
				}
			}
		}
	}
	// Кеш по известному ключу (HMAC): состояние и метка из персистентного
	// индекса, если запись есть.
	if cachedState, lastGoodMS, ok := s.reachCachedRecord(key); ok {
		out["cached_state"] = cachedState
		out["cached_last_good_ms"] = lastGoodMS
	}
	return out, nil
}

// applyStaticNativeExplain intersects a static-engine explanation with the
// same ordered native restrictions published in ExecutorStatus. It mirrors the
// live AdaptiveSession constraint semantics for block/mandatory-proxy rules.
func applyStaticNativeExplain(rules []NativePolicyRule, target string, out map[string]any, selectedDirect bool) {
	action := nativeRulesAction(rules, target)
	if action == "" {
		return
	}
	route, _ := out["route"].(string)
	allowed, _ := out["allowed"].([]string)
	policyOwned := out["decision_source"] == "profile_policy"
	block := func(reason string) {
		out["route"] = ""
		out["allowed"] = []string{}
		out["reason"] = reason
		out["confidence"] = "none"
		if !policyOwned {
			if source, _ := out["decision_source"].(string); source == "" {
				out["decision_source"] = "policy"
			}
		} else {
			out["state"] = "unavailable"
			out["exhausted"] = true
		}
		if view, ok := out["effective_policy"].(map[string]any); ok {
			view["primary"] = ""
			view["allowed"] = []string{}
			view["reason"] = reason
			delete(view, "strategy")
			view["exhausted"] = policyOwned && reason == "policy_exhausted" || reason == "blocked"
		}
	}
	switch action {
	case "block":
		block("blocked")
	case "proxy":
		if route == "" {
			reason, _ := out["reason"].(string)
			if reason == "blocked" || reason == "policy_exhausted" || reason == "proxy_forbidden" || reason == "direct_forbidden" {
				return
			}
			if selectedDirect {
				block("blocked")
				return
			}
			out["route"] = "proxy"
			out["allowed"] = []string{"proxy"}
			out["reason"] = "policy_forced"
			out["confidence"] = "confirmed"
			out["decision_source"] = "policy"
			return
		}
		if len(allowed) == 0 && route != "" {
			allowed = []string{route}
		}
		filtered := make([]string, 0, len(allowed))
		for _, tag := range allowed {
			if tag == "direct" {
				continue
			}
			if tag == "proxy" && selectedDirect {
				continue
			}
			filtered = append(filtered, tag)
		}
		if len(filtered) == 0 {
			reason := "blocked"
			if policyOwned {
				reason = "policy_exhausted"
			}
			block(reason)
			return
		}
		if route == "direct" || !slices.Contains(filtered, route) {
			route = filtered[0]
			out["reason"] = "policy_forced"
		}
		out["route"] = route
		out["allowed"] = append([]string{}, filtered...)
		if view, ok := out["effective_policy"].(map[string]any); ok {
			view["primary"] = route
			view["allowed"] = append([]string{}, filtered...)
			view["reason"] = out["reason"]
		}
	}
}

// applyExplainAutomationFallback mirrors planFlowWith's default_path/forced
// path resolution for diagnostics without consuming allowances or probing.
func applyExplainAutomationFallback(out map[string]any, a *AdaptiveSession, path, reason string) {
	out["confidence"] = "none"
	out["state"] = "unknown"
	out["decision_source"] = "automation"
	switch path {
	case "block":
		out["route"] = ""
		out["allowed"] = []string{}
		out["reason"] = "blocked"
	case "direct":
		if !a.policy.DirectAllowed {
			out["route"] = ""
			out["allowed"] = []string{}
			out["reason"] = "direct_forbidden"
			return
		}
		out["route"] = "direct"
		out["reason"] = reason
		allowed := []string{"direct"}
		if reason != domainreach.ReasonPolicyForced && effectiveBool(a.switches(), automation.SwitchFallback) && a.policy.ProxyAllowed {
			allowed = append(allowed, "proxy")
		}
		out["allowed"] = allowed
	case "proxy":
		if !a.policy.ProxyAllowed || a.mainOutboundIsDirect() && reason == domainreach.ReasonPolicyForced {
			out["route"] = ""
			out["allowed"] = []string{}
			out["reason"] = "proxy_forbidden"
			return
		}
		out["route"] = "proxy"
		out["allowed"] = []string{"proxy"}
		out["reason"] = reason
	default:
		out["route"] = ""
		out["allowed"] = []string{}
		out["reason"] = "blocked"
	}
}

func (s *Server) selectedRouteOutboundDirect(host, process string, game int) bool {
	if s == nil {
		return false
	}
	st, err := s.store.Load()
	if err != nil {
		return s.mainOutboundIsDirect()
	}
	settings := routing.SettingsFrom(st.Data)
	selection := settings.Selection
	if len(selection.Rules) > 0 || selection.Policy != nil {
		layers := s.loadLayers()
		if userRoutes, uerr := s.routingUserRoutes(st, layers); uerr == nil {
			profile, _, _ := s.resolveProfileRoutes(st, settings, selection, layers, userRoutes)
			for _, route := range profile {
				if route.Process != "" {
					if process != "" && strings.EqualFold(process, route.Process) {
						return s.outboundIsDirect(route.Server)
					}
					continue
				}
				if route.GamePort != 0 {
					if game == route.GamePort {
						return s.outboundIsDirect(route.Server)
					}
					continue
				}
				if route.Target != "" {
					if ok, _ := routing.MatchRuleDomain(route.Target, host); ok {
						return s.outboundIsDirect(route.Server)
					}
				}
			}
		}
	}
	if raw, ok := st.Data["xray_routes"].(map[string]any); ok {
		bestSpec := -1
		server := ""
		found := false
		for _, entry := range domainroutes.NormaliseRoutes(raw) {
			if matched, spec := routing.MatchRuleDomain(entry.Domain, host); matched && (!found || spec > bestSpec) {
				bestSpec, found = spec, true
				server = ""
				if entry.Route == "proxy" {
					server = entry.Server
				}
			}
		}
		if found {
			return s.outboundIsDirect(server)
		}
	}
	return s.mainOutboundIsDirect()
}

// explainStaticProfile mirrors static engine route resolution for diagnostics
// when no adaptive session handles the target. It is read-only and performs no
// DNS or target network I/O.
func (s *Server) explainStaticProfile(st *storage.State, host, process string, game int, out map[string]any) bool {
	settings := routing.SettingsFrom(st.Data)
	selection := settings.Selection
	if len(selection.Rules) == 0 && selection.Policy == nil {
		return false
	}
	layers := s.loadLayers()
	userRoutes, err := s.routingUserRoutes(st, layers)
	if err != nil {
		return false
	}
	profile, _, _ := s.resolveProfileRoutes(st, settings, selection, layers, userRoutes)
	var matched config.ProfileRoute
	found := false
	for _, route := range profile {
		if route.Process != "" {
			if process != "" && strings.EqualFold(process, route.Process) {
				matched, found = route, true
				break
			}
			continue
		}
		if route.GamePort != 0 {
			if game == route.GamePort {
				matched, found = route, true
				break
			}
			continue
		}
		if route.Target == "" {
			continue
		}
		if ok, _ := routing.MatchRuleDomain(route.Target, host); ok {
			matched, found = route, true
			break
		}
	}
	if !found {
		// Explicit raw user routes are emitted before the final policy block
		// in full-tunnel compilation. Resolve them first with the same
		// direct suppression as the engine, then fall back to unknown policy.
		if s.explainStaticRawRoute(settings, userRoutes, host, out) {
			return true
		}
		if s.explainStaticUnknownPolicy(st, settings, selection, out) {
			return true
		}
		return false
	}
	if matched.Path == "adaptive" {
		return false
	}
	writeFixed := func(route string) {
		if route == "block" {
			out["route"] = ""
			out["allowed"] = []string{}
			out["reason"] = "blocked"
			out["confidence"] = "none"
			out["decision_source"] = "policy"
			return
		}
		out["route"] = route
		out["allowed"] = []string{route}
		out["reason"] = "policy_forced"
		out["confidence"] = "confirmed"
		out["decision_source"] = "policy"
	}
	// Explicit raw user routes are standalone overrides, not inherited profile
	// policy decisions. Report them like live explain without attributing
	// policy primary/allowed fields.
	if matched.Raw {
		if matched.Path == "block" {
			out["route"] = ""
			out["allowed"] = []string{}
			out["reason"] = "blocked"
			out["confidence"] = "none"
			out["decision_source"] = "policy"
			return true
		}
		out["route"] = matched.Path
		out["allowed"] = []string{matched.Path}
		out["reason"] = "policy_forced"
		out["confidence"] = "confirmed"
		out["decision_source"] = "policy"
		return true
	}
	// A compiled forced legacy VPN rule is stronger than the inherited profile
	// preference. Resolve its fixed outcome before evaluating policy steps.
	if matched.Forced {
		writeFixed(matched.Path)
		return true
	}
	probeOpts := routing.ProbePermissionOptions{
		PolicyActive: selectPathEnabled(st.Data, settings),
		Ordering:     probeCanonicalOrdering(st, settings, legacyForcedProxyDomains(st.Data, settings)),
	}
	var rule routing.ProfileRule
	var ok bool
	switch {
	case matched.Process != "":
		for _, candidate := range selection.Rules {
			if candidate.Process != "" && strings.EqualFold(candidate.Process, matched.Process) {
				rule, ok = candidate, true
				break
			}
		}
	case matched.GamePort != 0:
		for _, candidate := range selection.Rules {
			if candidate.GamePort == matched.GamePort {
				rule, ok = candidate, true
				break
			}
		}
	default:
		rule, ok = selection.RuleForProbeTargetWithOptions(host, probeOpts)
	}
	if !ok {
		writeFixed(matched.Path)
		return true
	}
	rulePolicy, source := selection.RulePolicy(rule)
	applyPolicy := selectPathEnabled(st.Data, settings) && rulePolicy != nil && (rule.Path == "auto" || rule.Path == "tgws")
	if !applyPolicy {
		writeFixed(matched.Path)
		return true
	}
	zapret := s.zapretRunningForPlan() && !settings.ZapretUserOff
	full := settings.Mode == "all" || settings.TunFull()
	selectedDirect := s.outboundIsDirect(matched.Server)
	nativeProxy := nativeRulesAction(s.nativePolicyRulesSnapshot(), host) == "proxy"
	directAllowed := !(matched.PolicyVPNFallback && nativeProxy)
	dec := staticPolicyDecisionWithCaps(*rulePolicy, zapret, full, fallbackEnabled(st.Data, settings), !selectedDirect, directAllowed, s.nowFunc())
	effectivePath := matched.Path
	if matched.PolicyVPNFallback && nativeProxy && !selectedDirect && dec.Primary == "proxy" {
		effectivePath = "proxy"
	}
	if selectedDirect && matched.Path == "proxy" {
		switch {
		case matched.FallbackDirect:
			effectivePath = "direct"
		case matched.RequiresVPN:
			effectivePath = "block"
		}
	}
	if dec.Primary != "" && (effectivePath == "direct" || effectivePath == "proxy") &&
		effectivePath != dec.Primary && !slices.Contains(dec.Allowed, effectivePath) {
		// Never expose primary/allowed outside the policy's declared strategies.
		out["route"] = effectivePath
		out["allowed"] = []string{effectivePath}
		out["reason"] = "policy_forced"
		out["confidence"] = "confirmed"
		out["decision_source"] = "policy"
		return true
	}
	view := rulePolicy.WithDefaults().View()
	view["source"] = source
	if rule.Service != "" {
		view["service"] = rule.Service
	}
	view["rule_path"] = rule.Path
	view["state"] = map[string]any{}
	skipped := make([]any, 0, len(dec.Skipped))
	for _, skip := range dec.Skipped {
		skipped = append(skipped, map[string]any{"strategy": skip.Strategy, "reason": skip.Reason})
	}
	view["skipped"] = skipped
	report := dec
	if dec.Primary == "" {
		out["route"] = ""
		out["allowed"] = []string{}
		out["reason"] = dec.Reason
	} else {
		switch effectivePath {
		case "block":
			out["route"] = ""
			out["allowed"] = []string{}
			if dec.Primary == "" {
				out["reason"] = dec.Reason
			} else {
				out["reason"] = "policy_exhausted"
				report.Primary = ""
				report.Strategy = ""
				report.Candidates = nil
				report.Exhausted = true
				report.Recovering = false
				report.Trial = false
			}
		case "direct", "proxy":
			out["route"] = effectivePath
			if dec.Primary == effectivePath {
				out["reason"] = dec.Reason
				out["allowed"] = []string{effectivePath}
				report.Primary = effectivePath
				if dec.Strategy != "" {
					out["strategy"] = dec.Strategy
				}
			} else {
				out["reason"] = "policy_forced"
				out["allowed"] = []string{effectivePath}
				report.Primary = effectivePath
				report.Strategy = policyCandidateStrategy(dec, effectivePath)
				if report.Strategy != "" {
					out["strategy"] = report.Strategy
				}
			}
		default:
			out["route"] = effectivePath
			out["reason"] = "policy_forced"
			out["allowed"] = []string{effectivePath}
			report.Primary = effectivePath
			report.Strategy = policyCandidateStrategy(dec, effectivePath)
			if report.Strategy != "" {
				out["strategy"] = report.Strategy
			}
		}
	}
	view["primary"] = out["route"]
	view["allowed"] = out["allowed"]
	view["reason"] = out["reason"]
	view["exhausted"] = report.Exhausted
	if strategy, ok := out["strategy"].(string); ok {
		view["strategy"] = strategy
	}
	out["effective_policy"] = view
	out["decision_source"] = "profile_policy"
	out["policy_source"] = view["source"]
	out["exhausted"] = report.Exhausted
	out["confidence"], out["state"] = policyEvidenceStatus(view, &report)
	return true
}

// explainStaticRawRoute reports an applicable explicit raw user route before
// full-tunnel unknown-policy exhaustion, matching engine emission order and
// strict-tunnel suppression of raw direct entries.
func (s *Server) explainStaticRawRoute(settings routing.Settings, userRoutes map[string]any, host string, out map[string]any) bool {
	if settings.Mode != "all" && !settings.TunFull() {
		return false
	}
	var best domainroutes.RouteEntry
	bestSpec := -1
	for _, entry := range domainroutes.NormaliseRoutes(userRoutes) {
		if entry.Route == "direct" && settings.TunFull() {
			continue
		}
		matched, spec := routing.MatchRuleDomain(entry.Domain, host)
		if matched && spec > bestSpec {
			best, bestSpec = entry, spec
		}
	}
	if bestSpec < 0 {
		return false
	}
	if best.Route == "direct" {
		out["route"] = "direct"
		out["allowed"] = []string{"direct"}
		out["reason"] = "policy_forced"
		out["confidence"] = "confirmed"
		out["decision_source"] = "policy"
		return true
	}
	out["route"] = "proxy"
	out["allowed"] = []string{"proxy"}
	out["reason"] = "policy_forced"
	out["confidence"] = "confirmed"
	out["decision_source"] = "policy"
	return true
}

// explainStaticUnknownPolicy mirrors static full-tunnel compilation for
// unmatched captured traffic that inherits the profile policy.
func (s *Server) explainStaticUnknownPolicy(st *storage.State, settings routing.Settings, selection routing.Selection, out map[string]any) bool {
	if !unknownFullTunnelPolicyEligible(st, settings, selection) {
		return false
	}
	zapret := s.zapretRunningForPlan() && !settings.ZapretUserOff
	full := settings.Mode == "all" || settings.TunFull()
	dec := staticPolicyDecisionWithProxy(*selection.Policy, zapret, full, fallbackEnabled(st.Data, settings), !s.mainOutboundIsDirect(), s.nowFunc())
	view := selection.Policy.WithDefaults().View()
	view["source"] = "profile"
	view["state"] = map[string]any{}
	skipped := make([]any, 0, len(dec.Skipped))
	for _, skip := range dec.Skipped {
		skipped = append(skipped, map[string]any{"strategy": skip.Strategy, "reason": skip.Reason})
	}
	view["skipped"] = skipped
	report := dec
	if dec.Primary == "" {
		out["route"] = ""
		out["allowed"] = []string{}
		out["reason"] = dec.Reason
	} else {
		out["route"] = dec.Primary
		out["allowed"] = append([]string{}, dec.Allowed...)
		out["reason"] = dec.Reason
		if dec.Strategy != "" {
			out["strategy"] = dec.Strategy
		}
	}
	view["primary"] = out["route"]
	view["allowed"] = out["allowed"]
	view["reason"] = out["reason"]
	view["exhausted"] = report.Exhausted
	if strategy, ok := out["strategy"].(string); ok {
		view["strategy"] = strategy
	}
	out["effective_policy"] = view
	out["decision_source"] = "profile_policy"
	out["policy_source"] = view["source"]
	out["exhausted"] = report.Exhausted
	out["confidence"], out["state"] = policyEvidenceStatus(view, &report)
	return true
}

func policyInt(item map[string]any, key string) int {
	switch v := item[key].(type) {
	case int:
		return v
	case int64:
		return int(v)
	case int32:
		return int(v)
	case float64:
		return int(v)
	}
	return 0
}

func policyInt64(item map[string]any, key string) int64 {
	switch v := item[key].(type) {
	case int64:
		return v
	case int:
		return int64(v)
	case int32:
		return int64(v)
	case float64:
		return int64(v)
	}
	return 0
}

func policyEvidenceStatus(view map[string]any, dec *routing.PolicyDecision) (confidence, state string) {
	if dec == nil || dec.Primary == "" {
		return "none", "unavailable"
	}
	states, _ := view["state"].(map[string]any)
	item, ok := states[dec.Primary].(map[string]any)
	if !ok {
		if dec.Recovering {
			return "none", "recovering"
		}
		return "none", "unknown"
	}
	down, _ := item["down"].(bool)
	successes := policyInt(item, "successes")
	failures := policyInt(item, "failures")
	lastSuccess := policyInt64(item, "last_success_ms")
	lastFailure := policyInt64(item, "last_failure_ms")
	if down {
		if dec.Recovering || successes > 0 {
			return "partial", "recovering"
		}
		return "none", "unavailable"
	}
	if failures > 0 && (lastSuccess == 0 || lastFailure >= lastSuccess) {
		return "partial", "suspect"
	}
	if successes > 0 || lastSuccess > 0 {
		if dec.Primary == "direct" || dec.Strategy == routing.StrategyDirect || dec.Strategy == routing.StrategyZapret {
			return "confirmed", "direct_ok"
		}
		return "confirmed", "proxy_ok"
	}
	return "none", "unknown"
}

func confidenceFor(state domainreach.State) string {
	switch state {
	case domainreach.StateDirectOK, domainreach.StateProxyOK:
		return "confirmed"
	case domainreach.StateSuspect, domainreach.StateRecovering:
		return "partial"
	}
	return "none"
}

// reachPolicyFromSettings — политика из настроек (разрешения путей).
func reachPolicyFromSettings(settings routing.Settings) domainreach.Policy {
	p := domainreach.Policy{
		DirectAllowed: true,
		ProxyAllowed:  true,
		PreferDirect:  settings.Reachability.PreferDirect,
	}
	if settings.Mode == "all" || settings.TunFull() {
		// Полный туннель: direct через auto запрещён (иначе петля).
		p.DirectAllowed = false
	}
	return p
}

// reachNetworkID — идентификатор текущей сети (заглушка до подключения
// netinfo-наблюдателя; стабильные признаки физического маршрута).
func (s *Server) reachNetworkID() string {
	if s.networkDetectorPort() != nil {
		if id := s.currentNetworkKey(); id != "" {
			return id
		}
	}
	return s.reachSession
}

// reachPolicyID — канонический digest влияющих на разрешения параметров
// (без секретов, ревизии UI и текущих результатов).
func (s *Server) reachPolicyID() string {
	st, err := s.store.Load()
	if err != nil {
		return "policy"
	}
	settings := routing.SettingsFrom(st.Data)
	return fmt.Sprintf("mode=%s,tun=%v,direct=%v", settings.Mode, settings.TunFull(), settings.Reachability.PreferDirect)
}

// handleReachabilityReset — очистка кеша (reachability.reset): мутация с
// operation_id; идемпотентна; не разрывает закреплённые потоки.
func (s *Server) handleReachabilityReset(params map[string]any) (map[string]any, *protocol.Error) {
	id, _ := params["operation_id"].(string)
	if id == "" {
		return nil, protocol.InvalidParams("нужен operation_id")
	}
	scope, _ := params["scope"].(string)
	if scope == "" {
		scope = "network"
	}
	s.operationMu.Lock()
	defer s.operationMu.Unlock()
	digest := operations.Fingerprint(params)
	if result, perr := s.checkPriorOperation(id, "reachability.reset", digest); perr != nil {
		return nil, perr
	} else if result != nil {
		return result, nil
	}
	if _, ok := params["expected_config_rev"]; ok {
		rev, valid := intParam(params, "expected_config_rev")
		st, err := s.store.Load()
		if err != nil || !valid || int64(st.Revision) != int64(rev) {
			return nil, protocol.NewError(protocol.KindStaleRevision, "stale revision")
		}
	}
	if a := s.liveReach.Load(); a != nil {
		a.mu.Lock()
		a.epoch.Add(1)
		a.seed = nil
		a.mu.Unlock()
		a.resetPolicyState()
	}
	removed := 0
	if s.reachCoord != nil {
		switch scope {
		case "all":
			removed = s.reachCoord.Reset(true)
		case "network":
			removed = s.reachCoord.ResetScope(s.reachNetworkID(), nil)
		default:
			return nil, protocol.InvalidParams("scope: network or all")
		}
	}
	entry := map[string]any{"operation_id": id, "method": "reachability.reset", "digest": digest, "status": "completed",
		"result": map[string]any{"operation_id": id, "scope": scope, "removed": removed}}
	if err := s.journal.Append(entry); err != nil {
		return nil, protocol.NewError(protocol.KindOutcomeUnknown, "итог сброса требует сверки")
	}
	return map[string]any{"operation_id": id, "scope": scope, "removed": removed}, nil
}

func validCached(e storage.ReachabilityCacheEntry, now time.Time) bool {
	age := now.UnixMilli() - e.LastGoodMS
	return age >= 0 && age < e.TTLMs && e.TTLMs <= int64((24*time.Hour)/time.Millisecond)
}
