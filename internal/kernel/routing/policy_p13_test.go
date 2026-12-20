package routing

import (
	"testing"

	drouting "github.com/Blazeeers/bypass-manager/internal/domain/routing"
)

// P1.3: тумблер zapret (расширение), self-heal, эскалация.
// Бюджеты с «свежими» метками самолечения — через withHealFresh;
// тестируемые метки задаются явно.

func zapretOffLayer() drouting.Layers {
	return drouting.Layers{ZapretOff: []drouting.Override{
		{Domain: "youtube.com", Path: drouting.PathProxy, Source: drouting.SourceZapretOff, AtMS: testNow},
	}}
}

func escalationLayer() drouting.Layers {
	return drouting.Layers{Escalation: []drouting.Override{
		{Domain: "youtube.com", Path: drouting.PathProxy, Source: drouting.SourceEscalation, AtMS: testNow},
	}}
}

func hasAction(actions []Action, kind ActionKind, reason string) bool {
	for _, a := range actions {
		if a.Kind == kind && a.Reason == reason {
			return true
		}
	}
	return false
}

func TestPolicyZapretToggle(t *testing.T) {
	cases := []struct {
		name       string
		in         Input
		wantStop   bool
		wantEn     []string // цели enable_overrides
		wantRm     bool     // remove_overrides
		wantStart  bool
		wantReconf bool
	}{
		{
			name:     "off + zapret running → stop",
			in:       Input{Settings: Settings{ZapretUserOff: true}, Services: Services{Zapret: true}, Budgets: baseBudgets()},
			wantStop: true,
		},
		{
			name: "off + probe ok → без оверрайда",
			in: Input{Settings: Settings{ZapretUserOff: true, StreamFallback: true}, Services: Services{Zapret: true},
				Health: []Evidence{ev("youtube", "direct", HOK, true)}, Budgets: baseBudgets()},
			wantStop: true,
		},
		{
			name: "off + bad direct → оверрайд zapret_off + reconfigure",
			in: Input{Settings: Settings{ZapretUserOff: true, StreamFallback: true}, Services: Services{Zapret: true},
				Health: []Evidence{ev("youtube", "direct", HBad, true), ev("discord", "direct", HOK, true)}, Budgets: baseBudgets()},
			wantStop: true, wantEn: []string{"youtube"}, wantReconf: true,
		},
		{
			name:     "off + оверрайд уже есть → без повтора",
			in:       Input{Settings: Settings{ZapretUserOff: true, StreamFallback: true}, Services: Services{Zapret: true}, Overrides: zapretOffLayer(), Budgets: baseBudgets()},
			wantStop: true,
		},
		{
			name:   "on + оверрайд есть + zapret не работает → remove+reconfigure+start",
			in:     Input{Services: Services{}, Overrides: zapretOffLayer(), Budgets: withHealFresh(baseBudgets())},
			wantRm: true, wantStart: true, wantReconf: true,
		},
		{
			name:   "on + оверрайд есть + zapret running → без start",
			in:     Input{Services: Services{Zapret: true}, Overrides: zapretOffLayer(), Budgets: withHealFresh(baseBudgets())},
			wantRm: true, wantReconf: true,
		},
		{
			name: "on + оверрайда нет → ничего",
			in:   Input{Services: Services{Zapret: true}, Budgets: baseBudgets()},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			actions := policyZapretToggle(tc.in)
			if got := hasAction(actions, ActServiceStop, "user_off"); got != tc.wantStop {
				t.Errorf("stop = %v, хотим %v (actions=%v)", got, tc.wantStop, actions)
			}
			ens := []string{}
			for _, a := range actions {
				if a.Kind == ActEnableOverrides && a.Source == string(drouting.SourceZapretOff) {
					ens = append(ens, a.Target)
				}
			}
			if len(ens) != len(tc.wantEn) {
				t.Errorf("enable = %v, хотим %v", ens, tc.wantEn)
			}
			for i := range tc.wantEn {
				if i < len(ens) && ens[i] != tc.wantEn[i] {
					t.Errorf("enable цели = %v, хотим %v", ens, tc.wantEn)
				}
			}
			if got := hasAction(actions, ActRemoveOverrides, "user_on"); got != tc.wantRm {
				t.Errorf("remove = %v, хотим %v", got, tc.wantRm)
			}
			if got := hasAction(actions, ActServiceStart, "user_on"); got != tc.wantStart {
				t.Errorf("start = %v, хотим %v", got, tc.wantStart)
			}
			if got := hasAction(actions, ActReconfigureXray, "user_on") || hasAction(actions, ActReconfigureXray, "zapret_off"); got != tc.wantReconf {
				t.Errorf("reconfigure = %v, хотим %v", got, tc.wantReconf)
			}
		})
	}
}

func TestPolicyHeal(t *testing.T) {
	fresh := func(b Budgets) Budgets { return withHealFresh(b) }
	cases := []struct {
		name      string
		in        Input
		wantTgws  bool
		wantZap   bool
		wantAudit bool
	}{
		{
			name:     "tgws down + режим tgws → restart",
			in:       Input{Settings: Settings{TelegramMode: "tgws"}, Services: Services{}, Budgets: fresh(Budgets{NowMS: testNow, LastTgwsHealMS: testNow - 120_000})},
			wantTgws: true,
		},
		{
			name: "tgws manual off → без restart",
			in:   Input{Settings: Settings{TelegramMode: "tgws", TgwsManualOff: true}, Services: Services{}, Budgets: fresh(Budgets{NowMS: testNow, LastTgwsHealMS: testNow - 120_000})},
		},
		{
			name: "tgws кулдаун → без restart",
			in:   Input{Settings: Settings{TelegramMode: "tgws"}, Services: Services{}, Budgets: fresh(Budgets{NowMS: testNow, LastTgwsHealMS: testNow - 1000})},
		},
		{
			name:    "zapret down + desired on → start",
			in:      Input{Services: Services{}, Budgets: fresh(Budgets{NowMS: testNow, LastZapretHealMS: testNow - 120_000})},
			wantZap: true,
		},
		{
			name: "zapret down + TUN → без start",
			in:   Input{Services: Services{Tun: true}, Budgets: fresh(Budgets{NowMS: testNow, LastZapretHealMS: testNow - 120_000})},
		},
		{
			name: "zapret кулдаун → без start",
			in:   Input{Services: Services{}, Budgets: fresh(Budgets{NowMS: testNow, LastZapretHealMS: testNow - 1000})},
		},
		{
			name:      "аудит пора (метка старше периода) → audit",
			in:        Input{Services: Services{Zapret: true}, Budgets: Budgets{NowMS: testNow, LastAuditMS: testNow - 61*60*1000}},
			wantAudit: true,
		},
		{
			name: "аудит: метки нет (первый) → без audit",
			in:   Input{Services: Services{Zapret: true}, Budgets: Budgets{NowMS: testNow}},
		},
		{
			name: "аудит свежий → без audit",
			in:   Input{Services: Services{Zapret: true}, Budgets: fresh(Budgets{NowMS: testNow, LastAuditMS: testNow - 1000})},
		},
		{
			name:      "период аудита из настроек",
			in:        Input{Settings: Settings{RouteAuditMinutes: 60}, Services: Services{Zapret: true}, Budgets: fresh(Budgets{NowMS: testNow, LastAuditMS: testNow - 61*60*1000})},
			wantAudit: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			actions := policyHeal(tc.in)
			if got := hasAction(actions, ActServiceRestart, "tgws_heal"); got != tc.wantTgws {
				t.Errorf("tgws restart = %v, хотим %v", got, tc.wantTgws)
			}
			if got := hasAction(actions, ActServiceStart, "zapret_heal"); got != tc.wantZap {
				t.Errorf("zapret start = %v, хотим %v", got, tc.wantZap)
			}
			if got := hasAction(actions, ActAuditRoutes, "audit_schedule"); got != tc.wantAudit {
				t.Errorf("audit = %v, хотим %v", got, tc.wantAudit)
			}
		})
	}
}

func TestPolicyEscalation(t *testing.T) {
	cases := []struct {
		name       string
		in         Input
		wantEn     []string
		wantRm     bool
		wantReconf bool
	}{
		{
			name:   "vpn down + broken → enable escalation",
			in:     Input{Services: Services{}, Broken: []string{"youtube"}, Budgets: withHealFresh(Budgets{NowMS: testNow, LastEscalationAtMS: 0})},
			wantEn: []string{"youtube"}, wantReconf: true,
		},
		{
			name: "попытки исчерпаны (5) → ничего",
			in:   Input{Services: Services{}, Broken: []string{"youtube"}, Budgets: withHealFresh(Budgets{NowMS: testNow, LastEscalationAtMS: testNow - 3600_000, EscalationAttempts: 5})},
		},
		{
			name: "бэкофф не истёк → ничего",
			in:   Input{Services: Services{}, Broken: []string{"youtube"}, Budgets: withHealFresh(Budgets{NowMS: testNow, LastEscalationAtMS: testNow - 60_000})},
		},
		{
			name:   "бэкофф истёк → enable",
			in:     Input{Services: Services{}, Broken: []string{"discord"}, Budgets: withHealFresh(Budgets{NowMS: testNow, LastEscalationAtMS: testNow - 20*60_000})},
			wantEn: []string{"discord"}, wantReconf: true,
		},
		{
			name: "vpn ok + broken → ничего",
			in:   Input{Services: Services{VPN: true}, Broken: []string{"youtube"}, Budgets: withHealFresh(Budgets{NowMS: testNow, LastEscalationAtMS: 0})},
		},
		{
			name:   "смена сети + слой → remove",
			in:     Input{Services: Services{VPN: true}, Overrides: escalationLayer(), Budgets: withHealFresh(Budgets{NowMS: testNow, NetworkKey: "net-b", PrevNetworkKey: "net-a"})},
			wantRm: true, wantReconf: true,
		},
		{
			name:   "восстановление (ok-проба) → remove",
			in:     Input{Services: Services{}, Overrides: escalationLayer(), Health: []Evidence{ev("youtube", "proxy", HOK, true)}, Budgets: withHealFresh(Budgets{NowMS: testNow})},
			wantRm: true, wantReconf: true,
		},
		{
			name: "сервис всё ещё bad → ничего",
			in:   Input{Services: Services{VPN: true}, Overrides: escalationLayer(), Health: []Evidence{ev("youtube", "proxy", HBad, true)}, Budgets: withHealFresh(Budgets{NowMS: testNow})},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			actions := policyEscalation(tc.in)
			ens := []string{}
			for _, a := range actions {
				if a.Kind == ActEnableOverrides && a.Source == string(drouting.SourceEscalation) {
					ens = append(ens, a.Target)
				}
			}
			if len(ens) != len(tc.wantEn) {
				t.Fatalf("enable = %v, хотим %v (actions=%v)", ens, tc.wantEn, actions)
			}
			for i := range tc.wantEn {
				if ens[i] != tc.wantEn[i] {
					t.Errorf("enable цели = %v, хотим %v", ens, tc.wantEn)
				}
			}
			if got := hasAction(actions, ActRemoveOverrides, "escalation_recover"); got != tc.wantRm {
				t.Errorf("remove = %v, хотим %v", got, tc.wantRm)
			}
			if got := hasAction(actions, ActReconfigureXray, "escalation") || hasAction(actions, ActReconfigureXray, "escalation_recover"); got != tc.wantReconf {
				t.Errorf("reconfigure = %v, хотим %v", got, tc.wantReconf)
			}
		})
	}
}

// TestPolicyTun — TUN (P1.4): desired ≠ observed → ActTunStart/Stop;
// при включении запущенный zapret останавливается; совпадение — тихо.
func TestPolicyTun(t *testing.T) {
	cases := []struct {
		name      string
		in        Input
		wantStart bool
		wantStop  bool
		wantZap   bool
	}{
		{
			name:      "tun off → on: start + stop zapret",
			in:        Input{Settings: Settings{TunEnabled: true}, Services: Services{Zapret: true}, Budgets: baseBudgets()},
			wantStart: true, wantZap: true,
		},
		{
			name:      "tun off → on, zapret не работает: только start",
			in:        Input{Settings: Settings{TunEnabled: true}, Services: Services{}, Budgets: baseBudgets()},
			wantStart: true,
		},
		{
			name:     "tun on → off: stop",
			in:       Input{Settings: Settings{}, Services: Services{Tun: true}, Budgets: baseBudgets()},
			wantStop: true,
		},
		{
			name: "desired == observed (off)",
			in:   Input{Settings: Settings{}, Services: Services{}, Budgets: baseBudgets()},
		},
		{
			name: "desired == observed (on)",
			in:   Input{Settings: Settings{TunEnabled: true}, Services: Services{Tun: true}, Budgets: baseBudgets()},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			actions := policyTun(tc.in)
			if got := hasAction(actions, ActTunStart, "tun_on"); got != tc.wantStart {
				t.Errorf("tun_start = %v, хотим %v", got, tc.wantStart)
			}
			if got := hasAction(actions, ActTunStop, "tun_off"); got != tc.wantStop {
				t.Errorf("tun_stop = %v, хотим %v", got, tc.wantStop)
			}
			if got := hasAction(actions, ActServiceStop, "tun_on"); got != tc.wantZap {
				t.Errorf("zapret stop = %v, хотим %v", got, tc.wantZap)
			}
		})
	}
}

// TestPlanPolicyOrder — фиксированный порядок: тумблер → heal → эскалация.
func TestPlanPolicyOrder(t *testing.T) {
	in := Input{
		Settings: Settings{ZapretUserOff: true},
		Services: Services{Zapret: true},
		Broken:   []string{"youtube"},
		Budgets:  withHealFresh(Budgets{NowMS: testNow, LastEscalationAtMS: 0}),
	}
	d := Plan(in)
	// stop (тумблер) должен идти до heal/escalation-действий.
	stopIdx, escIdx := -1, -1
	for i, a := range d.Actions {
		if a.Kind == ActServiceStop {
			stopIdx = i
		}
		if a.Source == string(drouting.SourceEscalation) {
			escIdx = i
		}
	}
	if stopIdx == -1 || escIdx == -1 || stopIdx > escIdx {
		t.Errorf("порядок действий не соблюдён: %v", d.Actions)
	}
}
