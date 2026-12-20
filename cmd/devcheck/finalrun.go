package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// finalRunMilestones — независимый перечень обязательств генерального плана
// M00–M18. Сверяется с журналом: пропуск и дублирование ID — ошибка.
var finalRunMilestones = []string{
	"M00", "M01", "M02", "M03", "M04", "M05", "M06", "M07", "M08", "M09",
	"M10", "M11", "M12", "M13", "M14", "M15", "M16", "M17", "M18",
}

// finalRunStatuses — допустимые статусы журнала. План задаёт TODO, ACTIVE,
// PASS, FAIL, BLOCKED, STALE; существующая схема использует также PARTIAL
// (реализовано, приёмка не завершена) и NA (не применимо) — сохранены с
// явным отображением и учитываются проверкой.
var finalRunStatuses = map[string]bool{
	"TODO": true, "ACTIVE": true, "PASS": true, "FAIL": true,
	"BLOCKED": true, "STALE": true, "PARTIAL": true, "NA": true,
}

// finalRunStatusNote — явное отображение нестандартных статусов.
var finalRunStatusNote = map[string]string{
	"PARTIAL": "реализовано, приёмка не завершена",
	"NA":      "не применимо к сборке",
}

var finalRunSHA = regexp.MustCompile(`^[0-9a-fA-F]{7,40}$`)

// finalRunProblem — одна находка проверки журнала.
type finalRunProblem struct {
	id     string
	reason string
}

func (p finalRunProblem) String() string {
	if p.id != "" {
		return fmt.Sprintf("%s: %s", p.id, p.reason)
	}
	return p.reason
}

type finalRunJSON struct {
	Run        string `json:"run"`
	BaseSHA    string `json:"base_sha"`
	Code       string `json:"code"`
	Milestones []struct {
		ID        string `json:"id"`
		Status    string `json:"status"`
		Evidence  string `json:"evidence"`
		Remaining string `json:"remaining"`
	} `json:"milestones"`
}

// checkFinalRunFile — полнота журнала final-run: независимый перечень
// M00–M18 против записей; неизвестные/дублированные/пропущенные ID,
// пустые ссылки (evidence) у подтверждённых состояний, неизвестные статусы,
// некорректные SHA. strict — перед выпуском: все обязательства PASS.
func checkFinalRunFile(path string, strict bool) ([]finalRunProblem, map[string]int, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, err
	}
	var doc finalRunJSON
	if err := json.Unmarshal(data, &doc); err != nil {
		return nil, nil, fmt.Errorf("журнал не разобран: %v", err)
	}
	var found []finalRunProblem
	counts := map[string]int{}
	seen := map[string]int{}
	for i, m := range doc.Milestones {
		id := strings.TrimSpace(m.ID)
		if _, dup := seen[id]; dup {
			found = append(found, finalRunProblem{id, fmt.Sprintf("дубль записи (первая — строка %d)", seen[id]+1)})
			continue
		}
		seen[id] = i
		if !finalRunStatuses[m.Status] {
			found = append(found, finalRunProblem{id, "неизвестный статус: " + m.Status})
			continue
		}
		counts[m.Status]++
		ev := strings.TrimSpace(m.Evidence)
		rem := strings.TrimSpace(m.Remaining)
		switch m.Status {
		case "PASS":
			if ev == "" {
				found = append(found, finalRunProblem{id, "PASS без ссылки на доказательство"})
			}
		case "FAIL":
			if ev == "" {
				found = append(found, finalRunProblem{id, "FAIL без описания наблюдения"})
			}
		case "BLOCKED":
			if ev == "" && rem == "" {
				found = append(found, finalRunProblem{id, "BLOCKED без причины и доказательства"})
			}
			if rem == "" {
				found = append(found, finalRunProblem{id, "BLOCKED без указания остатка/зависимости"})
			}
		case "TODO":
			// Плановая запись до начала работы: ссылка не обязательна.
		default:
			if ev == "" {
				found = append(found, finalRunProblem{id, "пустая ссылка (evidence) для статуса " + m.Status})
			}
		}
		if strict && m.Status != "PASS" {
			note := ""
			if n, ok := finalRunStatusNote[m.Status]; ok {
				note = " (" + n + ")"
			}
			found = append(found, finalRunProblem{id, fmt.Sprintf("выпуск: статус %s%s", m.Status, note)})
		}
	}
	for _, want := range finalRunMilestones {
		if _, ok := seen[want]; !ok {
			found = append(found, finalRunProblem{want, "обязательство отсутствует в журнале"})
		}
	}
	for id := range seen {
		known := false
		for _, want := range finalRunMilestones {
			if id == want {
				known = true
				break
			}
		}
		if !known {
			found = append(found, finalRunProblem{id, "ID вне перечня M00–M18"})
		}
	}
	if !finalRunSHA.MatchString(doc.BaseSHA) {
		found = append(found, finalRunProblem{"", "base_sha не является SHA: " + doc.BaseSHA})
	}
	if doc.Code != "" && !finalRunSHA.MatchString(doc.Code) {
		found = append(found, finalRunProblem{"", "code не является SHA: " + doc.Code})
	}
	return found, counts, nil
}

// cmdFinalRun — подкоманда devcheck finalrun: отчёт о промежуточном состоянии
// журнала (по умолчанию) или строгая проверка перед выпуском (-strict).
func cmdFinalRun(args []string, stdout io.Writer) (report, error) {
	rep := newReport("finalrun")
	fs := flag.NewFlagSet("finalrun", flag.ContinueOnError)
	fs.SetOutput(stdout)
	dir := fs.String("C", ".", "каталог Go-модуля")
	file := fs.String("file", "", "путь к final-run.json (по умолчанию <модуль>/docs/progress/final-run.json)")
	strict := fs.Bool("strict", false, "строгая проверка перед выпуском: все обязательства PASS")
	if err := fs.Parse(args); err != nil {
		return rep, err
	}
	path := *file
	if path == "" {
		path = filepath.Join(*dir, "docs", "progress", "final-run.json")
	}
	found, counts, err := checkFinalRunFile(path, *strict)
	if err != nil {
		rep.Expected = "журнал final-run прочитан"
		rep.Actual = err.Error()
		rep.Result = "fail"
		return rep, nil
	}
	parts := make([]string, 0, len(finalRunStatuses))
	for _, st := range []string{"PASS", "PARTIAL", "BLOCKED", "FAIL", "ACTIVE", "TODO", "STALE", "NA"} {
		if counts[st] > 0 {
			parts = append(parts, fmt.Sprintf("%s: %d", st, counts[st]))
		}
	}
	summary := fmt.Sprintf("записей: %d; %s", sumCounts(counts), strings.Join(parts, "; "))
	if len(found) == 0 {
		mode := "промежуточное состояние"
		if *strict {
			mode = "строгая проверка (выпуск)"
		}
		rep.Expected = "перечень M00–M18 полон, ссылки непусты (" + mode + ")"
		rep.Actual = summary
		rep.Result = "pass"
		return rep, nil
	}
	shown := found
	if len(shown) > 10 {
		shown = shown[:10]
	}
	var b strings.Builder
	for _, p := range shown {
		b.WriteString(p.String())
		b.WriteString("; ")
	}
	rep.Expected = "перечень M00–M18 полон, ссылки непусты"
	rep.Actual = fmt.Sprintf("%s; находок: %d: %s", summary, len(found), strings.TrimSuffix(b.String(), "; "))
	rep.Result = "fail"
	return rep, nil
}

func sumCounts(counts map[string]int) int {
	total := 0
	for _, v := range counts {
		total += v
	}
	return total
}
