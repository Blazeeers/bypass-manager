//go:build lab

package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/daemon"
)

func writeOutputs(rc runConfig, rep *BenchReport) error {
	if dir := filepath.Dir(rc.Out); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	jb, err := json.MarshalIndent(rep, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(rc.Out, append(jb, '\n'), 0o644); err != nil {
		return err
	}
	md := renderMarkdown(rep)
	if dir := filepath.Dir(rc.MD); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	return os.WriteFile(rc.MD, []byte(md), 0o644)
}

func statRange(s Stat, prec int) string {
	if s.N == 0 {
		return "—"
	}
	return fmt.Sprintf("%.*f [%.*f..%.*f]", prec, s.Median, prec, s.Min, prec, s.Max)
}

func mb(b uint64) float64 { return float64(b) / 1048576 }

func renderMarkdown(rep *BenchReport) string {
	var b strings.Builder
	w := func(format string, args ...any) { fmt.Fprintf(&b, format, args...) }

	w("# Нагрузочный стенд автоматики — результаты\n\n")
	w("Сгенерировано: %s · Go: `%s` · ОС: `%s` · логических ядер: %d\n\n", rep.GeneratedAt, rep.GoVersion, rep.OS, rep.NumCPU)
	w("Команда запуска (файл перезаписывается каждым прогоном):\n\n```\n%s\n```\n\n", rep.Command)
	w("**Тракты (один и тот же генератор и приёмник, отдельные процессы):**\n\n")
	for _, v := range reportVariants(rep) {
		w("- **%s** — %s\n", v, rep.Variants[v])
	}
	w("\n")

	w("## Условия прогона\n\n| Параметр | Значение |\n|---|---|\n")
	w("| seed | %d |\n| scale | %g |\n| повторов на сценарий | %d |\n| прогрев перед каждым замером | %d мс |\n| сценариев | %d |\n| long включён | %v |\n\n",
		rep.Seed, rep.Scale, rep.Repeats, rep.WarmupMs, len(rep.Scenarios), rep.Long)

	w("## Сценарии: план и фактические длительности\n\n")
	w("| Сценарий | Нагрузка | План, с | Факт. длительность замера, с | Прогрев, с | Масштаб |\n|---|---|---:|---:|---:|---:|\n")
	for _, sc := range rep.Scenarios {
		w("| %s | %s | %.0f | %.2f | %.2f | %g |\n", sc, rep.Plan[sc], rep.PlannedSec[sc], rep.EffectiveSec[sc], float64(rep.WarmupMs)/1000, rep.Scale)
	}
	w("\n")

	// --- агрегат по сценариям ---
	w("## Сводка по сценариям (медиана [min..max] по повторам)\n\n")
	for _, sa := range rep.Aggregate {
		w("### %s\n\n", sa.Scenario)
		w("| Путь | CPU, п.п. | RSS пик, МБ | Горутин пик | Байт/с | p50, мс | p95, мс | p99, мс | Ошибки |\n|---|---|---|---|---|---|---|---|---|\n")
		for _, v := range reportVariants(rep) {
			va, ok := sa.Variants[v]
			if !ok {
				continue
			}
			w("| %s | %s | %s | %s | %s | %s | %s | %s | %s |\n", v,
				statRange(va.CPUPct, 3), statRange(va.RSSPeakMB, 2), statRange(va.GoroutinesPeak, 0),
				statRange(va.BytesPerSec, 0), statRange(va.P50Ms, 3), statRange(va.P95Ms, 3), statRange(va.P99Ms, 3),
				statRange(va.Errors, 0))
		}
		w("\n")
		if sa.Scenario == "lowrate" {
			if _, hasE := sa.Variants["E"]; hasE {
				w("_Вариант E (lowrate): нули в строке E этой сводки — CPU/RSS/байты/латентности процесса стенда в режиме E не измеряются; метрики, временная шкала (Б/с, RTT/jitter мс, потери/sample) и проверки — в разделе «Вариант E: низкая скорость при хорошем ping (§4)»._\n\n")
			}
		}
	}

	w("## Цена аналитики (C−B) и полная добавочная стоимость (C−A)\n\n")
	w("| Сценарий | C−B CPU, п.п. | C−A CPU, п.п. | C−B p50, мс | C−B p95, мс | C−B p99, мс | C−B RSS пик, МБ |\n|---|---|---|---|---|---|---|\n")
	for _, sa := range rep.Aggregate {
		w("| %s | %s | %s | %s | %s | %s | %s |\n", sa.Scenario,
			statRange(sa.DeltaCPU_CminusB, 4), statRange(sa.DeltaCPU_CminusA, 4),
			statRange(sa.DeltaP50_CminusB, 3), statRange(sa.DeltaP95_CminusB, 3), statRange(sa.DeltaP99_CminusB, 3), statRange(sa.DeltaRSS_CminusB, 2))
	}
	w("\n")

	// --- throttle phases ---
	for _, sa := range rep.Aggregate {
		if sa.Scenario != "throttle" {
			continue
		}
		w("### throttle — фазы (медиана по повторам)\n\n")
		w("Эхо-байты/с — сколько байт прошло через лимитер приёмника за фазу, делённое на длительность фазы (главный показатель темпа). recv Б/с — сколько байт генератор получил эхом обратно за фазу. goodput — оценка quality.Tracker.Goodput(окно 30 с) в C на конец измерения.\n\n")
		w("| Путь | Фаза 1 длит., мс | Ф1 эхо Б/с | Ф1 recv Б/с | Ф1 p50/p95/p99, мс | Фаза 2 длит., мс | Ф2 эхо Б/с | Ф2 recv Б/с | Ф2 p50/p95/p99, мс |\n|---|---|---|---|---|---|---|---|---|\n")
		for _, v := range reportVariants(rep) {
			var e1, e2, r1, r2, p50a, p95a, p99a, p50b, p95b, p99b, d1, d2 []float64
			for _, r := range rep.Results {
				if r.Scenario != "throttle" || r.Variant != v || len(r.Phases) < 2 {
					continue
				}
				e1 = append(e1, r.Phases[0].EchoRateBps)
				e2 = append(e2, r.Phases[1].EchoRateBps)
				r1 = append(r1, r.Phases[0].RecvRateBps)
				r2 = append(r2, r.Phases[1].RecvRateBps)
				p50a = append(p50a, r.Phases[0].Latency.P50Ms)
				p95a = append(p95a, r.Phases[0].Latency.P95Ms)
				p99a = append(p99a, r.Phases[0].Latency.P99Ms)
				p50b = append(p50b, r.Phases[1].Latency.P50Ms)
				p95b = append(p95b, r.Phases[1].Latency.P95Ms)
				p99b = append(p99b, r.Phases[1].Latency.P99Ms)
				d1 = append(d1, float64(r.Phases[0].DurationMs))
				d2 = append(d2, float64(r.Phases[1].DurationMs))
			}
			if len(e1) == 0 {
				continue
			}
			w("| %s | %.0f | %.0f | %.0f | %.2f / %.2f / %.2f | %.0f | %.0f | %.0f | %.2f / %.2f / %.2f |\n", v,
				statOf(d1).Median, statOf(e1).Median, statOf(r1).Median, statOf(p50a).Median, statOf(p95a).Median, statOf(p99a).Median,
				statOf(d2).Median, statOf(e2).Median, statOf(r2).Median, statOf(p50b).Median, statOf(p95b).Median, statOf(p99b).Median)
		}
		w("\n")
	}

	// --- вариант D ---
	w("## Вариант D: PlanFlow, пробы, TTFB резерва и освобождение ресурсов\n\n")
	anyD := false
	for _, r := range rep.Results {
		if r.Variant != "D" || r.D == nil {
			continue
		}
		if !anyD {
			w("| Сценарий | Повтор | Решения (TCP/UDP) | Switches | switchAt, мс | ReserveFlows | TTFB резерва: N / p50 / p95 / p99, мс | Пробы: запросы/запуски/попытки/ok/fail/skip | Причины пропусков | Байты проб: TCP/UDP; UDP-пакеты | Гор. base/after | FD base/peak/after | Active до/после | UDP до/после | Flows после | Stop, мс | Released |\n|---|---:|---|---:|---:|---:|---|---|---|---|---|---|---|---|---:|---|\n")
			anyD = true
		}
		d := r.D
		ttfb := "—"
		if d.ReserveTTFB.N > 0 {
			ttfb = fmt.Sprintf("%d / %.2f / %.2f / %.2f", d.ReserveTTFB.N, d.ReserveTTFB.P50Ms, d.ReserveTTFB.P95Ms, d.ReserveTTFB.P99Ms)
		}
		rel := "да"
		if !d.Released {
			rel = "нет"
			if d.ReleaseNote != "" {
				rel += " (" + d.ReleaseNote + ")"
			}
		}
		w("| %s | %d | %d (%d/%d) | %d | %d | %d | %s | %d/%d/%d/%d/%d/%d | %s | %d/%d; %d | %d/%d | %d/%d/%d | %d/%d | %d/%d | %d | %d | %s |\n",
			r.Scenario, r.Repeat, d.Decisions, d.DecisionsTCP, d.DecisionsUDP, d.Switches, d.SwitchAtMs, d.ReserveFlows, ttfb,
			d.Counters.QualityRequests, d.Counters.QualityRuns, d.Counters.Attempts, d.Counters.OK, d.Counters.Failed, d.Counters.Skipped,
			mdCounters(d.Counters), d.Counters.TCPBytes, d.Counters.UDPBytes, d.Counters.UDPPackets,
			d.GoroutinesBase, d.GoroutinesAfterClose, d.FDsBase, d.FDsPeak, d.FDsAfterClose,
			d.ActiveBefore, d.ActiveAfter, d.UDPBefore, d.UDPAfter, d.FlowsAfterClose, d.StopMs, rel)
	}
	if !anyD {
		w("_Нет данных: вариант D не запускался._\n")
	} else {
		w("Для сценария long: Decisions/Switches/ReserveFlows, счётчики проб, ReserveTTFB/ProxyTTFB — суммы и объединённая выборка по всем циклам; Active/UDP/Flows/ReleaseNote — худшее по циклам (max / первая причина); SwitchAtMs = 0 (у каждого цикла своя сессия); GoroutinesBase/FDsBase — первый цикл, GoroutinesAfterClose/FDsAfterClose/FDsPeak — последний цикл и пик серии.\n")
	}
	w("\n")

	// --- вариант E (§4) ---
	anyE := false
	for _, r := range rep.Results {
		if r.Variant != "E" || r.E == nil {
			continue
		}
		e := r.E
		if !anyE {
			w("## Вариант E: низкая скорость при хорошем ping (§4)\n\n")
			w("Единая конфигурация: окна 5 с, 3 плохих окна подряд при подтверждённом спросе, минимум 30 с между переключениями, 3 хороших окна для восстановления (StarterClassifierConfig). Единицы: скорость — байт/с, RTT/jitter — мс, потери — доля 0..1 с размером выборки loss_sample.\n\n")
			w("### Временная шкала (loopback)\n\n")
			w("| Фаза | t, мс | Состояние direct | direct Б/с | proxy Б/с | RTT direct, мс | Jitter direct, мс | Loss direct / sample | Событие |\n|---|---:|---|---:|---:|---:|---:|---|---|\n")
			for _, p := range e.Timeline {
				w("| %s | %d | %s | %s | %s | %s | %s | %s | %s |\n", p.Phase, p.AtMs, p.DirectState, fnum(p.DirectBps), fnum(p.ProxyBps), fnum(p.DirectRTTMS), fnum(p.DirectJitterMS), lossStr(p.DirectLoss, p.DirectLossSample), p.Event)
			}
			w("\n### Попытки новых потоков\n\n")
			w("| Фаза | Режим | Primary | Причина PlanFlow | Получено, байт | Скорость, Б/с | Длительность, мс |\n|---|---|---|---|---:|---:|---:|\n")
			for _, at := range e.Attempts {
				w("| %s | %s | %s | %s | %d | %.0f | %d |\n", at.Phase, at.Mode, at.Primary, at.Reason, at.BytesRecv, at.Bps, at.DurationMs)
			}
			if len(e.UDP) > 0 {
				w("\n### Управляемые UDP-последовательности (нумерованные пакеты)\n\n")
				w("| Выход | Ответчик | RTT, мс | Jitter, мс | Потери | Sample (sent) | Получено | Переставлено | Дубли | Пакетов принято ответчиком | Отброшено политикой |\n|---|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|\n")
				for _, u := range e.UDP {
					w("| %s | %s | %.2f | %.2f | %.4f | %d | %d | %d | %d | %d | %d |\n", u.Exit, u.Responder, u.RTTMS, u.JitterMS, u.Loss, u.LossSample, u.Received, u.Reordered, u.Duplicated, u.RespReceived, u.RespDropped)
				}
			}
			w("\n### Счётчики и решения\n\n")
			w("- фактическая стена прогона E: **%d мс (%.1f с)** (wallMs); колонка «Факт. длительность замера» в таблице сценариев выше — EffectiveSec, плановая длительность %.0f с, а не факт\n", r.WallMs, float64(r.WallMs)/1000, rep.EffectiveSec[r.Scenario])
			w("- простой: probes=%d попыток=%d пропусков=%d; запросов сравнения=%d; ключей классификатора=0 ожидается; degraded-событий=%d\n", e.IdleCounters.ScheduledProbes, e.IdleCounters.Attempts, e.IdleCounters.Skipped, e.IdleCounters.QualityRequests, e.IdleDegraded)
			w("- малый поток (2 КиБ/с): проба попыток=%d; degraded=%d; состояние direct=%s; скорость direct=%s Б/с\n", e.SmallCounters.Attempts, e.SmallDegraded, e.SmallState, fnum(e.SmallDirectBps))
			w("- счётчики проб **только авто-этапа** (пассивный классификатор): лимит=%d байт, TCP=%d UDP=%d, попыток=%d ok=%d fail=%d skip=%d\n", e.BudgetLimit, e.Counters.TCPBytes, e.Counters.UDPBytes, e.Counters.Attempts, e.Counters.OK, e.Counters.Failed, e.Counters.Skipped)
			w("- счётчики проб **UDP-этапа** (активные нумерованные серии через оба выхода): UDP=%d байт / %d пакетов, попыток=%d ok=%d fail=%d skip=%d (проверка «UDP: активные пробы в рамках бюджета»)\n", e.UDPCounters.UDPBytes, e.UDPCounters.UDPPackets, e.UDPCounters.Attempts, e.UDPCounters.OK, e.UDPCounters.Failed, e.UDPCounters.Skipped)
			w("- решения PlanFlow по primary: %s; по причинам: %s\n", mdMapInt(e.Decisions), mdMapInt(e.Reasons))
			w("- освобождение ресурсов: Released=%v\n\n", e.Released)
			anyE = true
		}
	}
	if anyE {
		w("### Проверки варианта E\n\n")
		w("| Проверка | Ожидание | Измерено | Итог |\n|---|---|---|---|\n")
		for _, r := range rep.Results {
			if r.Variant != "E" || r.E == nil {
				continue
			}
			for _, c := range r.E.Checks {
				w("| %s | %s | %s | %s |\n", c.Check, c.Target, c.Measured, c.Pass)
			}
		}
		w("\n")
	}

	// --- варианты F/G (§6) ---
	anyF := false
	for _, r := range rep.Results {
		if (r.Variant == "F" || r.Variant == "G") && r.F != nil {
			anyF = true
			break
		}
	}
	if anyF {
		w("## Варианты F/G: existing_proxy с реальным движком (§6)\n\n")
		w("%s\n\n", "F — автоматический режим (automation automatic, PlanFlow на каждый поток, unknown_destinations=default_path, default_path=proxy); G — ручной режим (automation manual, default_path=proxy, активные пробы запрещены). Выход proxy — отдельный процесс реального движка xray/sing-box (SOCKS5 127.0.0.1 с логином/паролем), поднятый стендом; клиент-генератор запускается без proxy-переменных окружения. Ядро (процесс стенда: flowproxy + AdaptiveSession), helper (echo-приёмник стенда) и движок измеряются отдельно. Сравнение начала и конца — медианы первого и последнего окна покоя одинаковой длины; рост >10% при значимой абсолютной дельте — FAIL; зависшие потоки/аренда в покое — FAIL.")

		w("### F/G — сводка по замерам\n\n")
		w("| Сценарий | Вар. | Режим | Движок | PID движка | Helper PID | Сэмпл/окно/нагрузка/стена, мс | Решения (TCP/UDP) | p50/p95/p99 решения, мс | p50/p95/p99 генератора, мс | Пробы: sched/attempts/QR | Байты проб TCP/UDP | Бюджет, Б | Released | Проверок да/нет |\n|---|---|---|---|---:|---:|---|---|---|---|---|---|---:|---|---|\n")
		for _, r := range rep.Results {
			if (r.Variant != "F" && r.Variant != "G") || r.F == nil {
				continue
			}
			f := r.F
			yes, no := 0, 0
			for _, c := range f.Checks {
				if c.Pass == "да" {
					yes++
				} else if c.Pass == "нет" {
					no++
				}
			}
			rel := "да"
			if !f.Released {
				rel = "нет"
				if f.ReleaseNote != "" {
					rel += " (" + f.ReleaseNote + ")"
				}
			}
			w("| %s | %s | %s | %s %s | %d | %d | %d / %d / %d / %d | %d (%d/%d) | %.4f / %.4f / %.4f (N=%d) | %.3f / %.3f / %.3f (N=%d) | %d/%d/%d | %d / %d | %d | %s | %d/%d |\n",
				r.Scenario, r.Variant, f.Mode, f.Engine, f.EngineVersion, f.EnginePID, f.HelperPID,
				f.SampleMs, f.WindowMs, f.LoadMs, f.TotalMs,
				f.Decisions, f.DecisionsTCP, f.DecisionsUDP,
				f.DecisionLatency.P50Ms, f.DecisionLatency.P95Ms, f.DecisionLatency.P99Ms, f.DecisionLatency.N,
				r.P50Ms, r.P95Ms, r.P99Ms, r.LatencyN,
				f.Counters.ScheduledProbes, f.Counters.Attempts, f.Counters.QualityRequests,
				f.Counters.TCPBytes, f.Counters.UDPBytes, f.BudgetLimit, rel, yes, no)
		}
		w("\n")

		w("### F/G — живая память Go после GC\n\n")
		w("| Сценарий | Вариант | До, байт | После, байт | Разница, байт | Циклы GC |\n|---|---|---:|---:|---:|---:|\n")
		for _, r := range rep.Results {
			if f := r.F; f != nil {
				w("| %s | %s | %d | %d | %+d | %d |\n", r.Scenario, r.Variant, f.LiveBefore, f.LiveAfter, int64(f.LiveAfter)-int64(f.LiveBefore), f.GCCount)
			}
		}
		w("\n")
		w("### F/G — сравнение начала и конца (окна покоя равной длины)\n\n")
		w("| Сценарий | Вар. | Роль | Метрика | Начало | Конец | Δ | Δ %% | Пол (абс.) | Итог |\n|---|---|---|---|---:|---:|---:|---:|---:|---|\n")
		for _, r := range rep.Results {
			if (r.Variant != "F" && r.Variant != "G") || r.F == nil {
				continue
			}
			f := r.F
			for _, g := range f.Growth {
				w("| %s | %s | %s | %s | %.2f | %.2f | %+.2f | %+.1f%% | %.0f | %s |\n",
					r.Scenario, r.Variant, g.Role, g.Metric, g.First, g.Last, g.AbsDelta, g.Pct, g.AbsFloor, g.Pass)
			}
		}
		w("\n")

		w("### F/G — ресурсы по сэмплам (интервал из колонки «Сэмпл», мс)\n\n")
		for _, r := range rep.Results {
			if (r.Variant != "F" && r.Variant != "G") || r.F == nil {
				continue
			}
			f := r.F
			w("#### %s / %s (%s, движок %s, pid %d)\n\n", r.Scenario, r.Variant, f.Mode, f.Engine, f.EnginePID)
			w("- окна покоя: начало [%d..%d] мс, конец [%d..%d] мс, длина %d мс; сэмплов ядра: %d, helper: %d, движка: %d\n",
				f.WindowBeforeStartMs, f.WindowBeforeEndMs, f.WindowAfterStartMs, f.WindowAfterEndMs, f.WindowMs, len(f.Samples), len(f.Helper), len(f.EngineSamples))
			w("- ядро (процесс стенда): %s\n", mdCoreSummary(f.Samples))
			w("- helper (echo стенда, pid %d): %s%s\n", f.HelperPID, mdRoleSummary(f.Helper), mdErrSuffix(f.HelperError))
			w("- движок (%s, pid %d): %s%s\n", f.Engine, f.EnginePID, mdRoleSummary(f.EngineSamples), mdErrSuffix(f.EngineError))
			w("- proxy-переменных убрано из окружения генератора: %d, осталось: %d; движок: %q; путь: %s\n", f.GenProxyEnvStripped, f.GenProxyEnvLeft, f.EngineBin, f.EngineSocksAddr)
			w("- решения PlanFlow по primary: %s; причины: %s; после Close: flows=%d, goroutines %d→%d, handles %d→%d (пик %d)\n\n",
				mdMapInt(f.ByPrimary), mdMapInt(f.ByReason), f.FlowsAfterClose, f.GoroutinesBase, f.GoroutinesAfterClose, f.FDsBase, f.FDsAfterClose, f.FDsPeak)

			samples := f.Samples
			limit := 30
			step := 1
			note := ""
			if len(samples) > limit {
				step = (len(samples) + limit - 1) / limit
				note = fmt.Sprintf(" (ряд сокращён до каждого %d-го сэмпла; полный ряд — в JSON, поле f.samples)", step)
			}
			w("| t, мс | ядро CPU, п.п. | ядро RSS, МБ | heap, МБ | гор. | handles | threads | flows (TCP/UDP) | keys | sched/att/b | helper CPU | helper RSS, МБ | helper handles/threads | движок CPU | движок RSS, МБ | движок handles/threads |\n|---:|---:|---:|---:|---:|---:|---:|---|---:|---|---:|---:|---|---:|---:|---|\n")
			_ = note
			for i, s := range samples {
				if step > 1 && i%step != 0 && i != len(samples)-1 {
					continue
				}
				hc, hr, hht := "—", "—", "—"
				if rs := roleAt(f.Helper, s.AtMs); rs != nil {
					hc = fmt.Sprintf("%.3f", rs.CPUPct)
					hr = fmt.Sprintf("%.2f", mb(rs.RSSBytes))
					hht = fmt.Sprintf("%d/%d", rs.Handles, rs.Threads)
				}
				ec, er, eht := "—", "—", "—"
				if rs := roleAt(f.EngineSamples, s.AtMs); rs != nil {
					ec = fmt.Sprintf("%.3f", rs.CPUPct)
					er = fmt.Sprintf("%.2f", mb(rs.RSSBytes))
					eht = fmt.Sprintf("%d/%d", rs.Handles, rs.Threads)
				}
				w("| %d | %.3f | %.2f | %.2f | %d | %d | %d | %d (%d/%d) | %d | %d/%d/%d | %s | %s | %s | %s | %s | %s |\n",
					s.AtMs, s.CPUPct, mb(s.RSSBytes), mb(s.HeapAllocBytes), s.Goroutines, s.Handles, s.Threads,
					s.Flows, s.ActiveTCP, s.ActiveUDP, s.TrackerKeys,
					s.ScheduledProbes, s.Attempts, s.ProbeBytes, hc, hr, hht, ec, er, eht)
			}
			if step > 1 {
				w("\n%s\n", note)
			}
			w("\n")
		}

		w("### Проверки вариантов F/G\n\n")
		w("| Сценарий | Вар. | Проверка | Ориентир | Измерено | Итог |\n|---|---|---|---|---|---|\n")
		for _, r := range rep.Results {
			if (r.Variant != "F" && r.Variant != "G") || r.F == nil {
				continue
			}
			for _, c := range r.F.Checks {
				w("| %s | %s | %s | %s | %s | %s |\n", r.Scenario, r.Variant, c.Check, c.Target, c.Measured, c.Pass)
			}
		}
		w("\n")
	}

	// --- сырые повторы ---
	w("## Сырые повторы\n\n")
	for _, sc := range rep.Scenarios {
		w("### %s\n\n", sc)
		w("| Повтор | Порядок | Путь | CPU, п.п. | RSS пик, МБ | RSS конец, МБ | Heap пик, МБ | Горутин пик/конец | GC | Байт/с | p50, мс | p95, мс | p99, мс | N | Ошибки | Отправлено / принято, байт |\n|---|---:|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|\n")
		for _, r := range rep.Results {
			if r.Scenario != sc {
				continue
			}
			w("| %d | %d | %s | %.4f | %.2f | %.2f | %.2f | %d / %d | %d | %.0f | %.3f | %.3f | %.3f | %d | %d | %d / %d |\n",
				r.Repeat, r.Order, r.Variant, r.CPUPct, mb(r.RSSPeakBytes), mb(r.RSSEndBytes), mb(r.HeapAllocPeakBytes),
				r.GoroutinesPeak, r.GoroutinesEnd, r.GCCount, r.BytesPerSec, r.P50Ms, r.P95Ms, r.P99Ms, r.LatencyN, r.ConnErrors+r.VerifyErrors+r.PacketsLost,
				r.BytesSent, r.BytesRecv)
		}
		w("\n")
	}

	// --- аналитика C ---
	w("## Пассивная аналитика (вариант C)\n\n")
	w("| Сценарий | Повтор | Тиков | Снимков Flows() | Событий классификатора | suspect | degraded | recovered | insufficient_data | Ключей | Overflow | probes | cacheWrites | OnDemand переключений | Uplink/Downlink байт | Состояния | Goodput (окно 30 с), Б/с |\n|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---|---|---|\n")
	anyAnalytics := false
	for _, r := range rep.Results {
		if r.Variant != "C" || r.Analytics == nil {
			continue
		}
		anyAnalytics = true
		a := r.Analytics
		w("| %s | %d | %d | %d | %d | %d | %d | %d | %d | %d | %d | %d | %d | %d | %d / %d | %s | %s |\n",
			r.Scenario, r.Repeat, a.Ticks, a.FlowSnapshots, a.ClassifierEvents,
			a.Events["suspect"], a.Events["degraded"], a.Events["recovered"], a.Events["insufficient_data"],
			a.Keys, a.TrackerOverflow, a.Probes, a.CacheWrites, a.OnDemandToggles, a.BytesUp, a.BytesDown,
			mdMap(a.States, "%.0f"), mdMapFloat(a.GoodputBps))
	}
	if !anyAnalytics {
		w("_Нет данных: вариант C не запускался._\n")
	}
	w("\n")

	// события классификатора
	var evRows []struct {
		sc string
		rp int
		ev EventRec
	}
	for _, r := range rep.Results {
		if r.Variant != "C" || r.Analytics == nil {
			continue
		}
		for _, ev := range r.Analytics.EventList {
			evRows = append(evRows, struct {
				sc string
				rp int
				ev EventRec
			}{r.Scenario, r.Repeat, ev})
		}
	}
	if len(evRows) > 0 {
		w("### Переходы классификатора (вариант C)\n\n")
		w("| Сценарий | Повтор | at, мс | kind | reason | направление | состояние | windowGoodput, Б/с | baseline, Б/с | drop | slowWindows | ключ |\n|---|---:|---:|---|---|---|---|---:|---:|---:|---:|---|\n")
		for _, row := range evRows {
			ev := row.ev
			w("| %s | %d | %d | %s | %s | %s | %s | %.0f | %.0f | %.2f | %d | %s |\n", row.sc, row.rp, ev.AtMs, ev.Kind, ev.Reason, ev.Direction, ev.State, ev.WindowGoodputBps, ev.BaselineBps, ev.Drop, ev.SlowWindows, ev.Key)
		}
		w("\n")
	} else if anyAnalytics {
		w("Переходов классификатора (suspect/degraded/recovered/insufficient_data) в этом прогоне не зафиксировано.\n\n")
	}

	// --- вердикты ---
	w("## Проверка ориентиров (только по измеренному)\n\n")
	w("| Сценарий | Проверка | Ориентир | Измерено | Итог |\n|---|---|---|---|---|\n")
	for _, sa := range rep.Aggregate {
		for _, v := range sa.Verdicts {
			w("| %s | %s | %s | %s | %s |\n", sa.Scenario, v.Check, v.Target, v.Measured, v.Pass)
		}
	}
	w("\n")

	// --- long series ---
	for _, r := range rep.Results {
		if r.Scenario == "long" && len(r.RSSSeriesMB) > 0 {
			w("### long — ряд RSS после Stop (МБ)\n\n")
			w("- путь %s, повтор %d: %s\n", r.Variant, r.Repeat, joinFloats(r.RSSSeriesMB))
		}
	}

	// --- ограничения ---
	w("## Ограничения и примечания\n\n")
	for _, n := range rep.Notes {
		w("- %s\n", n)
	}
	w("- Генератор эха использует полезную нагрузку с номером порции/датаграммы в первых 8 байтах и сверяет номера при приёме; для game измеряется RTT по номеру датаграммы и потери = отправлено − получено после паузы %.0f мс.\n", float64(gameGrace/time.Millisecond))
	w("- Сценарий throttle: лимитер стоит на приёмнике (эхо-процесс, глобальный token bucket: сначала 8 МиБ/с, затем 1024 байт/с). В A/B/C Decide фиксирован (один разрешённый выход), поэтому «B держит стабильный путь» как смена пути не моделируется: измеряется падение пропускной способности на всех трактах и фиксация degraded классификатором C (когда длительности хватает на 3 окна по 5 с после базы). В D лимитер включён на обоих приёмниках сценария, а Decide — реальный PlanFlow.\n")
	w("- Сценарий failover (только D): выход A (proxy) с фазовым лимитером target→client 1 МиБ/с → 8 КиБ/с; пассивный классификатор фиксирует деградацию, активные HTTPS-пробы сравнивают proxy и alt-b (независимый echoB), новые потоки переключаются на alt-b; TTFB резерва считается от решения PlanFlow до первого ответа через alt-b.\n")
	massConnectScenario := false
	for _, sc := range rep.Scenarios {
		if sc == "massConnect" {
			massConnectScenario = true
			break
		}
	}
	if massConnectScenario {
		w("- massConnect: перед каждым замером стенд ждёт снижения числа локальных портов в TIME_WAIT ниже %d (Windows: TcpTimedWaitDelay 120 с, динамический диапазон 55 535, ~24 тыс. портов на замер D из 8000 потоков; Linux: /proc/net/tcp(6)) — иначе исчерпываются эфемерные порты и WSAEADDRINUSE; ожидание не входит в замер.\n", massConnectTimeWaitLimit)
	}
	w("- Сценарий video: порции по 8 с с темпом 512 КиБ/с и паузы 2,5 с без записи; пауза распознаётся пассивно (тишина потока > 0,75 с снимает OnDemand). Полноценная проверка «пауза не деградация» требует длительности ≥ 10,5 с; при меньшем масштабе она помечена «н/п», а семантика классификатора дополнительно покрыта тестом с fake clock (`go test -tags lab ./tools/lab/bench`).\n")
	w("- Сценарий long включается флагом `-long` (по умолчанию выключен); при scale=1 это около 15 минут.\n")
	w("- Внешние процессы (echo, upstream-заглушка, генератор) не входят в CPU/RSS измеряемого процесса; их собственные накладные расходы не измеряются.\n")
	w("- CPU/RSS — показатели процесса стенда: на Windows CPU через GetProcessTimes, RSS через GetProcessMemoryInfo (psapi); на Linux — getrusage и /proc/self/statm; на прочих ОС CPU = 0 (заглушка), RSS = MemStats.Sys.\n")
	w("- Публичные сервисы не используются: только loopback 127.0.0.1.\n")
	return b.String()
}

// roleAt — ближайший по времени сэмпл роли (helper/движка) к сэмплу ядра.
func roleAt(samples []RoleSample, atMs int64) *RoleSample {
	var best *RoleSample
	dmin := int64(1 << 62)
	for i := range samples {
		d := samples[i].AtMs - atMs
		if d < 0 {
			d = -d
		}
		if d < dmin {
			dmin = d
			best = &samples[i]
		}
	}
	if best != nil && dmin > 1000 {
		return nil
	}
	return best
}

func mdErrSuffix(err string) string {
	if err == "" {
		return ""
	}
	return " (ошибка чтения: " + err + ")"
}

func mdCoreSummary(samples []CoreSample) string {
	if len(samples) == 0 {
		return "нет сэмплов"
	}
	var cpu, rss, heap, gor, hand, thr, flows, keys []float64
	for _, s := range samples {
		cpu = append(cpu, s.CPUPct)
		rss = append(rss, mb(s.RSSBytes))
		heap = append(heap, mb(s.HeapAllocBytes))
		gor = append(gor, float64(s.Goroutines))
		hand = append(hand, float64(s.Handles))
		thr = append(thr, float64(s.Threads))
		flows = append(flows, float64(s.Flows))
		keys = append(keys, float64(s.TrackerKeys))
	}
	return fmt.Sprintf("CPU %s п.п.; RSS %s МБ (конец %.2f, пик %.2f); heap %s МБ (пик %.2f); goroutines %s (конец %.0f, пик %.0f); handles %s (пик %.0f, конец %.0f); threads %s (пик %.0f); flows max %.0f; tracker keys max %.0f",
		statRange(statOf(cpu), 3), statRange(statOf(rss), 2), mb(samples[len(samples)-1].RSSBytes), maxAll(rss), statRange(statOf(heap), 2), maxAll(heap),
		statRange(statOf(gor), 0), float64(samples[len(samples)-1].Goroutines), maxAll(gor), statRange(statOf(hand), 0), maxAll(hand), float64(samples[len(samples)-1].Handles),
		statRange(statOf(thr), 0), maxAll(thr), maxAll(flows), maxAll(keys))
}

func mdRoleSummary(samples []RoleSample) string {
	if len(samples) == 0 {
		return "нет сэмплов"
	}
	var cpu, rss, hand, thr []float64
	for _, s := range samples {
		cpu = append(cpu, s.CPUPct)
		rss = append(rss, mb(s.RSSBytes))
		hand = append(hand, float64(s.Handles))
		thr = append(thr, float64(s.Threads))
	}
	return fmt.Sprintf("CPU %s п.п.; RSS %s МБ (конец %.2f, пик %.2f); handles макс %.0f; threads макс %.0f",
		statRange(statOf(cpu), 3), statRange(statOf(rss), 2), mb(samples[len(samples)-1].RSSBytes), maxAll(rss), maxAll(hand), maxAll(thr))
}

func maxAll(v []float64) float64 {
	m := 0.0
	for i, x := range v {
		if i == 0 || x > m {
			m = x
		}
	}
	return m
}

func mdMap(m map[string]string, _ string) string {
	if len(m) == 0 {
		return "—"
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, k+"="+m[k])
	}
	return strings.Join(parts, "; ")
}

func mdMapFloat(m map[string]float64) string {
	if len(m) == 0 {
		return "—"
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%s=%.0f", k, m[k]))
	}
	return strings.Join(parts, "; ")
}

func mdCounters(c daemon.LabCounters) string {
	if len(c.SkipReasons) == 0 {
		return "—"
	}
	keys := make([]string, 0, len(c.SkipReasons))
	for k := range c.SkipReasons {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%s=%d", k, c.SkipReasons[k]))
	}
	return strings.Join(parts, "; ")
}

func joinFloats(v []float64) string {
	parts := make([]string, 0, len(v))
	for _, x := range v {
		parts = append(parts, fmt.Sprintf("%.2f", x))
	}
	return strings.Join(parts, ", ")
}
