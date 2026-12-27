package daemon

import (
	"sort"
	"strings"

	"github.com/Blazeeers/bypass-manager/internal/domain/routing"
	"github.com/Blazeeers/bypass-manager/internal/domain/servicecatalog"
	krouting "github.com/Blazeeers/bypass-manager/internal/kernel/routing"
	"github.com/Blazeeers/bypass-manager/internal/storage"
)

// Единственное место в демоне, где legacy-привязки групп (youtube_via_vpn,
// discord_via, telegram_mode) переводятся в пути групп каталога и обратно.
// Решения, маршруты движков, здоровье и системный прокси работают с ID
// групп из PlannedGroups и не разбирают имена сервисов.

func cloneGroupStates(in krouting.GroupStates) krouting.GroupStates {
	if len(in) == 0 {
		return nil
	}
	out := make(krouting.GroupStates, len(in))
	for id, st := range in {
		out[id] = st
	}
	return out
}

func clonePaths(in map[string]string) map[string]string {
	out := make(map[string]string, len(in))
	for id, path := range in {
		out[id] = path
	}
	return out
}

func streamLegacyIDs(cat servicecatalog.Catalog) (streamA, streamB string) {
	ids := krouting.LegacyGroupIDs(cat)
	return ids[servicecatalog.LegacyStreamA], ids[servicecatalog.LegacyStreamB]
}

// legacyStreamFlags — старые флаги YouTubeViaVPN/DiscordViaVPN из путей
// legacy-групп каталога.
func legacyStreamFlags(cat servicecatalog.Catalog, paths map[string]string) (yt, dc bool) {
	a, b := streamLegacyIDs(cat)
	if a != "" {
		yt = krouting.GroupPathVPN(paths[a])
	}
	if b != "" {
		dc = krouting.GroupPathVPN(paths[b])
	}
	return
}

// legacyUserFlags — старые LastUser*-флаги из намерения legacy-групп.
func legacyUserFlags(cat servicecatalog.Catalog, states krouting.GroupStates) (yt, dc bool) {
	a, b := streamLegacyIDs(cat)
	if a != "" {
		yt = krouting.GroupPathVPN(states[a].User)
	}
	if b != "" {
		dc = krouting.GroupPathVPN(states[b].User)
	}
	return
}

// legacyForcedGroups — группы, которым legacy-настройки явно задают VPN.
func legacyForcedGroups(cat servicecatalog.Catalog, settings routing.Settings) map[string]bool {
	out := map[string]bool{}
	modeAll := settings.Mode == "all" || settings.TunFull()
	a, b := streamLegacyIDs(cat)
	if a != "" && (settings.YouTubeViaVPN || modeAll) {
		out[a] = true
	}
	if b != "" && (settings.DiscordVia == "vpn" || modeAll) {
		out[b] = true
	}
	return out
}

// legacyForcedGroupsData honors explicit legacy VPN flags (including raw
// flags that SettingsFrom may have overwritten when a profile rule uses an
// automatic path for that group). Mode-level default VPN is not an explicit
// legacy force and must not override the profile policy.
func legacyForcedGroupsData(data map[string]any, settings routing.Settings) map[string]bool {
	out := map[string]bool{}
	a, b := streamLegacyIDs(settings.ServiceCatalog)
	if a != "" && settings.YouTubeViaVPN {
		out[a] = true
	}
	if b != "" && settings.DiscordVia == "vpn" {
		out[b] = true
	}
	if data != nil {
		if a != "" {
			if v, ok := data["youtube_via_vpn"].(bool); ok && v {
				out[a] = true
			}
		}
		if b != "" {
			if v, ok := data["discord_via"].(string); ok && strings.EqualFold(strings.TrimSpace(v), "vpn") {
				out[b] = true
			}
		}
	}
	return out
}

// legacyForcedGroupsForHealth ignores legacy VPN flags for groups whose
// explicit fixed profile rule (direct/zapret/tgws) already overrides them.
func legacyForcedGroupsForHealth(data map[string]any, settings routing.Settings) map[string]bool {
	forced := legacyForcedGroupsData(data, settings)
	if len(forced) == 0 {
		return forced
	}
	cat := settings.ServiceCatalog
	for id, on := range forced {
		if !on {
			continue
		}
		overridden := false
		groupDomains := cat.Domains(id)
		for _, rule := range settings.Selection.Rules {
			if rule.Path != "direct" && rule.Path != "zapret" && rule.Path != "tgws" {
				continue
			}
			if rule.Service == id {
				overridden = true
				break
			}
			if rule.Service != "" || len(groupDomains) == 0 {
				continue
			}
			// A fixed domain exception waives only its own destinations; the
			// group-level legacy flag disappears only when the rule covers the
			// whole service.
			coversAll := true
			for _, gd := range groupDomains {
				matchedOne := false
				for _, rd := range rule.Domains {
					if matched, _ := routing.MatchRuleDomain(rd, gd); matched {
						matchedOne = true
						break
					}
				}
				if !matchedOne {
					coversAll = false
					break
				}
			}
			if coversAll {
				overridden = true
				break
			}
		}
		if overridden {
			delete(forced, id)
		}
	}
	return forced
}

// legacyForcedProxyDomains returns catalog domains of forced legacy VPN
// groups, used to constrain automatic profile rules.
func legacyForcedProxyDomains(data map[string]any, settings routing.Settings) []string {
	forced := legacyForcedGroupsData(data, settings)
	if len(forced) == 0 {
		return nil
	}
	cat := settings.ServiceCatalog
	seen := map[string]bool{}
	var out []string
	for _, g := range cat.PlannedGroups() {
		if !forced[g.ID] {
			continue
		}
		for _, domain := range cat.Domains(g.ID) {
			if domain != "" && !seen[domain] {
				seen[domain] = true
				out = append(out, domain)
			}
		}
	}
	sort.Strings(out)
	return out
}

// adaptInput — минимальный вход ядра для AdaptGroup (telegram_mode).
func adaptInput(settings routing.Settings) krouting.Input {
	return krouting.Input{Settings: krouting.Settings{TelegramMode: settings.TelegramMode}}
}

// groupPrimaryPath — первичный путь цепочки группы (с AdaptGroup).
func groupPrimaryPath(in krouting.Input, g servicecatalog.Group) string {
	adapted := krouting.AdaptGroup(in, g)
	if len(adapted.OrderedPaths) > 0 {
		return adapted.OrderedPaths[0]
	}
	return string(krouting.PathNone)
}

// defaultGroupPaths — пути групп по настройкам, когда решения планировщика
// ещё нет (или исполнитель стартует вручную).
func defaultGroupPaths(settings routing.Settings, modeAll bool) map[string]string {
	cat := settings.ServiceCatalog
	in := adaptInput(settings)
	// Только явные legacy-флаги: режим all для потоковых групп даёт vpn
	// первым case, а старые поля defaultEffective режим не учитывали.
	a, b := streamLegacyIDs(cat)
	forced := map[string]bool{}
	if a != "" && settings.YouTubeViaVPN {
		forced[a] = true
	}
	if b != "" && settings.DiscordVia == "vpn" {
		forced[b] = true
	}
	out := make(map[string]string, len(cat.PlannedGroups()))
	for _, g := range cat.PlannedGroups() {
		switch {
		case g.Class == "stream" && modeAll:
			out[g.ID] = string(krouting.PathVPN)
		case forced[g.ID]:
			out[g.ID] = string(krouting.PathVPN)
		default:
			out[g.ID] = groupPrimaryPath(in, g)
		}
	}
	return out
}

func effectiveFromSettings(settings routing.Settings, modeAll bool) EffectiveRouting {
	groups := defaultGroupPaths(settings, modeAll)
	yt, dc := legacyStreamFlags(settings.ServiceCatalog, groups)
	return EffectiveRouting{YouTubeViaVPN: yt, DiscordViaVPN: dc, Groups: groups}
}

// normalizeEffective — дополняет карту путей всех PlannedGroups (нет
// пути — выводим из legacy-флагов и первичного пути цепочки) и
// пересчитывает legacy-флаги из групп. Явные пути групп сильнее старых
// флагов.
func (s *Server) normalizeEffective(st *storage.State, eff EffectiveRouting) EffectiveRouting {
	settings := routing.SettingsFrom(st.Data)
	cat := settings.ServiceCatalog
	in := adaptInput(settings)
	out := eff
	out.Groups = clonePaths(eff.Groups)
	modeAll := settings.Mode == "all" || settings.TunFull()
	for _, g := range cat.PlannedGroups() {
		if path := out.Groups[g.ID]; path != "" && path != "pending" {
			continue
		}
		path := groupPrimaryPath(in, g)
		if g.Class == "stream" {
			if modeAll {
				path = string(krouting.PathVPN)
			} else {
				switch g.Legacy {
				case servicecatalog.LegacyStreamA:
					if eff.YouTubeViaVPN {
						path = string(krouting.PathVPN)
					}
				case servicecatalog.LegacyStreamB:
					if eff.DiscordViaVPN || settings.DiscordVia == "vpn" {
						path = string(krouting.PathVPN)
					}
				}
			}
		}
		out.Groups[g.ID] = path
	}
	out.YouTubeViaVPN, out.DiscordViaVPN = legacyStreamFlags(cat, out.Groups)
	return out
}

// groupPathFor — действующий (применённый) путь группы: effective-путь
// (подтверждённый факт или кандидат reconfigure) сильнее желаемого решения
// планировщика; решение — только fallback, пока applied ещё не известен
// (желаемый путь pending-группы не должен обходить гистерезис).
func groupPathFor(decision krouting.Decision, hasDecision bool, eff EffectiveRouting, id string) string {
	if p := eff.Groups[id]; p != "" && p != "pending" {
		return p
	}
	if hasDecision {
		if p := decision.Groups[id]; p != "" && p != "pending" {
			return p
		}
	}
	return ""
}
