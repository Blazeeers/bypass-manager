package routing

import (
	dpolicy "github.com/Blazeeers/bypass-manager/internal/domain/policy"
	drouting "github.com/Blazeeers/bypass-manager/internal/domain/routing"
	"github.com/Blazeeers/bypass-manager/internal/domain/servicecatalog"
)

// Эскалация (P1.3): VPN-путь bad (сессия не работает или VPN-проба bad)
// и есть сломанные сервисы — увести их через VPN оверрайдами
// (source=escalation) с бэкоффом VpnBackoff и лимитом VPNMaxServers.
// Снятие: смена сети или подтверждённое восстановление всех
// эскалированных сервисов (свежая ok-проба пункта).

func policyEscalation(in Input) []Action {
	// Full capture already sends these services over the VPN. Restarting
	// it during an outage can remove the only working recovery path.
	if in.Settings.TunEnabled && !in.Settings.TunSplit {
		return nil
	}
	networkChanged := in.Budgets.PrevNetworkKey != "" && in.Budgets.NetworkKey != in.Budgets.PrevNetworkKey
	if len(in.Overrides.Escalation) > 0 {
		if networkChanged || escalatedRecovered(in) {

			return []Action{
				{Kind: ActRemoveOverrides, Source: string(drouting.SourceEscalation), Reason: "escalation_recover"},
				{Kind: ActReconfigureXray, Target: "xray", Reason: "escalation_recover"},
			}
		}
		return nil
	}
	vpnBad := !in.Services.VPN || evidenceBadPath(in.Health, "vpn", "vpn", "direct")
	if !vpnBad || len(in.Broken) == 0 {
		return nil
	}
	if in.Budgets.EscalationAttempts >= dpolicy.VPNMaxServers {
		return nil
	}
	// VpnBackoff — в секундах; метки нет (0) — первая попытка разрешена.
	if in.Budgets.LastEscalationAtMS != 0 &&
		in.Budgets.NowMS-in.Budgets.LastEscalationAtMS < int64(dpolicy.VpnBackoff(in.Budgets.EscalationAttempts))*1000 {
		return nil
	}
	actions := make([]Action, 0, len(in.Broken)+1)
	for _, svc := range in.Broken {
		actions = append(actions, Action{Kind: ActEnableOverrides, Target: svc,
			Source: string(drouting.SourceEscalation), Reason: "escalation"})
	}
	actions = append(actions, Action{Kind: ActReconfigureXray, Target: "xray", Reason: "escalation"})
	return actions
}

// escalatedRecovered — все эскалированные сервисы подтверждённо
// восстановлены (свежая ok-проба пункта). Упрощение: путь пробы не
// учитывается — ok на любом пути означает, что сервис работает.
func escalatedRecovered(in Input) bool {
	services := escalatedServices(catalogOf(in), in.Overrides.Escalation)
	if len(services) == 0 {
		return false
	}
	for _, svc := range services {
		if !evidenceOk(in.Health, svc) {
			return false
		}
	}
	return true
}

// escalatedServices — группы каталога, чьи домены есть в слое эскалации.
func escalatedServices(cat servicecatalog.Catalog, list []drouting.Override) []string {
	var services []string
	for _, g := range cat.PlannedGroups() {
		domains := cat.Domains(g.ID)
		for _, o := range list {
			if containsDomain(domains, o.Domain) {
				services = append(services, g.ID)
				break
			}
		}
	}
	return services
}

func containsDomain(list []string, domain string) bool {
	for _, d := range list {
		if d == domain {
			return true
		}
	}
	return false
}

// evidenceOk — свежее хорошее измерение пункта (на любом пути).
func evidenceOk(health []Evidence, item string) bool {
	for _, e := range health {
		if e.Item == item && e.Fresh && e.State == HOK {
			return true
		}
	}
	return false
}
