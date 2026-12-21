package routing

import (
	"reflect"
	"testing"

	"github.com/Blazeeers/bypass-manager/internal/domain/servicecatalog"
)

// C1: пользовательская группа с тремя путями (zapret → tgws → vpn)
// выбирает vpn при выключенных zapret/tgws; переименование ID не меняет
// решение — алгоритм имён групп не знает.
func TestC1ThirdGroupThreePathsAndRename(t *testing.T) {
	for _, id := range []string{"stream_gamma", "stream_delta"} {
		t.Run(id, func(t *testing.T) {
			cat := threePathCatalog(t, id)
			d := Plan(Input{
				Settings: Settings{StreamFallback: true},
				Services: Services{},
				Budgets:  withHealFresh(Budgets{NowMS: testNow, GraceMS: testGrace}),
				Catalog:  cat,
			})
			if got := d.Groups[id]; got != "vpn" {
				t.Fatalf("%s: path = %q, хотим vpn (reasons=%v)", id, got, d.Reasons)
			}
			if got := d.Reasons[id]; got != "zapret_off" {
				t.Fatalf("%s: reason = %q, хотим zapret_off", id, got)
			}
			st, ok := d.GroupStates[id]
			if !ok {
				t.Fatalf("%s: нет состояния группы", id)
			}
			if st.Desired != "vpn" || st.Applied != "vpn" || st.Reason != "zapret_off" {
				t.Fatalf("%s: state = %+v", id, st)
			}
			// Своя группа не зависит от legacy-полей: её состояние
			// определяется только её ID и цепочкой.
			if st.MismatchMS != 0 || st.CooldownUntilMS != 0 {
				t.Fatalf("%s: state = %+v, хотим без расхождения/cooldown", id, st)
			}
		})
	}
}

// C2: таймеры и cooldown строго по группе: действие/сброс YouTube не
// трогает состояние gamma.
func TestC2PerGroupTimersIndependent(t *testing.T) {
	cat, err := servicecatalog.Compile(map[string]any{
		"version": 1,
		"groups": []any{
			map[string]any{
				"id":            "stream_gamma",
				"name":          "Gamma",
				"class":         "stream",
				"matchers":      map[string]any{"domains": []any{"gamma.example"}},
				"ordered_paths": []any{"tgws", "vpn"},
				"fallback":      "vpn",
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	const t0 = int64(10_000_000)
	var states GroupStates

	tick := func(at int64, svc Services) Decision {
		in := Input{
			Settings: Settings{StreamFallback: true},
			Services: svc,
			Catalog:  cat,
			Budgets: withHealFresh(Budgets{
				NowMS: at, GraceMS: testGrace, Groups: states,
			}),
		}
		d := Plan(in)
		states = d.GroupStates
		return d
	}
	// Интересуют только youtube и stream_gamma: встроенные discord и
	// demo_media тоже расходятся при выключенном zapret и живут своим
	// таймером (это и проверяется независимостью).
	reconfGroups := func(d Decision) []string {
		var out []string
		for _, a := range d.Actions {
			if a.Kind == ActReconfigureXray && a.Reason == "stream_fallback" &&
				(a.Group == "youtube" || a.Group == "stream_gamma") {
				out = append(out, a.Group)
			}
		}
		return out
	}

	// Прогрев: zapret и tgws работают; gamma применяет tgws.
	d := tick(t0-10_000, Services{Zapret: true, Tgws: true})
	if d.Groups["stream_gamma"] != "tgws" {
		t.Fatalf("прогрев: gamma = %q, хотим tgws", d.Groups["stream_gamma"])
	}
	if d.Groups["youtube"] != "zapret" {
		t.Fatalf("прогрев: youtube = %q, хотим zapret", d.Groups["youtube"])
	}

	// t0: zapret выключен → YouTube расходится (zapret → vpn); gamma ещё на tgws.
	d = tick(t0, Services{Zapret: false, Tgws: true})
	if got := states["youtube"].MismatchMS; got != t0 {
		t.Fatalf("youtube.MismatchSinceMS = %d, хотим %d", got, t0)
	}
	if got := states["stream_gamma"].MismatchMS; got != 0 {
		t.Fatalf("gamma.MismatchSinceMS = %d, хотим 0", got)
	}
	if len(reconfGroups(d)) != 0 {
		t.Fatalf("действия на старте расхождения: %v", d.Actions)
	}

	// t0+20с: tgws выключен → gamma расходится (tgws → vpn).
	d = tick(t0+20_000, Services{Zapret: false, Tgws: false})
	if got := states["stream_gamma"].MismatchMS; got != t0+20_000 {
		t.Fatalf("gamma.MismatchSinceMS = %d, хотим %d", got, t0+20_000)
	}
	if got := states["youtube"].MismatchMS; got != t0 {
		t.Fatalf("youtube.MismatchSinceMS = %d, хотим %d (таймер сброшен чужой группой)", got, t0)
	}
	gammaSuccess := states["stream_gamma"].LastSuccessMS
	if len(reconfGroups(d)) != 0 {
		t.Fatalf("действия до grace: %v", d.Actions)
	}

	// t0+44с: grace ещё не истёк ни у кого.
	d = tick(t0+44_000, Services{Zapret: false, Tgws: false})
	if got := reconfGroups(d); len(got) != 0 {
		t.Fatalf("действия t0+44с: %v", got)
	}

	// t0+45с: действует только YouTube.
	d = tick(t0+45_000, Services{Zapret: false, Tgws: false})
	if got := reconfGroups(d); !reflect.DeepEqual(got, []string{"youtube"}) {
		t.Fatalf("действия t0+45с = %v, хотим [youtube]", got)
	}
	if got := states["youtube"].CooldownUntilMS; got != t0+45_000+groupCooldownMS {
		t.Fatalf("youtube.CooldownUntilMS = %d", got)
	}
	if got := states["youtube"].MismatchMS; got != 0 {
		t.Fatalf("youtube.MismatchSinceMS после действия = %d, хотим 0", got)
	}
	// Состояние gamma не тронуто действием YouTube.
	g := states["stream_gamma"]
	if g.MismatchMS != t0+20_000 {
		t.Fatalf("gamma.MismatchSinceMS = %d, хотим %d", g.MismatchMS, t0+20_000)
	}
	if g.CooldownUntilMS != 0 {
		t.Fatalf("gamma.CooldownUntilMS = %d, хотим 0", g.CooldownUntilMS)
	}
	if g.LastSuccessMS != gammaSuccess {
		t.Fatalf("gamma.LastSuccessMS = %d, хотим %d", g.LastSuccessMS, gammaSuccess)
	}

	// t0+64с: gamma ещё ждёт (44с из 45с).
	d = tick(t0+64_000, Services{Zapret: false, Tgws: false})
	if got := reconfGroups(d); len(got) != 0 {
		t.Fatalf("действия t0+64с: %v", got)
	}

	// t0+65с: действует gamma (45с с t0+20с); YouTube ещё в своём отсчёте.
	d = tick(t0+65_000, Services{Zapret: false, Tgws: false})
	if got := reconfGroups(d); !reflect.DeepEqual(got, []string{"stream_gamma"}) {
		t.Fatalf("действия t0+65с = %v, хотим [stream_gamma]", got)
	}
	if got := states["stream_gamma"].CooldownUntilMS; got != t0+65_000+groupCooldownMS {
		t.Fatalf("gamma.CooldownUntilMS = %d", got)
	}
	if got := states["youtube"].CooldownUntilMS; got != t0+75_000 {
		t.Fatalf("youtube.CooldownUntilMS = %d, хотим %d (не тронут gamma)", got, t0+75_000)
	}
}

// C3: миграция старого состояния в GroupStates идемпотентна; при
// непустых Groups старые поля выбором не управляют.
func TestC3LegacyMigrationIdempotent(t *testing.T) {
	in := Input{
		Services: Services{Zapret: true},
		Budgets: Budgets{
			NowMS:              testNow,
			GraceMS:            testGrace,
			LastAppliedYouTube: true,
			LastUserYouTube:    true,
			LastAppliedDiscord: false,
			LastUserDiscord:    true,
			MismatchSinceMS:    testNow - 1000,
		},
	}
	gs := MigrateLegacyGroups(in)

	yt := gs["youtube"]
	if yt.Applied != "vpn" || yt.User != "vpn" {
		t.Fatalf("youtube state = %+v, хотим Applied=vpn User=vpn", yt)
	}
	// youtube расходится (vpn → zapret) — общий таймер перенесён.
	if yt.MismatchMS != testNow-1000 {
		t.Fatalf("youtube.MismatchSinceMS = %d, хотим %d", yt.MismatchMS, testNow-1000)
	}

	dc := gs["discord"]
	if dc.Applied != "zapret" || dc.User != "vpn" {
		t.Fatalf("discord state = %+v, хотим Applied=zapret User=vpn", dc)
	}
	// discord совпадает с цепочкой (zapret) — таймер не переносится.
	if dc.MismatchMS != 0 {
		t.Fatalf("discord.MismatchSinceMS = %d, хотим 0", dc.MismatchMS)
	}

	// Всё, что не legacy, — ноль-состояние.
	for _, id := range []string{"telegram", "demo_media"} {
		if got := gs[id]; got != (GroupState{}) {
			t.Fatalf("%s = %+v, хотим нулевое состояние", id, got)
		}
	}

	// Повторная миграция на полученных Groups ничего не меняет, даже
	// если старые поля противоречат им.
	again := MigrateLegacyGroups(Input{
		Services: in.Services,
		Budgets: Budgets{
			NowMS:              testNow,
			GraceMS:            testGrace,
			Groups:             gs,
			LastAppliedYouTube: false,
			LastUserYouTube:    false,
			LastAppliedDiscord: true,
			LastUserDiscord:    false,
			MismatchSinceMS:    123,
		},
	})
	if !reflect.DeepEqual(again, gs) {
		t.Fatalf("повторная миграция изменила состояние:\nбыло  %+v\nстало %+v", gs, again)
	}

	// Непустые Groups: LastAppliedYouTube=true (старое «vpn») при
	// Applied="zapret" не меняет выбор.
	groups := GroupStates{
		"youtube": {Applied: "zapret", Desired: "zapret", Reason: "ok"},
		"discord": {Applied: "zapret", Desired: "zapret", Reason: "ok"},
	}
	d := Plan(Input{
		Services: Services{Zapret: true},
		Budgets: withHealFresh(Budgets{
			NowMS:              testNow,
			GraceMS:            testGrace,
			Groups:             groups,
			LastAppliedYouTube: true,
			LastUserYouTube:    true,
			LastAppliedDiscord: true,
			LastUserDiscord:    true,
			MismatchSinceMS:    testNow - testGrace,
		}),
	})
	if d.Groups["youtube"] != "zapret" || d.Groups["discord"] != "zapret" {
		t.Fatalf("groups = %v, хотим zapret/zapret", d.Groups)
	}
	if d.YouTubeViaVPN || d.DiscordViaVPN || d.MismatchSinceMS != 0 {
		t.Fatalf("старые поля пролезли в решение: %+v", d)
	}
	for _, a := range d.Actions {
		if a.Group != "" {
			t.Fatalf("лишнее действие по старому полю: %+v", a)
		}
	}
}
