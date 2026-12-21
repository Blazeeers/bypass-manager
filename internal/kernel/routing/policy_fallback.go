package routing

import "github.com/Blazeeers/bypass-manager/internal/domain/servicecatalog"

// Политика P0 — stream-fallback (QWEN-BYPASS-PLAN §P0.6.1): каждая
// группа каталога проходит одну цепочку ordered_paths с проверкой
// доступности путей; резерв stream-групп — при включённом stream-fallback
// и через гистерезис (GraceMS, по умолчанию 45 с; cooldown после
// действия — groupCooldownMS). Намерение пользователя применяется
// сразу. Таймеры, cooldown и последний успех — строго по группе
// (GroupStates по стабильному ID). Старые поля Budgets переводятся в
// модель и обратно единственным адаптером compat.go.

// graceMSDefault — гистерезис по умолчанию, если бюджет не задал.
const graceMSDefault int64 = 45 * 1000

// groupCooldownMS — пауза автоматических действий одной группы после
// отправленного reconfigure.
const groupCooldownMS int64 = 30 * 1000

func catalogOf(in Input) servicecatalog.Catalog {
	if len(in.Catalog.Groups) == 0 {
		return servicecatalog.Builtin()
	}
	return in.Catalog
}

func policyStreamFallback(in Input) Decision {
	cat := catalogOf(in)
	modeAll := in.Settings.Mode == "all" || in.Settings.TunEnabled
	zapretOK := in.Services.Zapret && !in.Settings.ZapretUserOff
	now := in.Budgets.NowMS
	grace := in.Budgets.GraceMS
	if grace <= 0 {
		grace = graceMSDefault
	}

	gs := MigrateLegacyGroups(in)
	groups, reasons := map[string]string{}, map[string]string{}
	var actions []Action

	for _, raw := range cat.PlannedGroups() {
		g := AdaptGroup(in, raw)
		st := gs[g.ID]
		// Forced legacy-групп пересчитывается адаптером из текущих настроек
		// каждый такт (а не только при первичной миграции): снятое намерение
		// не оставляет группу навсегда forced в обход гистерезиса. Состояние
		// не-legacy групп не трогаем.
		if forcedValue, legacy := legacyForced(in, g); legacy {
			st.Forced = forcedValue
		}

		userPath := deriveUserIntent(in, g, st)
		userChanged := false
		switch {
		case userPath != "":
			userChanged = userPath != st.User
		case st.User != "":
			// Пользователь снял ранее выраженное намерение.
			userChanged = true
		}
		forced := st.Forced || (g.Class == "stream" && modeAll)

		desired, reason := evaluateGroupChain(in, g, userPath, modeAll, zapretOK)
		if awaitingPrimary(in, g, st, desired, userPath) {
			desired, reason = string(PathVPN), "awaiting_primary"
		}
		st.Desired = desired
		st.Need = pathNeedsVPN(desired)
		switch {
		case userPath != "":
			st.Intent = "user"
		case st.Forced:
			st.Intent = "forced"
		default:
			st.Intent = "auto"
		}

		actReason := ""
		switch {
		case st.Applied == "" || desired == st.Applied ||
			(desired == string(PathNone) && !pathNeedsVPN(st.Applied)):
			// Совпадение (или группа ещё не применялась, или путь
			// недоступен, а применён не-VPN путь — переключать движок
			// нечего): фиксируем применённый путь, сбрасываем таймер и
			// cooldown.
			if st.Applied == "" {
				st.Applied = desired
			}
			st.MismatchMS = 0
			st.LastSuccessMS = now
			st.CooldownUntilMS = 0
			st.User = userPath
			st.Reason = reason
		case userChanged || userPath != "":
			// Намерение пользователя применяется сразу, без гистерезиса;
			// запоминаем его, чтобы снятие намерения тоже было изменением
			// пользователя (возврат на первичный путь без ожидания проб).
			actReason = "user"
			st.User = userPath
			st.MismatchMS = 0
			st.CooldownUntilMS = now + groupCooldownMS
			st.Reason = "user"
		case forced:
			actReason = "forced"
			st.MismatchMS = 0
			st.CooldownUntilMS = now + groupCooldownMS
			st.Reason = "forced"
		case st.MismatchMS == 0:
			// Первый тик расхождения: таймер стартует сейчас.
			st.MismatchMS = now
			st.Reason = "hysteresis"
		case now-st.MismatchMS >= grace && now >= st.CooldownUntilMS:
			actReason = "stream_fallback"
			st.MismatchMS = 0
			st.CooldownUntilMS = now + groupCooldownMS
			st.Reason = reason
		default:
			if now-st.MismatchMS >= grace {
				st.Reason = "cooldown"
			} else {
				st.Reason = "hysteresis"
			}
		}
		if actReason != "" {
			actions = append(actions, Action{Kind: ActReconfigureXray, Target: "xray", Group: g.ID, Reason: actReason})
		}

		gs[g.ID] = st
		groups[g.ID] = desired
		reasons[g.ID] = reason
	}

	gsOut := make(GroupStates, len(gs))
	for id, st := range gs {
		gsOut[id] = st
	}
	d := Decision{
		Groups:      groups,
		Reasons:     reasons,
		GroupStates: gsOut,
		Actions:     actions,
	}
	LegacyView(&d, in, gsOut)
	return d
}

// evaluateGroupChain — единая цепочка ordered_paths для группы:
// stream — резерв i>0 только при StreamFallback; messenger — резерв
// применяется сразу (прежняя семантика); при пустом результате —
// PathNone с причиной первого недоступного пути.
func evaluateGroupChain(in Input, g servicecatalog.Group, userPath string, modeAll, zapretOK bool) (string, string) {
	if g.Class == "messenger" {
		return evaluateMessengerChain(in, g, modeAll && g.Legacy == servicecatalog.LegacyNone)
	}
	if modeAll {
		return string(PathVPN), "mode_all"
	}
	if userPath != "" {
		return userPath, "user"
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

// awaitingPrimary — прежнее правило подтверждения возврата на zapret:
// группа, применённая через vpn, возвращается на zapret только при
// свежей ok-пробе direct/zapret (кроме явного намерения пользователя).
func awaitingPrimary(in Input, g servicecatalog.Group, st GroupState, desired, userPath string) bool {
	if g.Class != "stream" || desired != string(PathZapret) || st.Applied != string(PathVPN) {
		return false
	}
	if !in.Settings.StreamFallback || in.Trial.Active {
		return false
	}
	if userPath != "" || st.User != "" || st.Forced {
		return false
	}
	for _, e := range in.Health {
		if e.Item == g.ID && e.Fresh && e.State == HOK &&
			(e.Path == string(PathDirect) || e.Path == string(PathZapret)) {
			return false
		}
	}
	return true
}

// pathNeedsVPN — путь требует VPN-оверрайда (прежнее old.need).
func pathNeedsVPN(path string) bool {
	return path == string(PathVPN) || path == "proxy" || path == "xray"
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
