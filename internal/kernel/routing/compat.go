package routing

import "github.com/Blazeeers/bypass-manager/internal/domain/servicecatalog"

// Единственный адаптер совместимости между старой парой полей
// (youtube_via_vpn/discord_via/telegram_mode + LastApplied/LastUser/
// общий MismatchSinceMS) и групповой моделью GroupStates. Остальной код
// планировщика имена групп и legacy-привязки не разбирает.

// LegacyGroupIDs — соответствие привязки LegacyKind стабильному ID
// группы каталога (по g.Legacy). При дубликате побеждает первая группа.
func LegacyGroupIDs(cat servicecatalog.Catalog) map[servicecatalog.LegacyKind]string {
	out := make(map[servicecatalog.LegacyKind]string)
	for _, g := range cat.Groups {
		if g.Legacy == servicecatalog.LegacyNone {
			continue
		}
		if _, exists := out[g.Legacy]; !exists {
			out[g.Legacy] = g.ID
		}
	}
	return out
}

// GroupPathVPN — путь означает VPN-выход.
func GroupPathVPN(path string) bool {
	return path == string(PathVPN)
}

// legacyPrimaryPath — путь, применённый у legacy-группы, когда старый
// флаг LastApplied* равен false (VPN не применялся). Пусто, если в
// каталоге нет цепочки.
func legacyPrimaryPath(g servicecatalog.Group) string {
	if len(g.OrderedPaths) > 0 {
		return g.OrderedPaths[0]
	}
	return string(PathNone)
}

// MigrateLegacyGroups переводит старое состояние (LastApplied*/
// LastUser*/общий MismatchSinceMS) в карту состояний по ID групп.
// Если in.Budgets.Groups непуст — возвращает копию как есть: старые
// поля при наличии новой карты выбором НЕ управляют.
func MigrateLegacyGroups(in Input) GroupStates {
	if len(in.Budgets.Groups) > 0 {
		out := make(GroupStates, len(in.Budgets.Groups))
		for id, st := range in.Budgets.Groups {
			out[id] = st
		}
		return out
	}
	cat := catalogOf(in)
	modeAll := in.Settings.Mode == "all" || in.Settings.TunEnabled
	zapretOK := in.Services.Zapret && !in.Settings.ZapretUserOff
	out := make(GroupStates)
	for _, g := range cat.PlannedGroups() {
		var st GroupState
		switch g.Legacy {
		case servicecatalog.LegacyStreamA:
			if in.Budgets.LastAppliedYouTube {
				st.Applied = string(PathVPN)
			} else {
				st.Applied = legacyPrimaryPath(g)
			}
			if in.Budgets.LastUserYouTube {
				st.User = string(PathVPN)
			}
			// Явное намерение из текущих настроек (не прошлого такта).
			st.Forced = in.Settings.YouTubeViaVPN
		case servicecatalog.LegacyStreamB:
			if in.Budgets.LastAppliedDiscord {
				st.Applied = string(PathVPN)
			} else {
				st.Applied = legacyPrimaryPath(g)
			}
			if in.Budgets.LastUserDiscord {
				st.User = string(PathVPN)
			}
			st.Forced = in.Settings.DiscordVia == "vpn"
		default:
			// Всё, что не legacy, — ноль-состояние.
		}
		// Общий таймер старого состояния переносим только тем группам,
		// у которых действительно есть расхождение Applied/Desired.
		if in.Budgets.MismatchSinceMS != 0 && st.Applied != "" {
			userPath := deriveUserIntent(in, g, st)
			desired, _ := evaluateGroupChain(in, g, userPath, modeAll, zapretOK)
			if desired != st.Applied {
				st.MismatchMS = in.Budgets.MismatchSinceMS
			}
		}
		out[g.ID] = st
	}
	return out
}

// LegacyView заполняет устаревшие поля Decision для старых клиентов:
// флаги YouTubeViaVPN/DiscordViaVPN — путь legacy-группы равен vpn;
// MismatchSinceMS — максимум по legacy stream-группам.
func LegacyView(d *Decision, in Input, gs GroupStates) {
	cat := catalogOf(in)
	ids := LegacyGroupIDs(cat)
	if id, ok := ids[servicecatalog.LegacyStreamA]; ok {
		d.YouTubeViaVPN = GroupPathVPN(gs[id].Desired)
	}
	if id, ok := ids[servicecatalog.LegacyStreamB]; ok {
		d.DiscordViaVPN = GroupPathVPN(gs[id].Desired)
	}
	var since int64
	for _, kind := range []servicecatalog.LegacyKind{servicecatalog.LegacyStreamA, servicecatalog.LegacyStreamB} {
		id, ok := ids[kind]
		if !ok {
			continue
		}
		if s := gs[id].MismatchMS; s > since {
			since = s
		}
	}
	d.MismatchSinceMS = since
}

// AdaptGroup — единственное место, где legacy-настройка telegram_mode
// влияет на цепочку группы: вне режима tgws telegram идёт через xray.
func AdaptGroup(in Input, g servicecatalog.Group) servicecatalog.Group {
	if g.Legacy == servicecatalog.LegacyMessenger && in.Settings.TelegramMode != "tgws" {
		g.OrderedPaths = []string{"xray"}
	}
	return g
}

// tgwsModeRequested — legacy-настройка просит ровно tgws (режим tgws и
// не выключен вручную); самолечение tgws использует только этот предикат.
func tgwsModeRequested(in Input) bool {
	return in.Settings.TelegramMode == "tgws" && !in.Settings.TgwsManualOff
}

// legacyForced — значение Forced legacy-группы из текущих настроек на этом
// такте (а не с первичной миграции); applicable=false для не-legacy групп.
func legacyForced(in Input, g servicecatalog.Group) (forced, applicable bool) {
	switch g.Legacy {
	case servicecatalog.LegacyStreamA:
		return in.Settings.YouTubeViaVPN, true
	case servicecatalog.LegacyStreamB:
		return in.Settings.DiscordVia == "vpn", true
	}
	return false, false
}

// deriveUserIntent — путь, которого явно хочет пользователь для группы
// на этом такте; "" — явного намерения нет. Для legacy-групп — из
// настроек, для пользовательских — сохранённое в состоянии намерение.
func deriveUserIntent(in Input, g servicecatalog.Group, st GroupState) string {
	modeAll := in.Settings.Mode == "all" || in.Settings.TunEnabled
	switch g.Legacy {
	case servicecatalog.LegacyStreamA:
		if in.Settings.YouTubeViaVPN || modeAll {
			return string(PathVPN)
		}
		return ""
	case servicecatalog.LegacyStreamB:
		if in.Settings.DiscordVia == "vpn" || modeAll {
			return string(PathVPN)
		}
		return ""
	case servicecatalog.LegacyMessenger:
		// telegram_mode — не путь, а переключение цепочки (AdaptGroup).
		return ""
	default:
		return st.User
	}
}
