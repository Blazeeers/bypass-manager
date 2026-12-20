package routing

// Политика P0 — stream-fallback (QWEN-BYPASS-PLAN §P0.6.1): YouTube и
// Discord переводятся на VPN при выключенном zapret или при свежем
// плохом измерении этого пути; переход — только через гистерезис
// (GraceMS, по умолчанию 45 с). Намерение пользователя применяется
// сразу. Во время trial zapret-измерения не считаются.

// graceMSDefault — гистерезис по умолчанию, если бюджет не задал.
const graceMSDefault int64 = 45 * 1000

func policyStreamFallback(in Input) Decision {
	modeAll := in.Settings.Mode == "all"
	// Намерение пользователя (применяется сразу, без гистерезиса):
	// явный флаг сервиса или режим «all».
	ytUser := in.Settings.YouTubeViaVPN || modeAll
	dcUser := in.Settings.DiscordVia == "vpn" || modeAll
	zapretOK := in.Services.Zapret && !in.Settings.ZapretUserOff

	// Во время trial zapret-пробы не считаются: evidence игнорируется.
	ytBad := in.Settings.StreamFallback && !in.Trial.Active && evidenceBad(in.Health, "youtube")
	dcBad := in.Settings.StreamFallback && !in.Trial.Active && evidenceBad(in.Health, "discord")

	ytNeed := ytUser || modeAll || (in.Settings.StreamFallback && (!zapretOK || ytBad))
	dcNeed := dcUser || modeAll || (in.Settings.StreamFallback && (!zapretOK || dcBad))

	actions := hysteresisActions(in, ytUser, dcUser, ytNeed, dcNeed)
	// Тумблер zapret (P1.2.1): пользователь выключил — остановить службу.
	if in.Settings.ZapretUserOff && in.Services.Zapret {
		actions = append([]Action{{Kind: ActServiceStop, Target: "zapret", Reason: "user_off"}}, actions...)
	}

	groups := map[string]string{}
	reasons := map[string]string{}
	groups["youtube"] = streamGroup(ytNeed, zapretOK)
	reasons["youtube"] = streamReason(modeAll, ytUser, zapretOK, ytBad)
	groups["discord"] = streamGroup(dcNeed, zapretOK)
	reasons["discord"] = streamReason(modeAll, dcUser, zapretOK, dcBad)
	if in.Settings.TelegramMode == "tgws" && in.Services.Tgws {
		groups["telegram"] = string(PathTgws)
	} else {
		groups["telegram"] = "xray"
	}
	reasons["telegram"] = "ok"

	return Decision{
		YouTubeViaVPN:   ytNeed,
		DiscordViaVPN:   dcNeed,
		Groups:          groups,
		Reasons:         reasons,
		Actions:         actions,
		MismatchSinceMS: hysteresisSince(in, ytNeed, dcNeed, len(actions) > 0),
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
	for _, e := range health {
		if e.Item != item || !e.Fresh {
			continue
		}
		if e.Path != "zapret" && e.Path != "direct" {
			continue
		}
		if e.State == HBad {
			return true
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
