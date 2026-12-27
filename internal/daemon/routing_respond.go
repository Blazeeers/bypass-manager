package daemon

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"net"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/domain/automation"
	"github.com/Blazeeers/bypass-manager/internal/domain/quality"
	"github.com/Blazeeers/bypass-manager/internal/kernel/operations"
	"github.com/Blazeeers/bypass-manager/internal/protocol"
)

// Подтверждение предупреждения routing.action_required (план §8/§10):
// одноразовый токен на мягкое ограничение и одноразовое разрешение
// allow_once для следующего нового решения Plan указанного назначения.
const (
	actionEventDedup    = 10 * time.Minute
	actionTokenTTL      = qualityActionTTL
	actionReasonAllow   = "action_required_allow_once"
	actionAllowOnce     = "allow_once"
	actionChangeProfile = "change_profile"
	actionIgnore        = "ignore"
	tokenStatePending   = "pending"
	tokenStateConsumed  = "consumed"
	tokenStateIgnored   = "ignored"
	tokenStateCancelled = "cancelled"
)

type routeActionToken struct {
	Token          string
	Scope          string
	Host           string
	Port           int
	UDP            bool
	Reason         string
	AllowedActions []string
	PolicyRevision string
	Network        string
	Generation     uint64
	ExpiresAt      time.Time
	State          string
}

type routeAllowance struct {
	Host           string
	Port           int
	UDP            bool
	PolicyRevision string
	Network        string
	Generation     uint64
	ExpiresAt      time.Time
}

func newActionToken() (string, error) {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

func normalizeActionHost(host string) string {
	return strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
}

func actionScope(host string, port int, udp bool) string {
	proto := "tcp"
	if udp {
		proto = "udp"
	}
	return proto + "://" + net.JoinHostPort(host, strconv.Itoa(port))
}

func actionContains(list []string, v string) bool {
	for _, item := range list {
		if item == v {
			return true
		}
	}
	return false
}

// purgeActionsLocked чистит истёкшие токены и разрешения, а также
// разрешения от прежней ревизии политики/сети/поколения.
func (a *AdaptiveSession) purgeActionsLocked(now time.Time) {
	for tok, rec := range a.actionTokens {
		if now.After(rec.ExpiresAt) {
			delete(a.actionTokens, tok)
		}
	}
	kept := a.actionAllow[:0]
	for _, al := range a.actionAllow {
		if !now.After(al.ExpiresAt) &&
			al.PolicyRevision == a.PolicyRevision() &&
			al.Network == a.networkID() &&
			al.Generation == a.Epoch() {
			kept = append(kept, al)
		}
	}
	a.actionAllow = kept
}

// invalidateActions аннулирует все pending-токены и одноразовые разрешения
// (смена профиля/политики/сети). Погашенные записи остаются до TTL, чтобы
// повторный respond с новым operation_id получил понятный отказ.
func (a *AdaptiveSession) invalidateActions(why string) {
	if a == nil {
		return
	}
	now := a.now()
	a.actionMu.Lock()
	for tok, rec := range a.actionTokens {
		if rec.State == tokenStatePending {
			rec.State = tokenStateCancelled
		}
		if now.After(rec.ExpiresAt) {
			delete(a.actionTokens, tok)
		}
	}
	a.actionAllow = nil
	a.actionFlow = nil
	// Смена профиля/сети/поколения аннулирует и дедупликацию событий:
	// следующее уведомление по тому же назначению с новой ревизией не
	// глотается старым ключом.
	for k, ts := range a.actionEvents {
		if now.Sub(ts) >= actionEventDedup {
			delete(a.actionEvents, k)
		}
	}
	a.actionMu.Unlock()
}

// PublishActionRequired публикует routing.action_required от flowproxy (UDP-
// запрет): реальный rule ID, причина, TTL, допустимые действия, ревизия
// политики; дедупликация и инвалидация после смены профиля.
func (a *AdaptiveSession) PublishActionRequired(target, reason, ruleID string, actions []string, ttlMS int64, revision string) bool {
	if a == nil || a.owner == nil || a.owner.bus == nil || target == "" {
		return false
	}
	now := a.now()
	if revision == "" {
		revision = a.PolicyRevision()
	}
	key := "flowproxy|" + a.networkID() + "|" + target + "|" + reason + "|" + ruleID + "|" + revision
	a.actionMu.Lock()
	if a.actionEvents == nil {
		a.actionEvents = make(map[string]time.Time)
	}
	if prev, ok := a.actionEvents[key]; ok && now.Sub(prev) < actionEventDedup {
		a.actionMu.Unlock()
		return false
	}
	a.actionEvents[key] = now
	a.actionMu.Unlock()
	if len(actions) == 0 {
		actions = []string{actionChangeProfile, actionIgnore}
	}
	if ttlMS <= 0 {
		ttlMS = qualityActionTTL.Milliseconds()
	}
	a.owner.bus.Publish("routing.action_required", map[string]any{
		"target": target, "reason": reason, "rule_id": ruleID, "blocked_by": ruleID,
		"actions": actions, "allowed_actions": actions, "ttl_ms": ttlMS,
		"policy_revision": revision, "generation": a.Epoch(),
		"network_id": a.networkID(), "source": "flowproxy",
	})
	return true
}

// actionSoftAllowed — почему одноразовое разрешение недопустимо (пустая
// строка — мягкое ограничение, альтернатива proxy разрешена политикой).
func (a *AdaptiveSession) actionSoftAllowed(host string, port int, udp bool) string {
	if !a.armed.Load() {
		return "сессия не готова: relay не смонтирован"
	}
	if !a.policy.ProxyAllowed || a.mainOutboundIsDirect() {
		return "альтернативный путь (proxy) запрещён политикой"
	}
	if !a.policy.DirectAllowed {
		return "прямой путь запрещён политикой (VPN-only)"
	}
	if !effectiveBool(a.switches(), automation.SwitchSelectPath) {
		return "ручной режим: выбор пути отключён (select_path=false)"
	}
	if !effectiveBool(a.switches(), automation.SwitchPassive) {
		return "пассивные наблюдения отключены (passive=false)"
	}
	target := net.JoinHostPort(host, strconv.Itoa(port))
	dec, _, hasPolicy := a.policyDecisionReserve(target, "", 0, udp, false)
	if hasPolicy {
		if dec.Primary == "" || !slices.Contains(dec.Allowed, "proxy") {
			return "альтернативный путь (proxy) запрещён политикой профиля"
		}
	}
	path, _, err := a.route(target, udp)
	if err != nil {
		return "некорректное назначение токена"
	}
	if path == "block" {
		return "строгий запрет (block) не обходится одноразовым разрешением"
	}
	return ""
}

// publishActionRequired — публикация routing.action_required для
// деградации direct: дедупликация 10 минут по сети/назначению/причине; для
// мягкого ограничения выпускается одноразовый токен (повторно существующий
// pending переиспользуется, а не плодится).
func (a *AdaptiveSession) publishActionRequired(ev quality.Event, now time.Time, blocked, corr, oldDecision, newDecision string) bool {
	if a == nil || a.owner == nil || a.owner.bus == nil {
		return false
	}
	host := normalizeActionHost(ev.Key.Host)
	port := ev.Key.Port
	udp := ev.Key.Protocol == "udp"
	reason := reasonQualityDegraded
	dedup := reason + "|" + a.networkID() + "|" + host + ":" + strconv.Itoa(port) + "|" + ev.Key.Protocol + "|" + ev.Reason
	strictWhy := a.actionSoftAllowed(host, port, udp)

	a.actionMu.Lock()
	if a.actionTokens == nil {
		a.actionTokens = make(map[string]*routeActionToken)
	}
	if a.actionEvents == nil {
		a.actionEvents = make(map[string]time.Time)
	}
	a.purgeActionsLocked(now)
	if prev, ok := a.actionEvents[dedup]; ok && now.Sub(prev) < actionEventDedup {
		a.actionMu.Unlock()
		return false
	}
	for k, ts := range a.actionEvents {
		if now.Sub(ts) >= actionEventDedup {
			delete(a.actionEvents, k)
		}
	}
	a.actionEvents[dedup] = now

	actions := []string{actionChangeProfile, actionIgnore}
	extra := map[string]any{
		"blocked_by":      blocked,
		"ttl_ms":          qualityActionTTL.Milliseconds(),
		"ttl_s":           int(qualityActionTTL / time.Second),
		"policy_revision": a.PolicyRevision(),
		"generation":      a.Epoch(),
	}
	if strictWhy == "" {
		var existing *routeActionToken
		for _, rec := range a.actionTokens {
			if rec.State == tokenStatePending && rec.Host == host && rec.Port == port && rec.UDP == udp &&
				rec.Reason == reason && rec.PolicyRevision == a.PolicyRevision() &&
				rec.Network == a.networkID() && rec.Generation == a.Epoch() {
				existing = rec
				break
			}
		}
		if existing == nil {
			if tok, err := newActionToken(); err == nil {
				existing = &routeActionToken{
					Token: tok, Scope: actionScope(host, port, udp),
					Host: host, Port: port, UDP: udp, Reason: reason,
					AllowedActions: []string{actionAllowOnce, actionChangeProfile, actionIgnore},
					PolicyRevision: a.PolicyRevision(), Network: a.networkID(),
					Generation: a.Epoch(), ExpiresAt: now.Add(actionTokenTTL),
					State: tokenStatePending,
				}
				a.actionTokens[tok] = existing
			}
		}
		if existing != nil {
			actions = []string{actionAllowOnce, actionChangeProfile, actionIgnore}
			extra["token"] = existing.Token
			extra["expires_at_ms"] = existing.ExpiresAt.UnixMilli()
		}
	}
	if strictWhy != "" {
		extra["strict_reason"] = strictWhy
	}
	extra["allowed_actions"] = actions
	a.actionMu.Unlock()

	data := a.qualityEventData("routing.action_required", reason, corr, oldDecision, newDecision, ev, now, extra)
	a.owner.bus.Publish("routing.action_required", data)
	return true
}

// hasAllowOnce reports a pending one-time allowance without consuming it.
func (a *AdaptiveSession) hasAllowOnce(target string, udp bool) bool {
	if a == nil || a.owner == nil || !a.armed.Load() {
		return false
	}
	host, portStr, err := net.SplitHostPort(target)
	if err != nil {
		return false
	}
	port, err := strconv.Atoi(portStr)
	if err != nil {
		return false
	}
	if !a.policy.ProxyAllowed || a.mainOutboundIsDirect() || !a.policy.DirectAllowed ||
		!effectiveBool(a.switches(), automation.SwitchSelectPath) ||
		!effectiveBool(a.switches(), automation.SwitchPassive) {
		return false
	}
	host = normalizeActionHost(host)
	now := a.now()
	a.actionMu.Lock()
	defer a.actionMu.Unlock()
	for _, al := range a.actionAllow {
		if al.Host != host || al.Port != port || al.UDP != udp {
			continue
		}
		if now.After(al.ExpiresAt) || al.PolicyRevision != a.PolicyRevision() ||
			al.Network != a.networkID() || al.Generation != a.Epoch() {
			continue
		}
		return true
	}
	return false
}

// consumeAllowOnce атомарно потребляет одноразовое разрешение для target
// (вызывается из Plan при первом новом решении direct). Если соединение не
// состоялось, разрешение всё равно считается использованным: потребление
// происходит в момент выдачи решения.
func (a *AdaptiveSession) consumeAllowOnce(target string, udp bool) bool {
	return a.consumeAllowOnceFlow(0, target, udp)
}

// consumeAllowOnceFlow consumes a one-time allowance and records it for the
// planning flow so pre-dial authorization can still accept the selected proxy
// retry. The record is cleared by ReleaseFlow/invalidateActions.
func (a *AdaptiveSession) consumeAllowOnceFlow(flowID uint64, target string, udp bool) bool {
	if a == nil || a.owner == nil || !a.armed.Load() {
		return false
	}
	host, portStr, err := net.SplitHostPort(target)
	if err != nil {
		return false
	}
	port, err := strconv.Atoi(portStr)
	if err != nil {
		return false
	}
	if !a.policy.ProxyAllowed || a.mainOutboundIsDirect() || !a.policy.DirectAllowed ||
		!effectiveBool(a.switches(), automation.SwitchSelectPath) ||
		!effectiveBool(a.switches(), automation.SwitchPassive) {
		return false
	}
	host = normalizeActionHost(host)
	now := a.now()
	a.actionMu.Lock()
	defer a.actionMu.Unlock()
	a.purgeActionsLocked(now)
	for i, al := range a.actionAllow {
		if al.Host != host || al.Port != port || al.UDP != udp {
			continue
		}
		a.actionAllow = append(a.actionAllow[:i], a.actionAllow[i+1:]...)
		if flowID != 0 {
			if a.actionFlow == nil {
				a.actionFlow = map[uint64]routeAllowance{}
			}
			a.actionFlow[flowID] = al
		}
		return true
	}
	return false
}

// hasFlowAllowOnce revalidates a consumed allowance for a pending flow.
func (a *AdaptiveSession) hasFlowAllowOnce(flowID uint64, target string, udp bool) bool {
	if a == nil || flowID == 0 || !a.armed.Load() {
		return false
	}
	host, portStr, err := net.SplitHostPort(target)
	if err != nil {
		return false
	}
	port, err := strconv.Atoi(portStr)
	if err != nil {
		return false
	}
	host = normalizeActionHost(host)
	now := a.now()
	a.actionMu.Lock()
	defer a.actionMu.Unlock()
	al, ok := a.actionFlow[flowID]
	if !ok || al.Host != host || al.Port != port || al.UDP != udp {
		return false
	}
	if now.After(al.ExpiresAt) || al.PolicyRevision != a.PolicyRevision() ||
		al.Network != a.networkID() || al.Generation != a.Epoch() {
		delete(a.actionFlow, flowID)
		return false
	}
	return a.policy.ProxyAllowed && !a.mainOutboundIsDirect() && a.policy.DirectAllowed &&
		effectiveBool(a.switches(), automation.SwitchSelectPath) &&
		effectiveBool(a.switches(), automation.SwitchPassive)
}

// releaseFlowAllowance drops a flow-scoped consumed allowance record.
func (a *AdaptiveSession) releaseFlowAllowance(flowID uint64) {
	if a == nil || flowID == 0 {
		return
	}
	a.actionMu.Lock()
	delete(a.actionFlow, flowID)
	a.actionMu.Unlock()
}

// prepareActionToken проверяет токен и действие без погашения; ошибки —
// INVALID_PARAMS с понятной причиной.
func (a *AdaptiveSession) prepareActionToken(token, action string, now time.Time) (*routeActionToken, *protocol.Error) {
	a.actionMu.Lock()
	rec := a.actionTokens[token]
	if rec == nil {
		a.actionMu.Unlock()
		return nil, protocol.InvalidParams("токен не найден")
	}
	if now.After(rec.ExpiresAt) {
		delete(a.actionTokens, token)
		a.actionMu.Unlock()
		return nil, protocol.InvalidParams("токен истёк")
	}
	if rec.State != tokenStatePending {
		state := rec.State
		a.actionMu.Unlock()
		switch state {
		case tokenStateConsumed:
			return nil, protocol.InvalidParams("токен уже погашен")
		case tokenStateIgnored:
			return nil, protocol.InvalidParams("токен отклонён (ignore)")
		case tokenStateCancelled:
			return nil, protocol.InvalidParams("токен отменён: изменились политика, профиль или сеть")
		}
		return nil, protocol.InvalidParams("токен недействителен")
	}
	cp := *rec
	a.actionMu.Unlock()
	if cp.PolicyRevision != a.PolicyRevision() || cp.Network != a.networkID() || cp.Generation != a.Epoch() {
		a.markActionToken(token, tokenStateCancelled, now)
		return nil, protocol.InvalidParams("токен устарел: изменилась политика, сеть или поколение")
	}
	if !actionContains(cp.AllowedActions, action) {
		return nil, protocol.InvalidParams("действие не разрешено для токена: " + action)
	}
	if action == actionAllowOnce {
		if why := a.actionSoftAllowed(cp.Host, cp.Port, cp.UDP); why != "" {
			return nil, protocol.InvalidParams(why)
		}
	}
	return &cp, nil
}

func (a *AdaptiveSession) markActionToken(token, state string, now time.Time) *protocol.Error {
	a.actionMu.Lock()
	defer a.actionMu.Unlock()
	rec := a.actionTokens[token]
	if rec == nil || now.After(rec.ExpiresAt) || rec.State != tokenStatePending {
		return protocol.InvalidParams("токен уже погашен или истёк")
	}
	if rec.PolicyRevision != a.PolicyRevision() || rec.Network != a.networkID() || rec.Generation != a.Epoch() {
		rec.State = tokenStateCancelled
		return protocol.InvalidParams("токен устарел: изменилась политика, сеть или поколение")
	}
	rec.State = state
	return nil
}

// acceptAllowOnce погашает токен и записывает одноразовое разрешение.
func (a *AdaptiveSession) acceptAllowOnce(token string, now time.Time) *protocol.Error {
	a.actionMu.Lock()
	defer a.actionMu.Unlock()
	rec := a.actionTokens[token]
	if rec == nil || now.After(rec.ExpiresAt) || rec.State != tokenStatePending {
		return protocol.InvalidParams("токен уже погашен или истёк")
	}
	if rec.PolicyRevision != a.PolicyRevision() || rec.Network != a.networkID() || rec.Generation != a.Epoch() {
		rec.State = tokenStateCancelled
		return protocol.InvalidParams("токен устарел: изменилась политика, сеть или поколение")
	}
	rec.State = tokenStateConsumed
	a.actionAllow = append(a.actionAllow, routeAllowance{
		Host: rec.Host, Port: rec.Port, UDP: rec.UDP,
		PolicyRevision: rec.PolicyRevision, Network: rec.Network,
		Generation: rec.Generation, ExpiresAt: rec.ExpiresAt,
	})
	return nil
}

// handleRoutingRespond — подтверждение routing.action_required:
// allow_once (одноразовое разрешение proxy для одного нового потока),
// change_profile (settings.patch и аннулирование токенов), ignore.
func (s *Server) handleRoutingRespond(params map[string]any) (map[string]any, *protocol.Error) {
	id, _ := params["operation_id"].(string)
	action, _ := params["action"].(string)
	token, _ := params["token"].(string)
	if id == "" {
		return nil, protocol.InvalidParams("нужен operation_id")
	}
	switch action {
	case actionAllowOnce, actionIgnore:
		if token == "" {
			return nil, protocol.InvalidParams("нужен token")
		}
		if _, hasPatch := params["patch"]; hasPatch {
			return nil, protocol.InvalidParams("patch допустим только для change_profile")
		}
		return s.respondActionToken(id, token, action, params)
	case actionChangeProfile:
		return s.respondChangeProfile(id, token, params)
	default:
		return nil, protocol.InvalidParams("action: допустимо allow_once|change_profile|ignore")
	}
}

func (s *Server) respondActionToken(id, token, action string, params map[string]any) (map[string]any, *protocol.Error) {
	s.operationMu.Lock()
	defer s.operationMu.Unlock()
	digest := operations.Fingerprint(params)
	if result, perr := s.checkPriorOperation(id, "routing.respond", digest); perr != nil {
		return nil, perr
	} else if result != nil {
		return result, nil
	}
	a := s.liveReach.Load()
	if a == nil {
		return nil, protocol.InvalidParams("нет активной адаптивной сессии")
	}
	now := a.now()
	rec, perr := a.prepareActionToken(token, action, now)
	if perr != nil {
		return nil, perr
	}
	entry := map[string]any{"operation_id": id, "method": "routing.respond", "digest": digest, "status": "pending"}
	if err := s.journal.Append(entry); err != nil {
		return nil, protocol.InternalError("фиксация намерения подтверждения")
	}
	status := "accepted"
	switch action {
	case actionAllowOnce:
		if perr := a.acceptAllowOnce(token, now); perr != nil {
			return nil, perr
		}
	default:
		status = "ignored"
		if perr := a.markActionToken(token, tokenStateIgnored, now); perr != nil {
			return nil, perr
		}
	}
	result := map[string]any{
		"operation_id":  id,
		"action":        action,
		"status":        status,
		"scope":         rec.Scope,
		"expires_at_ms": rec.ExpiresAt.UnixMilli(),
	}
	entry["status"] = "completed"
	entry["result"] = result
	if err := s.journal.Append(entry); err != nil {
		return nil, protocol.NewError(protocol.KindOutcomeUnknown, "итог подтверждения требует сверки")
	}
	return result, nil
}

func actionRevParam(params map[string]any) (int64, bool) {
	switch v := params["expected_config_rev"].(type) {
	case json.Number:
		n, err := v.Int64()
		return n, err == nil
	case int:
		return int64(v), true
	case int64:
		return v, true
	case float64:
		if v == float64(int64(v)) {
			return int64(v), true
		}
	}
	return 0, false
}

func (s *Server) respondChangeProfile(id, token string, params map[string]any) (map[string]any, *protocol.Error) {
	patch, _ := params["patch"].(map[string]any)
	expected, revOK := actionRevParam(params)
	if len(patch) == 0 || !revOK {
		return nil, protocol.InvalidParams("change_profile: нужны patch и expected_config_rev")
	}
	for k, v := range patch {
		if err := validatePatchField(k, v); err != nil {
			return nil, protocol.InvalidParams(err.Error())
		}
	}
	s.operationMu.Lock()
	defer s.operationMu.Unlock()
	digest := operations.Fingerprint(params)
	if result, perr := s.checkPriorOperation(id, "routing.respond", digest); perr != nil {
		return nil, perr
	} else if result != nil {
		return result, nil
	}
	scope := ""
	var expiresMs int64
	if token != "" {
		if a := s.liveReach.Load(); a != nil {
			a.actionMu.Lock()
			if rec := a.actionTokens[token]; rec != nil {
				scope = rec.Scope
				expiresMs = rec.ExpiresAt.UnixMilli()
			}
			a.actionMu.Unlock()
		}
	}
	wrap := func(rev int) map[string]any {
		return map[string]any{
			"operation_id":  id,
			"action":        actionChangeProfile,
			"status":        "applied",
			"scope":         scope,
			"expires_at_ms": expiresMs,
			"config_rev":    rev,
		}
	}
	return s.applySettingsPatch(id, "routing.respond", digest, patch, expected, wrap)
}
