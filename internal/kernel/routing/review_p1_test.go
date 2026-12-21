package routing

import "testing"

// TestReviewLegacyForcedRecomputedEachTick: Forced legacy-группы берётся из
// текущих настроек каждый такт, а не остаётся с миграции: после
// youtube_via_vpn true→false расхождение проходит через grace, без
// немедленного действия с Reason="forced".
func TestReviewLegacyForcedRecomputedEachTick(t *testing.T) {
	const t0 = int64(10_000_000)
	var states GroupStates
	tick := func(at int64, s Settings, svc Services) Decision {
		in := Input{
			Settings: s,
			Services: svc,
			Budgets:  withHealFresh(Budgets{NowMS: at, GraceMS: testGrace, Groups: states}),
		}
		d := Plan(in)
		states = d.GroupStates
		return d
	}

	// 1) Включили youtube_via_vpn: намерение пользователя применяется сразу.
	d := tick(t0, Settings{StreamFallback: true, YouTubeViaVPN: true}, Services{Zapret: true})
	if d.Groups["youtube"] != "vpn" {
		t.Fatalf("youtube при youtube_via_vpn=true = %q, хотим vpn", d.Groups["youtube"])
	}
	if !states["youtube"].Forced {
		t.Fatalf("Forced не установлен при youtube_via_vpn=true: %+v", states["youtube"])
	}

	// 2) Выключили youtube_via_vpn при работающем zapret: возврат на zapret;
	// Forced пересчитан в false (не залип). Как и демон после успешного
	// reconfigure, подтверждаем Applied=Desired.
	d = tick(t0+1000, Settings{StreamFallback: true}, Services{Zapret: true})
	if d.Groups["youtube"] != "zapret" {
		t.Fatalf("youtube после выключения = %q, хотим zapret", d.Groups["youtube"])
	}
	if states["youtube"].Forced {
		t.Fatalf("Forced остался после youtube_via_vpn=false: %+v", states["youtube"])
	}
	ys := states["youtube"]
	ys.Applied = "zapret"
	states["youtube"] = ys

	// 3) Zapret off: расхождение zapret→vpn; grace соблюдается — действия нет.
	d = tick(t0+2000, Settings{StreamFallback: true}, Services{Zapret: false})
	if got := states["youtube"].MismatchMS; got != t0+2000 {
		t.Fatalf("youtube.MismatchMS = %d, хотим %d (таймер grace)", got, t0+2000)
	}
	for _, a := range d.Actions {
		if a.Group == "youtube" {
			t.Fatalf("действие до grace (forced обошёл гистерезис): %+v", a)
		}
	}

	// 4) После grace — обычный stream_fallback, не forced.
	d = tick(t0+2000+testGrace, Settings{StreamFallback: true}, Services{Zapret: false})
	reason := ""
	for _, a := range d.Actions {
		if a.Group == "youtube" && a.Kind == ActReconfigureXray {
			reason = a.Reason
		}
	}
	if reason != "stream_fallback" {
		t.Fatalf("действие youtube после grace: reason=%q actions=%+v, хотим stream_fallback", reason, d.Actions)
	}
}
