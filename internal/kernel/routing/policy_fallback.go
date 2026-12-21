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

	var legacyA, legacyB, legacyMsg *servicecatalog.Group
	for i := range cat.Groups {
		switch cat.Groups[i].Legacy {
		case servicecatalog.LegacyStreamA:
			legacyA = &cat.Groups[i]
		case servicecatalog.LegacyStreamB:
			legacyB = &cat.Groups[i]
		case servicecatalog.LegacyMessenger:
			legacyMsg = &cat.Groups[i]
		}
	}

	// Намерение пользователя (применяется сразу, без гистерезиса):
	// явный флаг сервиса или режим «all».
	ytUser := in.Settings.YouTubeViaVPN || modeAll
	dcUser := in.Settings.DiscordVia == "vpn" || modeAll
	zapretOK := in.Services.Zapret && !in.Settings.ZapretUserOff

	// Во время trial zapret-пробы не считаются: evidence игнорируется.
	ytID, dcID := "", ""
	if legacyA != nil {
		ytID = legacyA.ID
	}
	if legacyB != nil {
		dcID = legacyB.ID
	}
	ytBad := in.Settings.StreamFallback && !in.Trial.Active && ytID != "" && evidenceBad(in.Health, ytID)
	dcBad := in.Settings.StreamFallback && !in.Trial.Active && dcID != "" && evidenceBad(in.Health, dcID)

	ytNeed := ytUser || modeAll || (in.Settings.StreamFallback && (!zapretOK || ytBad))
	dcNeed := dcUser || modeAll || (in.Settings.StreamFallback && (!zapretOK || dcBad))

	// Возврат с автоматического резерва требует подтверждения основного пути.
	hold := func(id string, applied, forced bool) bool {
		if !applied || forced || !in.Settings.StreamFallback || !zapretOK || id == "" {
			return false
		}
		for _, e := range in.Health {
			if !in.Trial.Active && e.Fresh && e.Item == id && e.State == HOK && (e.Path == "direct" || e.Path == "zapret") {
				return false
			}
		}
		return true
	}
	waitYT := !ytNeed && hold(ytID, in.Budgets.LastAppliedYouTube, in.Budgets.LastUserYouTube)
	waitDC := !dcNeed && hold(dcID, in.Budgets.LastAppliedDiscord, in.Budgets.LastUserDiscord)
	ytNeed = ytNeed || waitYT
	dcNeed = dcNeed || waitDC
	actions := hysteresisActions(in, ytUser, dcUser, ytNeed, dcNeed)

	groups := map[string]string{}
	reasons := map[string]string{}
	if legacyA != nil {
		groups[legacyA.ID] = streamGroup(ytNeed, zapretOK)
		reasons[legacyA.ID] = streamReason(modeAll, ytUser, zapretOK, ytBad)
		if waitYT {
			reasons[legacyA.ID] = "awaiting_primary"
		}
	}
	if legacyB != nil {
		groups[legacyB.ID] = streamGroup(dcNeed, zapretOK)
		reasons[legacyB.ID] = streamReason(modeAll, dcUser, zapretOK, dcBad)
		if waitDC {
			reasons[legacyB.ID] = "awaiting_primary"
		}
	}
	// Telegram (P1.5.1, legacy-привязка): tgws-режим при работающем
	// tg-ws-proxy и не выключенном вручную; иначе откат на xray (reason
	// tgws_down); в xray-режиме при выключенном Xray пути нет (none).
	if legacyMsg != nil {
		id := legacyMsg.ID
		switch {
		case in.Settings.TelegramMode == "tgws" && in.Services.Tgws && !in.Settings.TgwsManualOff:
			groups[id] = string(PathTgws)
			reasons[id] = "ok"
		case in.Settings.TelegramMode == "tgws":
			groups[id] = "xray"
			reasons[id] = "tgws_down"
		case in.Services.VPN:
			groups[id] = "xray"
			reasons[id] = "ok"
		default:
			groups[id] = string(PathNone)
			reasons[id] = "xray_off"
		}
	}
	// Остальные группы каталога (demo_media, пользовательские): цепочка
	// ordered_paths из данных каталога, без сравнения имён.
	for _, g := range cat.PlannedGroups() {
		if _, done := groups[g.ID]; done {
			continue
		}
		switch g.Class {
		case "stream":
			groups[g.ID], reasons[g.ID] = evaluateStreamChain(in, g, modeAll, zapretOK)
		case "messenger":
			groups[g.ID], reasons[g.ID] = evaluateMessengerChain(in, g, modeAll)
		}
	}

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
	primary := g.OrderedPaths[0]
	fallback := g.Fallback
	if fallback == "" && len(g.OrderedPaths) > 1 {
		fallback = g.OrderedPaths[len(g.OrderedPaths)-1]
	}
	switch primary {
	case string(PathZapret):
		bad := in.Settings.StreamFallback && !in.Trial.Active && evidenceBad(in.Health, g.ID)
		if in.Settings.StreamFallback && (!zapretOK || bad) {
			return fallback, streamReason(false, false, zapretOK, bad)
		}
		if zapretOK {
			return string(PathZapret), "ok"
		}
		return string(PathNone), streamReason(false, false, false, bad)
	case string(PathTgws):
		if in.Services.Tgws && !in.Settings.TgwsManualOff {
			return string(PathTgws), "ok"
		}
		return fallback, "tgws_down"
	default:
		return primary, "ok"
	}
}

// evaluateMessengerChain — цепочка мессенджера из каталога.
func evaluateMessengerChain(in Input, g servicecatalog.Group, modeAll bool) (string, string) {
	if len(g.OrderedPaths) == 0 {
		return string(PathNone), "empty_chain"
	}
	primary := g.OrderedPaths[0]
	fallback := g.Fallback
	if fallback == "" && len(g.OrderedPaths) > 1 {
		fallback = g.OrderedPaths[len(g.OrderedPaths)-1]
	}
	switch primary {
	case string(PathTgws):
		if in.Services.Tgws && !in.Settings.TgwsManualOff {
			return string(PathTgws), "ok"
		}
		return fallback, "tgws_down"
	case "vpn", "proxy", "xray":
		if in.Services.VPN || modeAll {
			return primary, "ok"
		}
		return string(PathNone), "xray_off"
	default:
		return primary, "ok"
	}
}

// streamGroup — путь группы: vpn по необходимости, иначе zapret, если
// он точно работает, иначе none (защитный случай: fallback выключен,
// zapret выключен — переключения всё равно не происходит).
func streamGroup(need, zapretOK bool) string {
	switch {
	case need:
		return string(PathVPN)
	case zapretOK:
		return string(PathZapret)
	default:
		return string(PathNone)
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
