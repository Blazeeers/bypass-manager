package routing

import "github.com/Blazeeers/bypass-manager/internal/domain/servicecatalog"

// Политика P0 — stream-fallback (QWEN-BYPASS-PLAN §P0.6.1): группы
// потоков переводятся на резервный путь при выключенном zapret или при
// свежем плохом измерении основного пути; переход — через гистерезис
// (GraceMS, по умолчанию 45 с). Намерение пользователя применяется
// сразу. Во время trial zapret-измерения не считаются.
//
// Группы и их упорядоченные цепочки берутся из эффективного каталога
// сервисов (Input.Catalog; пустой — встроенный). Устаревшие ключи
// (youtube_via_vpn/discord_via/telegram_mode) сохраняют поведение через
// привязку LegacyKind встроенных групп.

// graceMSDefault — гистерезис по умолчанию, если бюджет не задал.
const graceMSDefault int64 = 45 * 1000

func catalogOf(in Input) servicecatalog.Catalog {
	if len(in.Catalog.Groups) == 0 {
		return servicecatalog.Builtin()
	}
	return in.Catalog
}

func policyStreamFallback(in Input) Decision {
	cat := catalogOf(in)
	modeAll := in.Settings.Mode == "all" || in.Settings.TunEnabled

	// Only this compatibility table depends on the old DTO. Every stream
	// uses the same catalog evaluator, including user-defined groups.
	type binding struct{ forced, applied, lastUser, need bool }
	streams := map[servicecatalog.LegacyKind]*binding{
		servicecatalog.LegacyStreamA: {forced: in.Settings.YouTubeViaVPN || modeAll, applied: in.Budgets.LastAppliedYouTube, lastUser: in.Budgets.LastUserYouTube},
		servicecatalog.LegacyStreamB: {forced: in.Settings.DiscordVia == "vpn" || modeAll, applied: in.Budgets.LastAppliedDiscord, lastUser: in.Budgets.LastUserDiscord},
	}
	zapretOK := in.Services.Zapret && !in.Settings.ZapretUserOff
	groups, reasons := map[string]string{}, map[string]string{}
	for _, g := range cat.PlannedGroups() {
		switch g.Class {
		case "stream":
			path, reason := evaluateStreamChain(in, g, modeAll, zapretOK)
			if old := streams[g.Legacy]; old != nil {
				if old.forced {
					path = string(PathVPN)
					reason = streamReason(modeAll, true, zapretOK, false)
				} else if path == string(PathZapret) && old.applied && !old.lastUser && in.Settings.StreamFallback {
					confirmed := false
					for _, e := range in.Health {
						if !in.Trial.Active && e.Fresh && e.Item == g.ID && e.State == HOK && (e.Path == "direct" || e.Path == "zapret") {
							confirmed = true
							break
						}
					}
					if !confirmed {
						path, reason = string(PathVPN), "awaiting_primary"
					}
				}
				old.need = path == "vpn" || path == "proxy" || path == "xray"
			}
			groups[g.ID], reasons[g.ID] = path, reason
		case "messenger":
			if g.Legacy == servicecatalog.LegacyMessenger && in.Settings.TelegramMode != "tgws" {
				g.OrderedPaths = []string{"xray"}
			}
			groups[g.ID], reasons[g.ID] = evaluateMessengerChain(in, g, modeAll && g.Legacy == servicecatalog.LegacyNone)
		}
	}
	first, second := streams[servicecatalog.LegacyStreamA], streams[servicecatalog.LegacyStreamB]
	ytNeed, dcNeed := first.need, second.need
	actions := hysteresisActions(in, first.forced, second.forced, ytNeed, dcNeed)
	return Decision{
		YouTubeViaVPN:   ytNeed,
		DiscordViaVPN:   dcNeed,
		Groups:          groups,
		Reasons:         reasons,
		Actions:         actions,
		MismatchSinceMS: hysteresisSince(in, ytNeed, dcNeed, len(actions) > 0),
	}
}

// evaluateStreamChain — цепочка группы потока из каталога: первый путь
// ordered_paths; для "zapret" — проверка доступности/измерений и
// резерв fallback при включённом stream-fallback. Цепочка без zapret
// (vpn/proxy/direct/…) фиксирована данными каталога.
func evaluateStreamChain(in Input, g servicecatalog.Group, modeAll, zapretOK bool) (string, string) {
	if modeAll {
		return string(PathVPN), "mode_all"
	}
	if len(g.OrderedPaths) == 0 {
		return string(PathNone), "empty_chain"
	}
	firstReason := "ok"
	for i, p := range g.OrderedPaths {
		// Резервные пути разрешены только при включённом stream-fallback;
		// первичный путь проверяется всегда.
		if i > 0 && !in.Settings.StreamFallback {
			break
		}
		ok, reason := pathAvailable(in, g, p, zapretOK, modeAll)
		if i == 0 {
			firstReason = reason
		}
		if ok {
			if i == 0 {
				return p, "ok"
			}
			return p, firstReason
		}
		// Неподдерживаемый путь не превращается в direct: идём дальше по
		// разрешённой цепочке (включая третий и последующие пути).
	}
	if firstReason == "" {
		firstReason = "unavailable"
	}
	return string(PathNone), firstReason
}

// evaluateMessengerChain — цепочка мессенджера из каталога.
func evaluateMessengerChain(in Input, g servicecatalog.Group, modeAll bool) (string, string) {
	if len(g.OrderedPaths) == 0 {
		return string(PathNone), "empty_chain"
	}
	firstReason := "ok"
	for i, p := range g.OrderedPaths {
		if i > 0 {
			// Записанный резервный путь применяется как резерв (прежняя
			// семантика fallback); при отказе открытия его проверит слой
			// фактического выхода.
			return p, firstReason
		}
		ok, reason := pathAvailable(in, g, p, in.Services.Zapret && !in.Settings.ZapretUserOff, modeAll)
		firstReason = reason
		if ok {
			return p, "ok"
		}
	}
	if firstReason == "" {
		firstReason = "unavailable"
	}
	return string(PathNone), firstReason
}

// pathAvailable проверяет доступность пути: механизм, возможности
// протокола и свежие измерения. Возвращает false и причину, если путь
// сейчас недоступен.
func pathAvailable(in Input, g servicecatalog.Group, p string, zapretOK bool, modeAll bool) (bool, string) {
	switch p {
	case string(PathZapret):
		if !zapretOK {
			return false, "zapret_off"
		}
		if in.Settings.StreamFallback && !in.Trial.Active && evidenceBad(in.Health, g.ID) {
			return false, "evidence_bad"
		}
		return true, "ok"
	case string(PathTgws):
		if in.Services.Tgws && !in.Settings.TgwsManualOff {
			return true, "ok"
		}
		return false, "tgws_down"
	case "vpn", "proxy", "xray":
		// Потоковая группа уже выбрала VPN-путь из своего каталога; для
		// мессенджера сохраняется прежняя проверка доступности xray.
		if g.Class == "messenger" && !(in.Services.VPN || modeAll) {
			return false, "xray_off"
		}
		return true, "ok"
	case string(PathDirect):
		return true, "ok"
	default:
		// Неизвестный механизм не подменяется direct.
		return false, "unsupported_path"
	}
}

// streamReason — причина решения группы по приоритету:
// mode_all > user > zapret_off > evidence_bad > ok.
func streamReason(modeAll, user, zapretOK, bad bool) string {
	switch {
	case modeAll:
		return "mode_all"
	case user:
		return "user"
	case !zapretOK:
		return "zapret_off"
	case bad:
		return "evidence_bad"
	default:
		return "ok"
	}
}

// evidenceBad — свежее плохое измерение товара на его собственном пути
// (zapret/direct). Чужой путь игнорируется; устаревшее — нет; unknown
// не выводится в bad.
func evidenceBad(health []Evidence, item string) bool {
	return evidenceBadPath(health, item, "zapret", "direct")
}

// evidenceBadPath — свежее плохое измерение пункта на одном из заданных
// путей.
func evidenceBadPath(health []Evidence, item string, paths ...string) bool {
	for _, e := range health {
		if e.Item != item || !e.Fresh || e.State != HBad {
			continue
		}
		for _, p := range paths {
			if e.Path == p {
				return true
			}
		}
	}
	return false
}

// hysteresisActions — действие reconfigure: намерение пользователя
// применяется сразу; автоматический переход (zapret_off/evidence_bad) —
// только после GraceMS с момента первого расхождения.
func hysteresisActions(in Input, ytUser, dcUser, ytNeed, dcNeed bool) []Action {
	lastYt, lastDc := in.Budgets.LastAppliedYouTube, in.Budgets.LastAppliedDiscord
	mismatch := ytNeed != lastYt || dcNeed != lastDc
	if !mismatch {
		return nil
	}
	// Намерение пользователя сравнивается с намерением прошлого такта:
	// возврат zapret-решения (fallback) не считается изменением пользователя.
	if ytUser != in.Budgets.LastUserYouTube || dcUser != in.Budgets.LastUserDiscord {
		return []Action{{Kind: ActReconfigureXray, Target: "xray", Reason: "user"}}
	}
	grace := in.Budgets.GraceMS
	if grace <= 0 {
		grace = graceMSDefault
	}
	since := in.Budgets.MismatchSinceMS
	if since == 0 {
		return nil // первый тик расхождения: отсчёт начинается сейчас
	}
	if in.Budgets.NowMS-since >= grace {
		return []Action{{Kind: ActReconfigureXray, Target: "xray", Reason: "stream_fallback"}}
	}
	return nil
}

// hysteresisSince — состояние гистерезиса для сохранения в бюджет:
// 0 — расхождения нет (или действие только что применено).
func hysteresisSince(in Input, ytNeed, dcNeed bool, acted bool) int64 {
	lastYt, lastDc := in.Budgets.LastAppliedYouTube, in.Budgets.LastAppliedDiscord
	mismatch := ytNeed != lastYt || dcNeed != lastDc
	if !mismatch || acted {
		return 0
	}
	if in.Budgets.MismatchSinceMS == 0 {
		return in.Budgets.NowMS // первый тик: зафиксировать начало
	}
	return in.Budgets.MismatchSinceMS
}
