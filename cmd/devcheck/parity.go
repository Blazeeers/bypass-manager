package main

import (
	"bufio"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

var (
	portStatuses = map[string]bool{
		"NOT_STARTED": true, "IN_PROGRESS": true, "DONE": true, "DIVERGENCE_OK": true,
	}
	testStatuses = map[string]bool{
		"NOT_TESTED": true, "TESTED": true, "GOLDEN": true, "DIFFERENTIAL": true,
	}
	parityFields = 12
)

// parityProblem — одна находка: строка матрицы и что с ней не так.
type parityProblem struct {
	line   int
	id     string
	reason string
}

func (p parityProblem) String() string {
	if p.id != "" {
		return fmt.Sprintf("строка %d (%s): %s", p.line, p.id, p.reason)
	}
	return fmt.Sprintf("строка %d: %s", p.line, p.reason)
}

// checkParityFile — полнота переноса (карточка E08): формат parity.tsv,
// уникальность ID, допустимые статусы, согласованность (DIVERGENCE_OK требует
// объяснения расхождения; DONE требует существующего go_location). Возвращает
// находки и счётчики по статусам. Искусственно удалённая или сломанная
// регистрация — находка с ID, даже если остальные строки в порядке.
func checkParityFile(path, moduleDir string) ([]parityProblem, map[string]int, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, nil, err
	}
	defer f.Close()
	var found []parityProblem
	counts := map[string]int{}
	seenIDs := map[string]int{}
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 1024*1024), 1024*1024)
	lineNo := 0
	headerDone := false
	for scanner.Scan() {
		lineNo++
		text := scanner.Text()
		trimmed := strings.TrimSpace(text)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		fields := strings.Split(text, "\t")
		if !headerDone {
			headerDone = true
			if len(fields) != parityFields || strings.TrimSpace(fields[0]) != "id" {
				return nil, nil, fmt.Errorf("заголовок parity.tsv: %d полей, хотим %d", len(fields), parityFields)
			}
			continue
		}
		id := ""
		if len(fields) > 0 {
			id = strings.TrimSpace(fields[0])
		}
		if len(fields) != parityFields {
			found = append(found, parityProblem{lineNo, id, fmt.Sprintf("полей %d, хотим %d", len(fields), parityFields)})
			continue
		}
		if prev, dup := seenIDs[id]; dup {
			found = append(found, parityProblem{lineNo, id, fmt.Sprintf("повтор ID (первая строка %d)", prev)})
			continue
		}
		seenIDs[id] = lineNo
		portStatus := strings.TrimSpace(fields[9])
		testStatus := strings.TrimSpace(fields[10])
		divergences := strings.TrimSpace(fields[11])
		if !portStatuses[portStatus] {
			found = append(found, parityProblem{lineNo, id, "неизвестный порт-статус: " + portStatus})
		}
		if !testStatuses[testStatus] {
			found = append(found, parityProblem{lineNo, id, "неизвестный тест-статус: " + testStatus})
		}
		if portStatus == "DIVERGENCE_OK" && (divergences == "" || divergences == "-") {
			found = append(found, parityProblem{lineNo, id, "расхождение без объяснения (нужна ссылка на ADR и нормативный тест)"})
		}
		// QR14: исполняемая матрица — строки, заявленные как покрытые тестом
		// (DONE/TESTED/GOLDEN/DIFFERENTIAL), должны ссылаться на существующий
		// пакет; иначе выходной код devcheck parity отражает неполное покрытие.
		tested := portStatus == "DONE" || testStatus == "TESTED" || testStatus == "GOLDEN" || testStatus == "DIFFERENTIAL"
		if tested {
			loc := strings.TrimSpace(fields[7])
			if loc != "" && strings.HasPrefix(loc, "internal/") {
				dir := filepath.Join(moduleDir, filepath.FromSlash(loc))
				if !hasGoFiles(dir) {
					found = append(found, parityProblem{lineNo, id, "go_location не существует: " + loc})
				}
			}
		}
		counts[portStatus]++
		counts[testStatus]++
	}
	if err := scanner.Err(); err != nil {
		return nil, nil, err
	}
	return found, counts, nil
}

func hasGoFiles(dir string) bool {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	for _, entry := range entries {
		if !entry.IsDir() && strings.HasSuffix(entry.Name(), ".go") {
			return true
		}
	}
	return false
}

// cmdParity — подкоманда devcheck parity.
func cmdParity(args []string, stdout io.Writer) (report, error) {
	rep := newReport("parity")
	fs := flag.NewFlagSet("parity", flag.ContinueOnError)
	fs.SetOutput(stdout)
	dir := fs.String("C", ".", "каталог Go-модуля")
	file := fs.String("file", "", "путь к parity.tsv (по умолчанию <модуль>/contracts/parity.tsv)")
	if err := fs.Parse(args); err != nil {
		return rep, err
	}
	path := *file
	if path == "" {
		path = filepath.Join(*dir, "contracts", "parity.tsv")
	}
	found, counts, err := checkParityFile(path, *dir)
	if err != nil {
		rep.Expected = "матрица parity прочитана"
		rep.Actual = err.Error()
		rep.Result = "fail"
		return rep, nil
	}
	rep.Expected = "матрица полна и согласована"
	summary := fmt.Sprintf("строк: %d; DONE: %d; DIVERGENCE_OK: %d; NOT_STARTED: %d; IN_PROGRESS: %d; GOLDEN: %d; TESTED: %d",
		counts["NOT_STARTED"]+counts["IN_PROGRESS"]+counts["DONE"]+counts["DIVERGENCE_OK"],
		counts["DONE"], counts["DIVERGENCE_OK"], counts["NOT_STARTED"], counts["IN_PROGRESS"],
		counts["GOLDEN"], counts["TESTED"])
	if len(found) == 0 {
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
	rep.Actual = fmt.Sprintf("%s; находок: %d: %s", summary, len(found), strings.TrimSuffix(b.String(), "; "))
	rep.Result = "fail"
	return rep, nil
}
