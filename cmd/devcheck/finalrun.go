package main

import (
	_ "embed"
	"encoding/json"
	"flag"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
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
		Excluded  string `json:"excluded_tests"`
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

// currentScopeBase — база текущего объёма приёмки (прогон finish-40e3d27).
const currentScopeBase = "40e3d27505e613fe82417eb093f3f29dece0da53"

// currentScopeIDs — четыре известных пробела ядра, закрытые в прогоне.
var currentScopeIDs = []string{
	"EVT-UPDATE-COMMITTED", "EVT-UPDATE-ABORTED", "EVT-UPDATE-RESUME_FAILED", "FMT-SECRETS",
}

// Original obligations at 40e3d27. Changing the journal cannot silently
// remove a contract or grant another hardware exception.
//
//go:embed testdata/current-scope.json
var scopeManifest []byte

type scopeBaseline struct {
	IDs      []string
	Excluded map[string]string
	Steps    map[string]string
}

func loadScopeBaseline() scopeBaseline {
	var b scopeBaseline
	if err := json.Unmarshal(scopeManifest, &b); err != nil {
		panic(err)
	}
	return b
}

// currentScopeMilestones — этапы текущего объёма.
var currentScopeMilestones = []string{"M02", "M05", "M11", "M12", "M13", "M18"}

// currentScopeParityLines — исходное число строк parity (знаменатель сохранён).
const currentScopeParityLines = 362

// checkCurrentScope — проверка текущего объёма (P8.3): база 40e3d27, четыре
// ID закрыты (DONE + TESTED + непустая ссылка на тест), шесть открытых M с
// непустым доказательством, parity-знаменатель 362. Отклоняет пропущенный
// этап, пустой тест, отсутствующий путь и смену базы.
func checkCurrentScope(moduleDir string) []finalRunProblem {
	var found []finalRunProblem
	// Журнал: база и доказательства открытых M.
	data, err := os.ReadFile(filepath.Join(moduleDir, "docs", "progress", "final-run.json"))
	if err != nil {
		return append(found, finalRunProblem{"", "журнал не прочитан: " + err.Error()})
	}
	var doc finalRunJSON
	if err := json.Unmarshal(data, &doc); err != nil {
		return append(found, finalRunProblem{"", "журнал не разобран: " + err.Error()})
	}
	if doc.BaseSHA != currentScopeBase {
		found = append(found, finalRunProblem{"", "база журнала " + doc.BaseSHA + " ≠ текущей объёма " + currentScopeBase})
	}
	problems, _, err := checkFinalRunFile(filepath.Join(moduleDir, "docs", "progress", "final-run.json"), false)
	if err != nil {
		return append(found, finalRunProblem{"", err.Error()})
	}
	found = append(found, problems...)
	baseline := loadScopeBaseline()
	for _, m := range doc.Milestones {
		if m.Excluded != baseline.Excluded[m.ID] {
			found = append(found, finalRunProblem{m.ID, "изменены исключения владельца"})
		}
		if m.Status != "PASS" && !(m.ID == "M16" && m.Status == "NA") {
			found = append(found, finalRunProblem{m.ID, "текущий этап не завершён: " + m.Status})
		}
	}
	tests := map[string]bool{}
	err = filepath.WalkDir(moduleDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && (d.Name() == ".git" || d.Name() == "vendor" || d.Name() == "testdata") {
			return filepath.SkipDir
		}
		if !strings.HasSuffix(path, "_test.go") {
			return nil
		}
		file, e := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
		if e != nil {
			return e
		}
		for _, decl := range file.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok && fn.Recv == nil && fn.Body != nil && strings.HasPrefix(fn.Name.Name, "Test") && fn.Type.Params.NumFields() == 1 {
				tests[fn.Name.Name] = true
			}
		}
		return nil
	})
	if err != nil {
		return append(found, finalRunProblem{"", err.Error()})
	}
	for id, name := range baseline.Steps {
		if !tests[name] {
			found = append(found, finalRunProblem{id, "нет регрессионного теста " + name})
		}
	}
	evByM := map[string]string{}
	for _, m := range doc.Milestones {
		evByM[strings.TrimSpace(m.ID)] = strings.TrimSpace(m.Evidence)
	}
	for _, id := range currentScopeMilestones {
		if evByM[id] == "" {
			found = append(found, finalRunProblem{id, "открытый M без доказательства в журнале"})
		}
	}
	// parity.tsv: знаменатель и четыре ID (DONE + TESTED + ссылка на тест).
	parity, err := os.ReadFile(filepath.Join(moduleDir, "contracts", "parity.tsv"))
	if err != nil {
		return append(found, finalRunProblem{"", "parity.tsv не прочитан: " + err.Error()})
	}
	lines := strings.Split(strings.TrimSpace(string(parity)), "\n")
	// Первая строка — заголовок; знаменатель — строки данных (без заголовка).
	dataLines := len(lines) - 1
	if dataLines < 0 {
		dataLines = 0
	}
	seen := map[string]bool{}
	for _, line := range lines[1:] {
		id, _, _ := strings.Cut(line, "\t")
		if id == "" || seen[id] {
			found = append(found, finalRunProblem{id, "пустой или повторный ID"})
		}
		seen[id] = true
	}
	for _, id := range baseline.IDs {
		if !seen[id] {
			found = append(found, finalRunProblem{id, "исходный ID отсутствует"})
		}
	}
	if dataLines != currentScopeParityLines {
		found = append(found, finalRunProblem{"", "parity-знаменатель " + fmt.Sprint(dataLines) + " ≠ " + fmt.Sprint(currentScopeParityLines)})
	}
	for _, id := range currentScopeIDs {
		line, ok := findParityLine(lines, id)
		if !ok {
			found = append(found, finalRunProblem{id, "отсутствует в parity.tsv"})
			continue
		}
		f := strings.Split(line, "\t")
		if len(f) < 12 {
			found = append(found, finalRunProblem{id, "строка parity повреждена"})
			continue
		}
		if strings.TrimSpace(f[9]) != "DONE" || strings.TrimSpace(f[10]) != "TESTED" {
			found = append(found, finalRunProblem{id, "статус " + strings.TrimSpace(f[9]) + "/" + strings.TrimSpace(f[10]) + ", хотим DONE/TESTED"})
		}
		if strings.TrimSpace(f[11]) == "" || strings.TrimSpace(f[11]) == "-" {
			found = append(found, finalRunProblem{id, "пустая ссылка на тест (known_divergences)"})
		}
		for _, ref := range strings.Split(f[11], ";") {
			if !tests[strings.TrimSpace(ref)] {
				found = append(found, finalRunProblem{id, "нет теста " + ref})
			}
		}
		if _, err := os.Stat(filepath.Join(moduleDir, f[7])); !filepath.IsLocal(f[7]) || err != nil || strings.TrimSpace(f[7]) == "" {
			found = append(found, finalRunProblem{id, "отсутствует путь Go (go_location)"})
		}
	}
	return found
}

func findParityLine(lines []string, id string) (string, bool) {
	for _, l := range lines {
		if strings.TrimSpace(strings.SplitN(l, "\t", 2)[0]) == id {
			return l, true
		}
	}
	return "", false
}

// cmdFinalRun — подкоманда devcheck finalrun: отчёт о промежуточном состоянии
// журнала (по умолчанию), строгая проверка перед выпуском (-strict) или
// проверка текущего объёма (-scope current).
func cmdFinalRun(args []string, stdout io.Writer) (report, error) {
	rep := newReport("finalrun")
	fs := flag.NewFlagSet("finalrun", flag.ContinueOnError)
	fs.SetOutput(stdout)
	dir := fs.String("C", ".", "каталог Go-модуля")
	file := fs.String("file", "", "путь к final-run.json (по умолчанию <модуль>/docs/progress/final-run.json)")
	strict := fs.Bool("strict", false, "строгая проверка перед выпуском: все обязательства PASS")
	scope := fs.String("scope", "", "область проверки: current — текущий объём (база, ID, M, parity)")
	if err := fs.Parse(args); err != nil {
		return rep, err
	}
	if *scope != "" && *scope != "current" || *scope == "current" && (*strict || *file != "") {
		return rep, fmt.Errorf("несовместимые параметры области проверки")
	}
	if *scope == "current" {
		moduleDir := *dir
		if abs, err := filepath.Abs(moduleDir); err == nil {
			moduleDir = abs
		}
		found := checkCurrentScope(moduleDir)
		if len(found) == 0 {
			rep.Expected = "текущий объём: база 40e3d27, 4 ID DONE/TESTED, 6 M с доказательством, parity 362"
			rep.Actual = "проверено: 4 ID, 6 M, parity 362, база совпадает"
			rep.Result = "pass"
			return rep, nil
		}
		var b strings.Builder
		shown := found
		if len(shown) > 10 {
			shown = shown[:10]
		}
		for _, p := range shown {
			b.WriteString(p.String())
			b.WriteString("; ")
		}
		rep.Expected = "текущий объём: база 40e3d27, 4 ID DONE/TESTED, 6 M с доказательством, parity 362"
		rep.Actual = fmt.Sprintf("находок: %d: %s", len(found), strings.TrimSuffix(b.String(), "; "))
		rep.Result = "fail"
		return rep, nil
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
