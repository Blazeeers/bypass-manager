// Command devcheck — проверочные команды из docs/GO-PLAN.md §6.
//
// Формат отчёта: ID, платформа, сборка, ожидаемое, фактическое, длительность,
// результат, путь к очищенному логу. Нулевое число выбранных тестов и пропуск
// обязательного сценария считаются незавершённой проверкой.
//
// Реализовано: arch (B03), naming (C4), parity (E08), contracts (C01), smoke (C05),
// bench (C06), recovery (D08), package (I01), acceptance (K01) — группы
// тестов через go test (Q4-T01); finalrun — полнота журнала M00–M18 (§2 плана).
package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/buildinfo"
	"github.com/Blazeeers/bypass-manager/internal/depguard"
)

// testGroups — аргументы go test для подкоманд (Q4-T01).
var testGroups = map[string][]string{
	"contracts":  {"./internal/daemon", "-run", "TestContractV1|TestAllMethodsReachable|TestUnavailableContractMethods"},
	"smoke":      {"./cmd/bypass-manager", "./cmd/bypass-ctl", "./cmd/bypass-updater", "./internal/protocol"},
	"bench":      {"-run", "^$", "-bench", ".", "-benchtime", "10x", "./internal/kernel/jobs", "./internal/worker"},
	"recovery":   {"./internal/kernel/recovery", "./internal/update/recovery", "./internal/update/install"},
	"package":    {"./packaging", "./internal/update/verify"},
	"acceptance": {"./..."},
}

// incScenario — сценарий агента INC-регрессий: выражение -run и явная пометка
// фиксированности. Фиксированный сценарий детерминирован (управляемые часы и
// цели) и не потребляет seed: seed фиксируется в отчёте для воспроизводимости,
// но на поведение сценария не влияет.
type incScenario struct {
	runExpr string
	fixed   bool
}

// incScenarios — агент INC-регрессий: ID инцидента → тест сценария пути
// (internal/component/pathquality). Сценарии помечены фиксированными явно.
var incScenarios = map[string]incScenario{
	"INC-0001-A": {runExpr: "^TestVariantA$", fixed: true},
	"INC-0001-B": {runExpr: "^TestVariantB$", fixed: true},
}

// incRunResult — результат проверки сценария через go test -json: тест
// действительно выполнялся и завершён с pass. Нулевое число совпавших тестов
// (Ran=false) — незавершённая проверка, а не pass.
type incRunResult struct {
	Ran    bool
	Passed bool
	Output string
}

// parseIncJSON разбирает поток go test -json: действие run/pass/fail для теста,
// соответствующего выражению. Тест без события run/pass не считается выполненным.
func parseIncJSON(out []byte, expr *regexp.Regexp) incRunResult {
	res := incRunResult{}
	dec := json.NewDecoder(bytes.NewReader(out))
	for {
		var ev struct {
			Action string `json:"Action"`
			Test   string `json:"Test"`
		}
		if err := dec.Decode(&ev); err != nil {
			break
		}
		if ev.Test == "" || !expr.MatchString(ev.Test) {
			continue
		}
		switch ev.Action {
		case "run":
			res.Ran = true
		case "pass":
			res.Ran, res.Passed = true, true
		case "fail":
			res.Ran, res.Passed = true, false
		}
	}
	return res
}

// runIncScenario запускает сценарий через go test -json и проверяет, что
// именно нужный тест выполнился и завершён с pass.
func runIncScenario(expr, dir string) (incRunResult, error) {
	cmd := exec.Command(goBinary(), "test", "-json", "-count=1", "-run", expr, "./internal/component/pathquality")
	cmd.Dir = dir
	out, err := cmd.Output()
	res := parseIncJSON(out, regexp.MustCompile(expr))
	res.Output = strings.TrimSpace(string(out))
	return res, err
}

// cmdInc — агент INC-регрессий: сценарий по ID инцидента, seed и сравнение
// версий (платформа, версия Go и SHA в отчёте — результаты сопоставимы между
// версиями). Стенд изолирован от рабочего профиля: сценарии пути чистые (без
// профиля и ОС-эффектов). Фиксированные сценарии помечены явно; нулевое число
// совпавших тестов считается незавершённой проверкой (fail).
func cmdInc(args []string, stdout io.Writer) (report, error) {
	rep := newReport("inc")
	fs := flag.NewFlagSet("inc", flag.ContinueOnError)
	fs.SetOutput(stdout)
	dir := fs.String("C", ".", "каталог Go-модуля")
	id := fs.String("id", "", "ID инцидента (INC-0001-A | INC-0001-B)")
	seed := fs.Int64("seed", 0, "seed сценария (детерминизм)")
	if err := fs.Parse(args); err != nil {
		return rep, err
	}
	scenario, ok := incScenarios[*id]
	if !ok {
		rep.Expected = "известный ID инцидента"
		rep.Actual = fmt.Sprintf("неизвестный ID %q (доступны: INC-0001-A, INC-0001-B)", *id)
		rep.Result = "fail"
		return rep, nil
	}
	seedNote := "seed потребляется сценарием"
	if scenario.fixed {
		seedNote = "фиксированный сценарий (seed не потребляется)"
	}
	res, err := runIncScenario(scenario.runExpr, *dir)
	meta := fmt.Sprintf("platform=%s go=%s sha=%s seed=%d (%s)",
		runtime.GOOS+"/"+runtime.GOARCH, buildinfo.GoVersion(), buildinfo.Commit(), *seed, seedNote)
	rep.Expected = fmt.Sprintf("сценарий %s выполнен и завершён с pass (%s)", *id, meta)
	if err != nil || !res.Ran || !res.Passed {
		rep.Actual = fmt.Sprintf("тест не выполнен/не пройден (ran=%v passed=%v): %s",
			res.Ran, res.Passed, firstLines(res.Output, 3))
		rep.Result = "fail"
		return rep, nil
	}
	rep.Actual = firstLines(res.Output, 2)
	rep.Result = "pass"
	return rep, nil
}

// cmdGoTest выполняет группу тестов и формирует отчёт; полный вывод —
// в очищенном логе (путь в отчёте).
func cmdGoTest(id string, args []string, stdout io.Writer) (report, error) {
	rep := newReport(id)
	fs := flag.NewFlagSet(id, flag.ContinueOnError)
	fs.SetOutput(stdout)
	dir := fs.String("C", ".", "каталог Go-модуля")
	if err := fs.Parse(args); err != nil {
		return rep, err
	}
	cmd := exec.Command(goBinary(), append([]string{"test", "-count=1"}, testGroups[id]...)...)
	cmd.Dir = *dir
	out, err := cmd.CombinedOutput()
	text := strings.TrimSpace(string(out))
	logPath := filepath.Join(os.TempDir(), fmt.Sprintf("devcheck-%s-%d.log", id, time.Now().UnixNano()))
	_ = os.WriteFile(logPath, out, 0o600)
	rep.Log = logPath
	rep.Expected = "группа тестов " + id + " пройдена"
	if err != nil {
		rep.Actual = "провал: " + firstLines(text, 5)
		rep.Result = "fail"
		return rep, nil
	}
	rep.Actual = firstLines(text, 2)
	rep.Result = "pass"
	return rep, nil
}

func firstLines(text string, n int) string {
	lines := strings.Split(text, "\n")
	if len(lines) > n {
		lines = lines[:n]
	}
	return strings.Join(lines, " | ")
}

type report struct {
	ID       string
	Platform string
	Build    string
	Expected string
	Actual   string
	Duration string
	Result   string // pass | fail | skip
	Log      string
}

func (r report) String() string {
	return fmt.Sprintf("id=%s platform=%s build=%s expected=%q actual=%q duration=%s result=%s log=%s",
		r.ID, r.Platform, r.Build, r.Expected, r.Actual, r.Duration, r.Result, r.Log)
}

func newReport(id string) report {
	return report{
		ID:       id,
		Platform: runtime.GOOS + "/" + runtime.GOARCH,
		Build:    buildinfo.String(),
	}
}

// cmdArch проверяет граф зависимостей и границы домена (internal/depguard).
func cmdArch(args []string, stdout io.Writer) (report, error) {
	rep := newReport("arch")
	fs := flag.NewFlagSet("arch", flag.ContinueOnError)
	fs.SetOutput(stdout)
	dir := fs.String("C", ".", "каталог Go-модуля")
	if err := fs.Parse(args); err != nil {
		return rep, err
	}
	cmd := exec.Command(goBinary(), "list", "-json", "./...")
	cmd.Dir = *dir
	out, err := cmd.Output()
	if err != nil {
		rep.Expected = "граф зависимостей построен"
		rep.Actual = "go list failed: " + err.Error()
		rep.Result = "fail"
		return rep, nil
	}
	edges, err := depguard.ParseGoList(strings.NewReader(string(out)))
	if err != nil {
		rep.Expected = "граф зависимостей разобран"
		rep.Actual = err.Error()
		rep.Result = "fail"
		return rep, nil
	}
	violations := depguard.CheckEdges(edges)
	rep.Expected = "нарушений границ нет"
	if len(violations) == 0 {
		project := 0
		for _, e := range edges {
			if !e.Stdlib {
				project++
			}
		}
		rep.Actual = fmt.Sprintf("рёбер проекта: %d, нарушений: 0", project)
		rep.Result = "pass"
		return rep, nil
	}
	var b strings.Builder
	for _, v := range violations {
		fmt.Fprintf(&b, "%s; ", v)
	}
	rep.Actual = fmt.Sprintf("нарушений: %d: %s", len(violations), strings.TrimSuffix(b.String(), "; "))
	rep.Result = "fail"
	return rep, nil
}

// run разбирает аргументы и выполняет подкоманду; возвращает код выхода.
func run(args []string, stdout io.Writer, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, "devcheck: укажите подкоманду (arch | naming | contracts | smoke | bench | recovery | parity | package | acceptance | inc | replay | finalrun)")
		return 2
	}
	name, rest := args[0], args[1:]
	start := time.Now()
	switch name {
	case "replay":
		return replayFile(rest, stdout, stderr)
	case "arch", "parity", "finalrun", "naming":
		var rep report
		var err error
		switch name {
		case "arch":
			rep, err = cmdArch(rest, stdout)
		case "parity":
			rep, err = cmdParity(rest, stdout)
		case "naming":
			rep, err = cmdNaming(rest, stdout)
		default:
			rep, err = cmdFinalRun(rest, stdout)
		}
		if err != nil {
			fmt.Fprintln(stderr, "devcheck", name+":", err)
			return 2
		}
		rep.Duration = time.Since(start).Round(time.Millisecond).String()
		fmt.Fprintln(stdout, rep.String())
		if rep.Result != "pass" {
			return 1
		}
		return 0
	case "contracts", "smoke", "bench", "recovery", "package", "acceptance":
		rep, err := cmdGoTest(name, rest, stdout)
		if err != nil {
			fmt.Fprintln(stderr, "devcheck", name+":", err)
			return 2
		}
		rep.Duration = time.Since(start).Round(time.Millisecond).String()
		fmt.Fprintln(stdout, rep.String())
		if rep.Result != "pass" {
			return 1
		}
		return 0
	case "inc":
		rep, err := cmdInc(rest, stdout)
		if err != nil {
			fmt.Fprintln(stderr, "devcheck inc:", err)
			return 2
		}
		rep.Duration = time.Since(start).Round(time.Millisecond).String()
		fmt.Fprintln(stdout, rep.String())
		if rep.Result != "pass" {
			return 1
		}
		return 0
	}
	fmt.Fprintf(stderr, "devcheck: неизвестная команда %q\n", name)
	return 2
}

// goBinary возвращает бинарник go: GOROOT тулчейна, иначе «go» из PATH.
func goBinary() string {
	if root := runtime.GOROOT(); root != "" {
		candidate := filepath.Join(root, "bin", "go"+exeSuffix())
		if _, err := os.Stat(candidate); err == nil {
			return candidate
		}
	}
	return "go"
}

func exeSuffix() string {
	if runtime.GOOS == "windows" {
		return ".exe"
	}
	return ""
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}
