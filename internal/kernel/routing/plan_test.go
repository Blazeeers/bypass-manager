package routing

import (
	"reflect"
	"testing"
)

const (
	testNow   = int64(1_000_000)
	testGrace = int64(45_000)
)

func ev(item, path string, state HealthState, fresh bool) Evidence {
	return Evidence{Item: item, Path: path, State: state, AtMS: testNow, Fresh: fresh}
}

type planCase struct {
	name     string
	settings Settings
	services Services
	health   []Evidence
	budgets  Budgets
	trial    Trial
	wantYt   bool
	wantDc   bool
	wantYtGr string
	wantDcGr string
	wantTgGr string
	wantYtRz string
	wantDcRz string
	wantAct  bool
	wantKind ActionKind // пустое — ActReconfigureXray
	actRz    string
	wantMS   int64 // ожидаемый MismatchSinceMS
}

func baseBudgets() Budgets {
	return withHealFresh(Budgets{NowMS: testNow, GraceMS: testGrace})
}

// withHealFresh — «свежие» метки самолечения/аудита (P1.3): heal и
// расписание аудита не срабатывают, если подшаг их не тестирует.
func withHealFresh(b Budgets) Budgets {
	if b.LastAuditMS == 0 {
		b.LastAuditMS = testNow
	}
	if b.LastZapretHealMS == 0 {
		b.LastZapretHealMS = testNow
	}
	if b.LastTgwsHealMS == 0 {
		b.LastTgwsHealMS = testNow
	}
	return b
}

func TestPlanStreamFallback(t *testing.T) {
	cases := []planCase{
		{
			name: "всё ок, fallback on", services: Services{Zapret: true},
			settings: Settings{StreamFallback: true},
			health:   []Evidence{ev("youtube", "zapret", HOK, true)},
			budgets:  baseBudgets(),
			wantYtGr: "zapret", wantDcGr: "zapret", wantTgGr: "none", wantYtRz: "ok", wantDcRz: "ok",
		},
		{
			name: "zapret off, гистерезис истёк", services: Services{},
			settings: Settings{StreamFallback: true},
			budgets:  withHealFresh(Budgets{NowMS: testNow, GraceMS: testGrace, MismatchSinceMS: testNow - testGrace}),
			wantYt:   true, wantDc: true, wantYtGr: "vpn", wantDcGr: "vpn", wantTgGr: "none",
			wantYtRz: "zapret_off", wantDcRz: "zapret_off", wantAct: true, actRz: "stream_fallback",
		},
		{
			name: "zapret off, расхождение только началось", services: Services{},
			settings: Settings{StreamFallback: true},
			budgets:  withHealFresh(Budgets{NowMS: testNow, GraceMS: testGrace, MismatchSinceMS: testNow - 1000}),
			wantYt:   true, wantDc: true, wantYtGr: "vpn", wantDcGr: "vpn", wantTgGr: "none",
			wantYtRz: "zapret_off", wantDcRz: "zapret_off", wantMS: testNow - 1000,
		},
		{
			name: "yt bad fresh, zapret on, grace истёк", services: Services{Zapret: true},
			settings: Settings{StreamFallback: true},
			health:   []Evidence{ev("youtube", "zapret", HBad, true)},
			budgets:  withHealFresh(Budgets{NowMS: testNow, GraceMS: testGrace, MismatchSinceMS: testNow - testGrace}),
			wantYt:   true, wantYtGr: "vpn", wantTgGr: "none", wantYtRz: "evidence_bad",
			wantAct: true, actRz: "stream_fallback",
		},
		{
			name: "yt bad, но evidence устарел", services: Services{Zapret: true},
			settings: Settings{StreamFallback: true},
			health:   []Evidence{ev("youtube", "zapret", HBad, false)},
			budgets:  baseBudgets(),
			wantYtGr: "zapret", wantDcGr: "zapret", wantTgGr: "none", wantYtRz: "ok", wantDcRz: "ok",
		},
		{
			name: "yt bad на чужом пути (vpn) игнорируется", services: Services{Zapret: true},
			settings: Settings{StreamFallback: true},
			health:   []Evidence{ev("youtube", "vpn", HBad, true)},
			budgets:  baseBudgets(),
			wantYtGr: "zapret", wantTgGr: "none", wantYtRz: "ok",
		},
		{
			name: "evidence нет (unknown) — без перехода", services: Services{Zapret: true},
			settings: Settings{StreamFallback: true},
			budgets:  baseBudgets(),
			wantYtGr: "zapret", wantTgGr: "none", wantYtRz: "ok",
		},
		{
			name: "evidence warn — не bad", services: Services{Zapret: true},
			settings: Settings{StreamFallback: true},
			health:   []Evidence{ev("youtube", "zapret", HWarn, true)},
			budgets:  baseBudgets(),
			wantYtGr: "zapret", wantTgGr: "none", wantYtRz: "ok",
		},
		{
			name: "youtube_via_vpn — сразу vpn, без гистерезиса", services: Services{Zapret: true},
			settings: Settings{YouTubeViaVPN: true},
			budgets:  baseBudgets(),
			wantYt:   true, wantYtGr: "vpn", wantTgGr: "none", wantYtRz: "user",
			wantAct: true, actRz: "user",
		},
		{
			name: "discord_via=vpn не тянет YouTube", services: Services{Zapret: true},
			settings: Settings{DiscordVia: "vpn"},
			budgets:  baseBudgets(),
			wantDc:   true, wantYtGr: "zapret", wantDcGr: "vpn", wantTgGr: "none",
			wantYtRz: "ok", wantDcRz: "user", wantAct: true, actRz: "user",
		},
		{
			name: "mode=all — vpn для youtube/discord сразу", services: Services{Zapret: true},
			settings: Settings{Mode: "all"},
			budgets:  baseBudgets(),
			wantYt:   true, wantDc: true, wantYtGr: "vpn", wantDcGr: "vpn", wantTgGr: "none",
			wantYtRz: "mode_all", wantDcRz: "mode_all", wantAct: true, actRz: "user",
		},
		{
			name: "ZapretUserOff — stop службы + переход по grace", services: Services{Zapret: true},
			settings: Settings{StreamFallback: true, ZapretUserOff: true},
			budgets:  withHealFresh(Budgets{NowMS: testNow, GraceMS: testGrace, MismatchSinceMS: testNow - testGrace}),
			wantYt:   true, wantDc: true, wantYtGr: "vpn", wantDcGr: "vpn", wantTgGr: "none",
			wantYtRz: "zapret_off", wantDcRz: "zapret_off", wantAct: true,
			wantKind: ActServiceStop, actRz: "user_off",
		},
		{
			name: "после reconfigure (lastApplied совпадает) — без действия", services: Services{},
			settings: Settings{StreamFallback: true},
			budgets:  withHealFresh(Budgets{NowMS: testNow, GraceMS: testGrace, LastAppliedYouTube: true, LastAppliedDiscord: true}),
			wantYt:   true, wantDc: true, wantYtGr: "vpn", wantDcGr: "vpn", wantTgGr: "none",
			wantYtRz: "zapret_off", wantDcRz: "zapret_off",
		},
		{
			name: "Trial.Active — bad evidence не переключает", services: Services{Zapret: true},
			settings: Settings{StreamFallback: true},
			health:   []Evidence{ev("youtube", "zapret", HBad, true)},
			budgets:  baseBudgets(),
			trial:    Trial{Active: true, UntilMS: testNow + 60_000},
			wantYtGr: "zapret", wantDcGr: "zapret", wantTgGr: "none", wantYtRz: "ok",
		},
		{
			name: "fallback off + zapret off — без переключения", services: Services{},
			settings: Settings{},
			budgets:  baseBudgets(),
			wantYtGr: "none", wantDcGr: "none", wantTgGr: "none", wantYtRz: "zapret_off", wantDcRz: "zapret_off",
		},
		{
			name: "telegram tgws + сервис on", services: Services{Zapret: true, Tgws: true},
			settings: Settings{TelegramMode: "tgws"},
			budgets:  baseBudgets(),
			wantYtGr: "zapret", wantTgGr: "tgws", wantYtRz: "ok",
		},
		{
			name: "telegram tgws + сервис off — xray", services: Services{Zapret: true},
			settings: Settings{TelegramMode: "tgws"},
			budgets:  baseBudgets(),
			wantYtGr: "zapret", wantTgGr: "xray", wantYtRz: "ok",
		},
		{
			name: "граница grace: ровно GraceMS — переход", services: Services{},
			settings: Settings{StreamFallback: true},
			budgets:  withHealFresh(Budgets{NowMS: testNow, GraceMS: 1000, MismatchSinceMS: testNow - 1000}),
			wantYt:   true, wantDc: true, wantYtGr: "vpn", wantDcGr: "vpn", wantTgGr: "none",
			wantYtRz: "zapret_off", wantDcRz: "zapret_off", wantAct: true, actRz: "stream_fallback",
		},
		{
			name: "yt ok + dc bad — переключается только discord", services: Services{Zapret: true},
			settings: Settings{StreamFallback: true},
			health:   []Evidence{ev("discord", "zapret", HBad, true)},
			budgets:  withHealFresh(Budgets{NowMS: testNow, GraceMS: testGrace, MismatchSinceMS: testNow - testGrace}),
			wantDc:   true, wantYtGr: "zapret", wantDcGr: "vpn", wantTgGr: "none",
			wantYtRz: "ok", wantDcRz: "evidence_bad", wantAct: true, actRz: "stream_fallback",
		},
		{
			name: "zapret вернулся — обратный переход по grace", health: []Evidence{ev("youtube", "direct", HOK, true), ev("discord", "zapret", HOK, true)}, services: Services{Zapret: true},
			settings: Settings{StreamFallback: true},
			budgets:  withHealFresh(Budgets{NowMS: testNow, GraceMS: testGrace, LastAppliedYouTube: true, LastAppliedDiscord: true, MismatchSinceMS: testNow - 1000}),
			wantYt:   false, wantDc: false, wantYtGr: "zapret", wantDcGr: "zapret", wantTgGr: "none",
			wantYtRz: "ok", wantDcRz: "ok", wantMS: testNow - 1000,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			in := Input{Settings: tc.settings, Services: tc.services, Health: tc.health, Budgets: tc.budgets, Trial: tc.trial}
			d := Plan(in)
			if d.YouTubeViaVPN != tc.wantYt || d.DiscordViaVPN != tc.wantDc {
				t.Errorf("flags = (%v,%v), хотим (%v,%v)", d.YouTubeViaVPN, d.DiscordViaVPN, tc.wantYt, tc.wantDc)
			}
			if got := d.Groups["youtube"]; got != tc.wantYtGr {
				t.Errorf("groups.youtube = %q, хотим %q", got, tc.wantYtGr)
			}
			if tc.wantDcGr != "" {
				if got := d.Groups["discord"]; got != tc.wantDcGr {
					t.Errorf("groups.discord = %q, хотим %q", got, tc.wantDcGr)
				}
			}
			if got := d.Groups["telegram"]; got != tc.wantTgGr {
				t.Errorf("groups.telegram = %q, хотим %q", got, tc.wantTgGr)
			}
			if got := d.Reasons["youtube"]; got != tc.wantYtRz {
				t.Errorf("reasons.youtube = %q, хотим %q", got, tc.wantYtRz)
			}
			if tc.wantDcRz != "" {
				if got := d.Reasons["discord"]; got != tc.wantDcRz {
					t.Errorf("reasons.discord = %q, хотим %q", got, tc.wantDcRz)
				}
			}
			acted := len(d.Actions) > 0
			if acted != tc.wantAct {
				t.Fatalf("actions = %v, хотим действие=%v", d.Actions, tc.wantAct)
			}
			if acted {
				// P1.3: порядок политик фиксирован, действий может быть
				// несколько — ищем ожидаемое kind+reason среди них.
				wantKind := tc.wantKind
				if wantKind == "" {
					wantKind = ActReconfigureXray
				}
				found := false
				for _, a := range d.Actions {
					if a.Kind == wantKind && a.Reason == tc.actRz {
						found = true
					}
				}
				if !found {
					t.Errorf("actions = %v, нет %q с reason %q", d.Actions, wantKind, tc.actRz)
				}
			}
			if d.MismatchSinceMS != tc.wantMS {
				t.Errorf("MismatchSinceMS = %d, хотим %d", d.MismatchSinceMS, tc.wantMS)
			}
		})
	}
}

// TestPlanTelegram — P1.5.1: путь telegram. tgws-режим при работающем
// tg-ws-proxy и не выключенном вручную; иначе откат на xray (tgws_down);
// в xray-режиме при выключенном Xray пути нет (none).
func TestPlanTelegram(t *testing.T) {
	cases := []struct {
		name     string
		settings Settings
		services Services
		wantGr   string
		wantRz   string
	}{
		{"tgws режим + tgws работает", Settings{TelegramMode: "tgws"}, Services{Tgws: true}, "tgws", "ok"},
		{"tgws режим + manual_off", Settings{TelegramMode: "tgws", TgwsManualOff: true}, Services{Tgws: true}, "xray", "tgws_down"},
		{"tgws режим + tgws не работает", Settings{TelegramMode: "tgws"}, Services{}, "xray", "tgws_down"},
		{"xray режим + xray работает", Settings{}, Services{VPN: true}, "xray", "ok"},
		{"xray режим + xray выключен", Settings{}, Services{}, "none", "xray_off"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := Plan(Input{Settings: tc.settings, Services: tc.services, Budgets: baseBudgets()})
			if got := d.Groups["telegram"]; got != tc.wantGr {
				t.Errorf("groups.telegram = %q, хотим %q", got, tc.wantGr)
			}
			if got := d.Reasons["telegram"]; got != tc.wantRz {
				t.Errorf("reasons.telegram = %q, хотим %q", got, tc.wantRz)
			}
		})
	}
}

// TestPlanDoesNotMutateInput — вход не мутируется (включая срез Health).
func TestPlanDoesNotMutateInput(t *testing.T) {
	health := []Evidence{ev("youtube", "zapret", HBad, true)}
	in := Input{
		Settings: Settings{StreamFallback: true},
		Services: Services{Zapret: true},
		Health:   health,
		Budgets:  baseBudgets(),
	}
	before := Input{
		Settings: in.Settings,
		Services: in.Services,
		Health:   append([]Evidence(nil), health...),
		Budgets:  in.Budgets,
	}
	Plan(in)
	if !reflect.DeepEqual(in, before) {
		t.Errorf("вход изменён: %+v", in)
	}
	if health[0] != ev("youtube", "zapret", HBad, true) {
		t.Errorf("срез Health изменён: %+v", health)
	}
}

func TestFallbackNeedsPrimaryConfirmation(t *testing.T) {
	in := Input{Settings: Settings{StreamFallback: true}, Services: Services{Zapret: true, VPN: true}, Budgets: Budgets{LastAppliedYouTube: true, LastAppliedDiscord: true}}
	for _, e := range []Evidence{ev("youtube", "proxy", HOK, true), ev("youtube", "direct", HOK, false), ev("youtube", "direct", HWarn, true), ev("youtube", "direct", HOK, true)} {
		in.Health = []Evidence{e}
		got := Plan(in)
		if !got.DiscordViaVPN || got.YouTubeViaVPN == (e.Path == "direct" && e.Fresh && e.State == HOK) {
			t.Fatalf("%+v => %+v", e, got)
		}
	}
}

func TestSplitRetainsProfileExits(t *testing.T) {
	in := Input{Settings: Settings{Mode: "blocked", TunEnabled: true, TunSplit: true, StreamFallback: true}, Services: Services{Zapret: true, VPN: true}, Budgets: baseBudgets()}
	d := Plan(in)
	if d.Groups["youtube"] != "zapret" || d.Groups["discord"] != "zapret" || !hasAction(d.Actions, ActTunStart, "tun_on") || hasAction(d.Actions, ActServiceStop, "tun_on") {
		t.Fatal(d)
	}
	in.Settings.TunSplit = false
	if full := Plan(in); full.Groups["youtube"] != "vpn" || full.Groups["discord"] != "vpn" {
		t.Fatal(full)
	}
}
