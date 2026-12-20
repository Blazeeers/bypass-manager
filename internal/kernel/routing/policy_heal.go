package routing

// Self-heal (P1.3): перезапуск tgws (кулдаун 60 с), автоподъём zapret
// (кулдаун 60 с; при TUN не поднимается), расписание аудита маршрутов.
// Узловая политика (VPN) планировщиком не решается — это failover/
// recoveryTick; TUN-политика (желаемый ≠ наблюдаемый) — P1.4.

// healCooldownMS — кулдаун сервисного самолечения.
const healCooldownMS int64 = 60 * 1000

func policyHeal(in Input) []Action {
	var actions []Action
	now := in.Budgets.NowMS
	// (1) tgws: режим tgws, служба не работает, не выключена вручную.
	if in.Settings.TelegramMode == "tgws" && !in.Settings.TgwsManualOff && !in.Services.Tgws &&
		(in.Budgets.LastTgwsHealMS == 0 || now-in.Budgets.LastTgwsHealMS >= healCooldownMS) {
		actions = append(actions, Action{Kind: ActServiceRestart, Target: "tgws", Reason: "tgws_heal"})
	}
	// (2) tun: желаемый tun_enabled ≠ наблюдаемый — P1.4.
	// (3) vpn: делегировано узловой политике (failover/recoveryTick).
	// (4) zapret: упал при desired on — автоподъём (кулдаун); адаптер
	// может отказать — демон опубликует событие (ok=false).
	if !in.Settings.ZapretUserOff && !in.Services.Zapret && !in.Services.Tun &&
		(in.Budgets.LastZapretHealMS == 0 || now-in.Budgets.LastZapretHealMS >= healCooldownMS) {
		actions = append(actions, Action{Kind: ActServiceStart, Target: "zapret", Reason: "zapret_heal"})
	}
	// (5) routes: расписание аудита (route_audit_minutes, дефолт 60).
	// Метка отсутствует (0) — первый аудит не плановый: свежий сервер
	// не запускает 13-доменный аудит на первом такте (отклонение от
	// формулы плана зафиксировано в PROGRESS); первый аудит — routes.audit.
	minutes := in.Settings.RouteAuditMinutes
	if minutes <= 0 {
		minutes = 60
	}
	if in.Budgets.LastAuditMS != 0 && now-in.Budgets.LastAuditMS >= int64(minutes)*60*1000 {
		actions = append(actions, Action{Kind: ActAuditRoutes, Reason: "audit_schedule"})
	}
	return actions
}