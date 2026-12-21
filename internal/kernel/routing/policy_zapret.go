package routing

import drouting "github.com/Blazeeers/bypass-manager/internal/domain/routing"

// Тумблер zapret (P1.3, развитие P1.2.1): user_off — остановить службу;
// после остановки при подтверждённых bad-пробах напрямую — оверрайд
// доменов сервисов (source=zapret_off) и reconfigure. При возврате
// тумблера — снять оверрайд, reconfigure и поднять службу, если она
// не работает и не TUN. Проба-подтверждение после применения оверрайда —
// на стороне демона (следующий цикл здоровья); при всё ещё bad оверрайд
// сохраняется (отклонение зафиксировано в PROGRESS).

func policyZapretToggle(in Input) []Action {
	if in.Settings.ZapretUserOff {
		var actions []Action
		if in.Services.Zapret {
			actions = append(actions, Action{Kind: ActServiceStop, Target: "zapret", Reason: "user_off"})
		}
		// После остановки: подтверждённые bad-пробы напрямую → оверрайд.
		if in.Settings.StreamFallback && !in.Trial.Active && !hasSource(in.Overrides, drouting.SourceZapretOff) {
			enabled := 0
			for _, g := range catalogOf(in).PlannedGroups() {
				if g.Class != "stream" {
					continue
				}
				if evidenceBadPath(in.Health, g.ID, "direct") {
					actions = append(actions, Action{Kind: ActEnableOverrides, Target: g.ID,
						Source: string(drouting.SourceZapretOff), Reason: "zapret_off"})
					enabled++
				}
			}
			if enabled > 0 {
				actions = append(actions, Action{Kind: ActReconfigureXray, Target: "xray", Reason: "zapret_off"})
			}
		}
		return actions
	}
	if hasSource(in.Overrides, drouting.SourceZapretOff) {
		actions := []Action{
			{Kind: ActRemoveOverrides, Source: string(drouting.SourceZapretOff), Reason: "user_on"},
			{Kind: ActReconfigureXray, Target: "xray", Reason: "user_on"},
		}
		if !in.Services.Zapret && !in.Services.Tun {
			actions = append(actions, Action{Kind: ActServiceStart, Target: "zapret", Reason: "user_on"})
		}
		return actions
	}
	return nil
}

// hasSource — есть ли записи заданного источника в слоях.
func hasSource(l drouting.Layers, source drouting.Source) bool {
	for _, o := range l.ZapretOff {
		if o.Source == source {
			return true
		}
	}
	for _, o := range l.Escalation {
		if o.Source == source {
			return true
		}
	}
	for _, o := range l.Audit {
		if o.Source == source {
			return true
		}
	}
	return false
}
