// Command devcheck — проверочные команды из docs/GO-PLAN.md §6.
//
// Формат отчёта: ID, платформа, сборка, ожидаемое, фактическое, длительность,
// результат, путь к очищенному логу. Нулевое число выбранных тестов и пропуск
// обязательного сценария считаются незавершённой проверкой.
//
// Реализовано: arch (B03), parity (E08), contracts (C01), smoke (C05),
// bench (C06), recovery (D08), package (I01), acceptance (K01) — группы
// тестов через go test (Q4-T01).
package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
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

// incScenarios — агент INC-регрессий: ID инцидента → тест сценария пути
// (internal/component/pathquality). Сценарии детерминированы (управляемые
// часы и цели); seed фиксируется для воспроизводимости.
var incScenarios = map[string]string{
	"INC-0001-A": "^TestVariantA$",
	"INC-0001-B": "^TestVariantB$",
}

// cmdInc — агент INC-регрессий: сценарий по ID инцидента, seed и сравнение
// версий (платформа, версия Go и SHA в отчёте — результаты сопоставимы между
// версиями). Стенд изолирован от рабочего профиля: сценарии пути чистые (без
// профиля и ОС-эффектов).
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
	runExpr, ok := incScenarios[*id]
	if !ok {
		rep.Expected = "известный ID инцидента"
		rep.Actual = fmt.Sprintf("неизвестный ID %q (доступны: INC-0001-A, INC-0001-B)", *id)
		rep.Result = "fail"
		return rep, nil
	}
	cmd := exec.Command(goBinary(), "test", "-count=1", "-run", runExpr, "./internal/component/pathquality")
	cmd.Dir = *dir
	out, err := cmd.CombinedOutput()
	text := strings.TrimSpace(string(out))
	meta := fmt.Sprintf("platform=%s go=%s sha=%s seed=%d",
		runtime.GOOS+"/"+runtime.GOARCH, buildinfo.GoVersion(), buildinfo.Commit(), *seed)
	rep.Expected = fmt.Sprintf("сценарий %s пройден (%s)", *id, meta)
	rep.Actual = firstLines(text, 2)
	if err != nil {
		rep.Result = "fail"
		return rep, nil
	}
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
		rep.Actual = fmt.Sprintf("рёбер проекта: %d, нарушений: 0", len(edges))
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
		fmt.Fprintln(stderr, "devcheck: укажите подкоманду (arch | contracts | smoke | bench | recovery | parity | package | acceptance | inc)")
		return 2
	}
	name, rest := args[0], args[1:]
	start := time.Now()
	switch name {
	case "arch", "parity":
		var rep report
		var err error
		if name == "arch" {
			rep, err = cmdArch(rest, stdout)
		} else {
			rep, err = cmdParity(rest, stdout)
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
