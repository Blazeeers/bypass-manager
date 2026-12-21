package daemon

import (
	"encoding/hex"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/domain/automation"
	"github.com/Blazeeers/bypass-manager/internal/domain/quality"
	"github.com/Blazeeers/bypass-manager/internal/kernel"
	"github.com/Blazeeers/bypass-manager/internal/protocol"
)

func softActionSession(t *testing.T, overrides map[string]any) (*Server, *AdaptiveSession, *fakeQualityClock, *kernel.Subscription) {
	t.Helper()
	base := time.Unix(degradeBaseUnix, 0).UTC()
	clk := newFakeQualityClock(base)
	s, a := degradeSession(t, degradeAuto(t, overrides), clk.now, false)
	sub, err := s.bus.Subscribe(s.bus.LatestSeq(), 256)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.bus.Unsubscribe(sub) })
	return s, a, clk, sub
}

func degradeForAction(t *testing.T, a *AdaptiveSession, clk *fakeQualityClock, sub *kernel.Subscription, target string) map[string]any {
	t.Helper()
	key := directQualityKey(t, a, target)
	warmAndDegradeDirect(t, clk, a, key)
	actions := eventsOfType(busEvents(sub), "routing.action_required")
	if len(actions) != 1 {
		t.Fatalf("routing.action_required = %d, хотим 1", len(actions))
	}
	if _, ok := actions[0]["token"].(string); !ok {
		t.Fatalf("в событии нет token: %#v", actions[0])
	}
	return actions[0]
}

func pendingActionTokens(a *AdaptiveSession) int {
	a.actionMu.Lock()
	defer a.actionMu.Unlock()
	n := 0
	for _, rec := range a.actionTokens {
		if rec.State == tokenStatePending {
			n++
		}
	}
	return n
}

// TestRoutingActionRequiredTokenAndAllowOnce — событие содержит token,
// policy_revision, generation, ttl_ms=120000; allow_once погашает токен и
// даёт ровно одному следующему Plan proxy [proxy] с reason
// action_required_allow_once, второй новый поток снова direct.
func TestRoutingActionRequiredTokenAndAllowOnce(t *testing.T) {
	s, a, clk, sub := softActionSession(t, map[string]any{"switch_node": false})
	target := "soft.example:443"
	act := degradeForAction(t, a, clk, sub, target)
	token := eventString(t, act, "token")
	raw, err := hex.DecodeString(token)
	if err != nil || len(raw) != 32 {
		t.Fatalf("token %q не 32-байтовый hex: %v", token, err)
	}
	if eventString(t, act, "scope") != "adaptive" || eventString(t, act, "reason") != reasonQualityDegraded {
		t.Fatalf("шапка action_required = %#v", act)
	}
	if eventString(t, act, "policy_revision") != a.PolicyRevision() {
		t.Fatalf("policy_revision = %v, хотим %q", act["policy_revision"], a.PolicyRevision())
	}
	if gen, ok := act["generation"].(uint64); !ok || gen != a.Epoch() {
		t.Fatalf("generation = %#v, хотим %d", act["generation"], a.Epoch())
	}
	if ttl, _ := act["ttl_ms"].(int64); ttl != int64(qualityActionTTL/time.Millisecond) {
		t.Fatalf("ttl_ms = %#v, хотим %d", act["ttl_ms"], qualityActionTTL/time.Millisecond)
	}
	wantExp := clk.now().Add(qualityActionTTL).UnixMilli()
	if exp, _ := act["expires_at_ms"].(int64); exp != wantExp {
		t.Fatalf("expires_at_ms = %#v, хотим %d", act["expires_at_ms"], wantExp)
	}
	if list, _ := act["allowed_actions"].([]string); !reflect.DeepEqual(list, []string{actionAllowOnce, actionChangeProfile, actionIgnore}) {
		t.Fatalf("allowed_actions = %#v", act["allowed_actions"])
	}
	if pendingActionTokens(a) != 1 {
		t.Fatalf("pending-токенов = %d, хотим 1", pendingActionTokens(a))
	}
	a.actionMu.Lock()
	rec := a.actionTokens[token]
	a.actionMu.Unlock()
	if rec == nil || rec.State != tokenStatePending || rec.ExpiresAt.UnixMilli() != wantExp ||
		rec.Reason != reasonQualityDegraded || rec.PolicyRevision != a.PolicyRevision() || rec.Generation != a.Epoch() {
		t.Fatalf("pending-запись = %+v", rec)
	}
	if p, _, r := a.Plan(target, false); p != "direct" || r == actionReasonAllow {
		t.Fatalf("до allow_once: primary=%q reason=%q, хотим direct", p, r)
	}

	out, perr := s.dispatch("routing.respond", map[string]any{
		"operation_id": "op-allow-1", "token": token, "action": actionAllowOnce,
	})
	if perr != nil {
		t.Fatalf("routing.respond allow_once: %v", perr)
	}
	if out["status"] != "accepted" || out["action"] != actionAllowOnce || out["operation_id"] != "op-allow-1" {
		t.Fatalf("ответ allow_once = %#v", out)
	}
	if out["scope"] != rec.Scope || rec.Scope == "" {
		t.Fatalf("scope = %#v, хотим %q", out["scope"], rec.Scope)
	}
	if exp, _ := out["expires_at_ms"].(int64); exp != wantExp {
		t.Fatalf("expires_at_ms ответа = %#v, хотим %d", out["expires_at_ms"], wantExp)
	}
	if pendingActionTokens(a) != 0 {
		t.Fatalf("токен не погашен: pending=%d", pendingActionTokens(a))
	}

	primary, allowed, reason := a.Plan(target, false)
	if primary != "proxy" || !reflect.DeepEqual(allowed, []string{"proxy"}) || reason != actionReasonAllow {
		t.Fatalf("первый Plan после allow_once: primary=%q allowed=%v reason=%q, хотим proxy [proxy] %s",
			primary, allowed, reason, actionReasonAllow)
	}
	primary, allowed, reason = a.Plan(target, false)
	if primary != "direct" || reason == actionReasonAllow {
		t.Fatalf("второй Plan после allow_once: primary=%q allowed=%v reason=%q, хотим direct", primary, allowed, reason)
	}
}

// TestRoutingRespondIdempotentOperation — повтор с тем же operation_id и
// телом возвращает прежний результат и не добавляет второе разрешение; с
// другим телом — OPERATION_CONFLICT.
func TestRoutingRespondIdempotentOperation(t *testing.T) {
	s, a, clk, sub := softActionSession(t, map[string]any{"switch_node": false})
	target := "soft.example:443"
	act := degradeForAction(t, a, clk, sub, target)
	token := eventString(t, act, "token")
	params := map[string]any{"operation_id": "op-idem", "token": token, "action": actionAllowOnce}
	out1, perr := s.dispatch("routing.respond", params)
	if perr != nil {
		t.Fatalf("проигрыш первого вызова: %v", perr)
	}
	out2, perr := s.dispatch("routing.respond", params)
	if perr != nil {
		t.Fatalf("повтор operation_id: %v", perr)
	}
	b1, _ := json.Marshal(out1)
	b2, _ := json.Marshal(out2)
	if string(b1) != string(b2) {
		t.Fatalf("повтор вернул %s, прежний %s", b2, b1)
	}
	_, perr = s.dispatch("routing.respond", map[string]any{"operation_id": "op-idem", "token": token, "action": actionIgnore})
	if perr == nil || perr.Kind != protocol.KindOperationConflict {
		t.Fatalf("иное тело с тем же operation_id: %v, хотим OPERATION_CONFLICT", perr)
	}
	if p, _, r := a.Plan(target, false); p != "proxy" || r != actionReasonAllow {
		t.Fatalf("первый Plan: primary=%q reason=%q, хотим proxy %s", p, r, actionReasonAllow)
	}
	if p, _, r := a.Plan(target, false); p != "direct" || r == actionReasonAllow {
		t.Fatalf("повтор не должен добавлять разрешение: primary=%q reason=%q", p, r)
	}
}

// TestRoutingActionRequiredDedup10MinAndPurge — дедупликация 10 минут по
// сети/назначению/причине: повторное событие не публикуется и не плодит
// токены; после окна выпускается новый токен, истёкшие вычищаются.
func TestRoutingActionRequiredDedup10MinAndPurge(t *testing.T) {
	_, a, clk, sub := softActionSession(t, map[string]any{"switch_node": false})
	target := "soft.example:443"
	act := degradeForAction(t, a, clk, sub, target)
	oldToken := eventString(t, act, "token")
	classifierReason := eventString(t, act, "classifier_reason")
	qk, ok := a.qualityKey(target, "direct", false)
	if !ok {
		t.Fatal("не удалось построить quality.Key")
	}
	ev := quality.Event{Key: qk, Reason: classifierReason, Direction: quality.DirDownload, State: quality.StateDegraded}
	now := clk.now()
	if published := a.publishActionRequired(ev, now.Add(time.Second), "switch_node_off", "corr", "direct", "direct"); published {
		t.Fatal("повтор внутри 10 минут опубликовал routing.action_required")
	}
	if got := eventsOfType(busEvents(sub), "routing.action_required"); len(got) != 0 {
		t.Fatalf("повтор внутри окна дал события: %v", got)
	}
	if pendingActionTokens(a) != 1 {
		t.Fatalf("повтор наплодил токены: pending=%d", pendingActionTokens(a))
	}
	later := now.Add(actionEventDedup + time.Second)
	clk.set(later)
	if published := a.publishActionRequired(ev, later, "switch_node_off", "corr2", "direct", "direct"); !published {
		t.Fatal("после окна дедупликации событие не опубликовано")
	}
	got := eventsOfType(busEvents(sub), "routing.action_required")
	if len(got) != 1 {
		t.Fatalf("после окна событий = %d, хотим 1", len(got))
	}
	newToken := eventString(t, got[0], "token")
	if newToken == oldToken {
		t.Fatalf("токен не обновлён после окна: %q", newToken)
	}
	if pendingActionTokens(a) != 1 {
		t.Fatalf("pending после очистки = %d, хотим 1", pendingActionTokens(a))
	}
	a.actionMu.Lock()
	_, oldAlive := a.actionTokens[oldToken]
	a.actionMu.Unlock()
	if oldAlive {
		t.Fatal("истёкший токен не вычищен")
	}
	if exp, _ := got[0]["expires_at_ms"].(int64); exp != later.Add(qualityActionTTL).UnixMilli() {
		t.Fatalf("expires_at_ms нового токена = %#v", got[0]["expires_at_ms"])
	}
}

// TestRoutingRespondExpiredToken — истёкший токен отклоняется.
func TestRoutingRespondExpiredToken(t *testing.T) {
	s, a, clk, sub := softActionSession(t, map[string]any{"switch_node": false})
	target := "soft.example:443"
	act := degradeForAction(t, a, clk, sub, target)
	token := eventString(t, act, "token")
	clk.set(clk.now().Add(qualityActionTTL + time.Second))
	_, perr := s.dispatch("routing.respond", map[string]any{"operation_id": "op-exp", "token": token, "action": actionAllowOnce})
	if perr == nil || perr.Kind != protocol.KindInvalidParams || !strings.Contains(perr.Message, "истёк") {
		t.Fatalf("истёкший токен: %v, хотим INVALID_PARAMS истёк", perr)
	}
	if p, _, r := a.Plan(target, false); p != "direct" || r == actionReasonAllow {
		t.Fatalf("после истёкшего токена Plan: primary=%q reason=%q", p, r)
	}
}

// TestRoutingRespondRevisionAndEpochInvalidation — смена policyRevision,
// generation или сети аннулирует токены и одноразовые разрешения.
func TestRoutingRespondRevisionAndEpochInvalidation(t *testing.T) {
	t.Run("generation", func(t *testing.T) {
		s, a, clk, sub := softActionSession(t, map[string]any{"switch_node": false})
		act := degradeForAction(t, a, clk, sub, "soft.example:443")
		token := eventString(t, act, "token")
		a.epoch.Add(1)
		_, perr := s.dispatch("routing.respond", map[string]any{"operation_id": "op-gen", "token": token, "action": actionAllowOnce})
		if perr == nil || perr.Kind != protocol.KindInvalidParams || !strings.Contains(perr.Message, "устарел") {
			t.Fatalf("смена generation: %v, хотим INVALID_PARAMS устарел", perr)
		}
		a.actionMu.Lock()
		state := a.actionTokens[token].State
		a.actionMu.Unlock()
		if state != tokenStateCancelled {
			t.Fatalf("состояние токена = %q, хотим cancelled", state)
		}
	})
	t.Run("policy_revision", func(t *testing.T) {
		s, a, clk, sub := softActionSession(t, map[string]any{"switch_node": false})
		act := degradeForAction(t, a, clk, sub, "soft.example:443")
		token := eventString(t, act, "token")
		a.policyID += "|changed"
		_, perr := s.dispatch("routing.respond", map[string]any{"operation_id": "op-pol", "token": token, "action": actionAllowOnce})
		if perr == nil || perr.Kind != protocol.KindInvalidParams || !strings.Contains(perr.Message, "устарел") {
			t.Fatalf("смена policyRevision: %v, хотим INVALID_PARAMS устарел", perr)
		}
	})
	t.Run("allowance_generation", func(t *testing.T) {
		s, a, clk, sub := softActionSession(t, map[string]any{"switch_node": false})
		target := "soft.example:443"
		act := degradeForAction(t, a, clk, sub, target)
		token := eventString(t, act, "token")
		if _, perr := s.dispatch("routing.respond", map[string]any{"operation_id": "op-ag", "token": token, "action": actionAllowOnce}); perr != nil {
			t.Fatalf("allow_once: %v", perr)
		}
		a.epoch.Add(1)
		if p, _, r := a.Plan(target, false); p != "direct" || r == actionReasonAllow {
			t.Fatalf("разрешение пережило смену generation: primary=%q reason=%q", p, r)
		}
	})
	t.Run("allowance_network", func(t *testing.T) {
		s, a, clk, sub := softActionSession(t, map[string]any{"switch_node": false})
		target := "soft.example:443"
		act := degradeForAction(t, a, clk, sub, target)
		token := eventString(t, act, "token")
		if _, perr := s.dispatch("routing.respond", map[string]any{"operation_id": "op-an", "token": token, "action": actionAllowOnce}); perr != nil {
			t.Fatalf("allow_once: %v", perr)
		}
		a.network.Store("another-network")
		if p, _, r := a.Plan(target, false); p != "direct" || r == actionReasonAllow {
			t.Fatalf("разрешение пережило смену сети: primary=%q reason=%q", p, r)
		}
	})
}

// TestRoutingRespondAllowOnceRejectsStrict — одноразовое разрешение только
// для мягкого ограничения: VPN-only, запрет proxy, block и manual
// (select_path=false) отклоняются с понятным текстом.
func TestRoutingRespondAllowOnceRejectsStrict(t *testing.T) {
	cases := []struct {
		name string
		edit func(a *AdaptiveSession)
		want string
	}{
		{"vpn_only", func(a *AdaptiveSession) { a.policy.DirectAllowed = false }, "VPN-only"},
		{"proxy_forbidden", func(a *AdaptiveSession) { a.policy.ProxyAllowed = false }, "proxy"},
		{"block", func(a *AdaptiveSession) {
			a.auto.DefaultPath = automation.PathBlock
			a.effective[automation.SwitchUnknownDestinations] = automation.State{Desired: automation.UnknownDefaultPath, Effective: automation.UnknownDefaultPath, Reason: "test"}
		}, "block"},
		{"manual_select_path_off", func(a *AdaptiveSession) {
			a.effective[automation.SwitchSelectPath] = automation.State{Desired: false, Effective: false, Reason: "manual"}
		}, "select_path"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, a, clk, sub := softActionSession(t, map[string]any{"switch_node": false})
			act := degradeForAction(t, a, clk, sub, "soft.example:443")
			token := eventString(t, act, "token")
			tc.edit(a)
			_, perr := s.dispatch("routing.respond", map[string]any{"operation_id": "op-strict", "token": token, "action": actionAllowOnce})
			if perr == nil || perr.Kind != protocol.KindInvalidParams || !strings.Contains(perr.Message, tc.want) {
				t.Fatalf("allow_once при %s: %v, хотим INVALID_PARAMS с %q", tc.name, perr, tc.want)
			}
			if pendingActionTokens(a) != 1 {
				t.Fatalf("отклонённый allow_once погасил токен: pending=%d", pendingActionTokens(a))
			}
		})
	}
}

// TestRoutingStrictEventHasNoToken — строгое ограничение (proxy запрещён)
// публикует action_required без одноразового токена.
func TestRoutingStrictEventHasNoToken(t *testing.T) {
	base := time.Unix(degradeBaseUnix, 0).UTC()
	clk := newFakeQualityClock(base)
	s, a := degradeSession(t, degradeAuto(t, map[string]any{"switch_node": false}), clk.now, false)
	sub, err := s.bus.Subscribe(s.bus.LatestSeq(), 256)
	if err != nil {
		t.Fatal(err)
	}
	defer s.bus.Unsubscribe(sub)
	a.policy.ProxyAllowed = false
	key := directQualityKey(t, a, "strict.example:443")
	warmAndDegradeDirect(t, clk, a, key)
	actions := eventsOfType(busEvents(sub), "routing.action_required")
	if len(actions) != 1 {
		t.Fatalf("routing.action_required = %d, хотим 1", len(actions))
	}
	if _, has := actions[0]["token"]; has {
		t.Fatalf("строгое ограничение получило token: %#v", actions[0])
	}
	if list, _ := actions[0]["allowed_actions"].([]string); !reflect.DeepEqual(list, []string{actionChangeProfile, actionIgnore}) {
		t.Fatalf("strict allowed_actions = %#v", actions[0]["allowed_actions"])
	}
	if pendingActionTokens(a) != 0 {
		t.Fatalf("строгое ограничение создало pending-токены: %d", pendingActionTokens(a))
	}
}

// TestRoutingRespondChangeProfile — change_profile применяет патч через
// общую логику settings.patch (expected_config_rev, журнал, wakeRouting),
// возвращает applied+config_rev и аннулирует все pending-токены; повтор
// operation_id идемпотентен.
func TestRoutingRespondChangeProfile(t *testing.T) {
	s, a, clk, sub := softActionSession(t, map[string]any{"switch_node": false})
	act := degradeForAction(t, a, clk, sub, "soft.example:443")
	token := eventString(t, act, "token")
	st, err := s.store.Load()
	if err != nil {
		t.Fatal(err)
	}
	rev := st.Revision
	params := map[string]any{
		"operation_id":        "op-cp",
		"token":               token,
		"action":              actionChangeProfile,
		"patch":               map[string]any{"automation": map[string]any{"preset": "profile", "reset_overrides": true}},
		"expected_config_rev": json.Number(fmt.Sprint(rev)),
	}
	out, perr := s.dispatch("routing.respond", params)
	if perr != nil {
		t.Fatalf("change_profile: %v", perr)
	}
	if out["status"] != "applied" || out["action"] != actionChangeProfile || out["operation_id"] != "op-cp" {
		t.Fatalf("ответ change_profile = %#v", out)
	}
	if fmt.Sprint(out["config_rev"]) != fmt.Sprint(rev+1) {
		t.Fatalf("config_rev = %#v, хотим %d", out["config_rev"], rev+1)
	}
	if out["scope"] == "" {
		t.Fatalf("scope не заполнен из токена: %#v", out)
	}
	saved, err := s.store.Load()
	if err != nil {
		t.Fatal(err)
	}
	auto, _ := saved.Data["automation"].(map[string]any)
	if auto["preset"] != "profile" || saved.Revision != rev+1 {
		t.Fatalf("настройки не применены: automation=%v rev=%d", saved.Data["automation"], saved.Revision)
	}
	// Повтор того же operation_id возвращает прежний результат.
	again, perr := s.dispatch("routing.respond", params)
	ba, _ := json.Marshal(out)
	bb, _ := json.Marshal(again)
	if perr != nil || string(ba) != string(bb) {
		t.Fatalf("повтор change_profile: %s, %v (прежний %s)", bb, perr, ba)
	}
	// Тот же operation_id с другим телом — конфликт.
	other := map[string]any{
		"operation_id":        "op-cp",
		"token":               token,
		"action":              actionChangeProfile,
		"patch":               map[string]any{"automation": map[string]any{"preset": "profile", "reset_overrides": true, "budget": "economy"}},
		"expected_config_rev": json.Number(fmt.Sprint(rev)),
	}
	if _, perr := s.dispatch("routing.respond", other); perr == nil || perr.Kind != protocol.KindOperationConflict {
		t.Fatalf("другой patch с тем же operation_id: %v, хотим OPERATION_CONFLICT", perr)
	}
	// Токен аннулирован сменой настроек.
	_, perr = s.dispatch("routing.respond", map[string]any{"operation_id": "op-after-cp", "token": token, "action": actionAllowOnce})
	if perr == nil || perr.Kind != protocol.KindInvalidParams {
		t.Fatalf("токен после change_profile: %v, хотим INVALID_PARAMS", perr)
	}
	// Устаревшая ревизия отклоняется до записи.
	_, perr = s.dispatch("routing.respond", map[string]any{
		"operation_id": "op-stale", "action": actionChangeProfile,
		"patch": map[string]any{"automation": map[string]any{"preset": "profile", "reset_overrides": true}}, "expected_config_rev": json.Number(fmt.Sprint(rev)),
	})
	if perr == nil || perr.Kind != protocol.KindStaleRevision {
		t.Fatalf("устаревшая ревизия: %v, хотим STALE_REVISION", perr)
	}
}

// TestRoutingRespondIgnore — ignore помечает токен отклонённым; повторный
// allow_once с ним отклоняется, status=ignored.
func TestRoutingRespondIgnore(t *testing.T) {
	s, a, clk, sub := softActionSession(t, map[string]any{"switch_node": false})
	act := degradeForAction(t, a, clk, sub, "soft.example:443")
	token := eventString(t, act, "token")
	out, perr := s.dispatch("routing.respond", map[string]any{"operation_id": "op-ign", "token": token, "action": actionIgnore})
	if perr != nil {
		t.Fatalf("ignore: %v", perr)
	}
	if out["status"] != "ignored" || out["action"] != actionIgnore || out["scope"] == "" {
		t.Fatalf("ответ ignore = %#v", out)
	}
	_, perr = s.dispatch("routing.respond", map[string]any{"operation_id": "op-ign-2", "token": token, "action": actionAllowOnce})
	if perr == nil || perr.Kind != protocol.KindInvalidParams {
		t.Fatalf("allow_once после ignore: %v, хотим INVALID_PARAMS", perr)
	}
}

// TestRoutingRespondConcurrent — параллельные respond не дважды погашают
// токен и не создают два разрешения; параллельный Plan потребляет
// одноразовое разрешение ровно один раз.
func TestRoutingRespondConcurrent(t *testing.T) {
	s, a, clk, sub := softActionSession(t, map[string]any{"switch_node": false})
	target := "soft.example:443"
	act := degradeForAction(t, a, clk, sub, target)
	token := eventString(t, act, "token")
	const n = 8
	var wg sync.WaitGroup
	results := make([]map[string]any, n)
	errs := make([]*protocol.Error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			results[i], errs[i] = s.dispatch("routing.respond", map[string]any{
				"operation_id": fmt.Sprintf("op-conc-%d", i), "token": token, "action": actionAllowOnce,
			})
		}(i)
	}
	wg.Wait()
	okCount := 0
	for i := 0; i < n; i++ {
		if errs[i] == nil {
			okCount++
			if results[i]["status"] != "accepted" {
				t.Fatalf("принятый ответ = %#v", results[i])
			}
		} else if errs[i].Kind != protocol.KindInvalidParams {
			t.Fatalf("проигравший respond: %v", errs[i])
		}
	}
	if okCount != 1 {
		t.Fatalf("успешных allow_once = %d, хотим 1", okCount)
	}

	plans := make([]string, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			primary, allowed, reason := a.Plan(target, false)
			if reason == actionReasonAllow {
				if primary != "proxy" || !reflect.DeepEqual(allowed, []string{"proxy"}) {
					t.Errorf("allow_once Plan: primary=%q allowed=%v", primary, allowed)
				}
			}
			plans[i] = reason
		}(i)
	}
	wg.Wait()
	allow := 0
	for _, r := range plans {
		if r == actionReasonAllow {
			allow++
		}
	}
	if allow != 1 {
		t.Fatalf("Plan с allow_once = %d, хотим 1 (%v)", allow, plans)
	}
}

// TestRoutingRespondBadToken — чужой/мусорный/пустой токен отклоняется.
func TestRoutingRespondBadToken(t *testing.T) {
	s, a, clk, sub := softActionSession(t, map[string]any{"switch_node": false})
	degradeForAction(t, a, clk, sub, "soft.example:443")
	for _, token := range []string{"deadbeef", strings.Repeat("0", 64), ""} {
		params := map[string]any{"operation_id": "op-bad-" + token, "action": actionAllowOnce}
		if token != "" {
			params["token"] = token
		}
		_, perr := s.dispatch("routing.respond", params)
		if perr == nil || perr.Kind != protocol.KindInvalidParams {
			t.Fatalf("токен %q: %v, хотим INVALID_PARAMS", token, perr)
		}
	}
	// Токен другой сессии/сервера не подходит.
	_, a2, clk2, sub2 := softActionSession(t, map[string]any{"switch_node": false})
	act2 := degradeForAction(t, a2, clk2, sub2, "other.example:443")
	foreign := eventString(t, act2, "token")
	_, perr := s.dispatch("routing.respond", map[string]any{"operation_id": "op-foreign", "token": foreign, "action": actionAllowOnce})
	if perr == nil || perr.Kind != protocol.KindInvalidParams {
		t.Fatalf("чужой токен: %v, хотим INVALID_PARAMS", perr)
	}
	if pendingActionTokens(a) != 1 {
		t.Fatalf("чужие вызовы тронули pending-токены: %d", pendingActionTokens(a))
	}
}
