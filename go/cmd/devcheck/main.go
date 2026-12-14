// Command devcheck — проверочные команды из docs/GO-PLAN.md §6.
//
// Формат отчёта: ID, платформа, сборка, ожидаемое, фактическое, длительность,
// результат, путь к очищенному логу. Нулевое число выбранных тестов и пропуск
// обязательного сценария считаются незавершённой проверкой.
//
// Реализовано: arch (B03), parity (E08). Остальные подкоманды появляются по
// карточкам плана (contracts — C01, smoke — C05, bench — C06, recovery — D08,
// package — I01, acceptance — K01) и до этого возвращают ненулевой код.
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

	"github.com/Blazeeers/bypass-manager/go/internal/buildinfo"
	"github.com/Blazeeers/bypass-manager/go/internal/depguard"
)

// planned — карточка плана, в которой подкоманда будет реализована.
var planned = map[string]string{
	"contracts":  "C01",
	"smoke":      "C05",
	"bench":      "C06",
	"recovery":   "D08",
	"parity":     "E08",
	"package":    "I01",
	"acceptance": "K01",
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
		fmt.Fprintln(stderr, "devcheck: укажите подкоманду (arch | contracts | smoke | bench | recovery | parity | package | acceptance)")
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
	}
	if card, ok := planned[name]; ok {
		fmt.Fprintf(stderr, "devcheck %s: не реализовано (появится в карточке %s)\n", name, card)
		return 2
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
