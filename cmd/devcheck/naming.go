package main

import (
	"flag"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// namingPattern — имена сервисов и legacy-полей, которые не должны
// проникать в планировщик (internal/kernel/routing): группы адресуются
// стабильным ID каталога, а не именами YouTube/Discord.
var namingPattern = regexp.MustCompile(`(?i)(youtube|discord|telegram|lastapplied|lastuser|mismatchsince|stream_a|stream_b|youtubestream|discordstream)`)

// namingFindings — найденные именные условия: file:line: идентификатор.
type namingFinding struct {
	File  string
	Line  int
	Ident string
}

func (f namingFinding) String() string {
	return fmt.Sprintf("%s:%d: %s", f.File, f.Line, f.Ident)
}

// namingExemptFiles — единственный разрешённый адаптер совместимости:
// он переводит старые поля DTO в GroupStates и обратно.
var namingExemptFiles = map[string]bool{"compat.go": true}

// namingDTOStructs — DTO plan.go, где legacy-поля объявлены для старых
// клиентов. Проверяются только объявления полей этих структур; любые
// другие ссылки на именные поля в plan.go считаются находкой.
var namingDTOStructs = map[string]bool{"Settings": true, "Budgets": true, "Decision": true}

// scanNamingFile разбирает один файл пакета routing и возвращает
// совпадения в идентификаторах, селекторах и строковых литералах.
// Комментарии не сканируются (parser без ParseComments).
func scanNamingFile(path string) ([]namingFinding, error) {
	base := filepath.Base(path)
	if strings.HasSuffix(base, "_test.go") || namingExemptFiles[base] {
		return nil, nil
	}
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, path, nil, 0)
	if err != nil {
		return nil, err
	}
	allowed := map[token.Pos]bool{}
	if base == "plan.go" {
		// Разрешены только имена полей в объявлениях Settings/Budgets/Decision.
		for _, decl := range file.Decls {
			gen, ok := decl.(*ast.GenDecl)
			if !ok || gen.Tok != token.TYPE {
				continue
			}
			for _, spec := range gen.Specs {
				ts, ok := spec.(*ast.TypeSpec)
				if !ok || !namingDTOStructs[ts.Name.Name] {
					continue
				}
				st, ok := ts.Type.(*ast.StructType)
				if !ok {
					continue
				}
				for _, field := range st.Fields.List {
					for _, name := range field.Names {
						allowed[name.Pos()] = true
					}
				}
			}
		}
	}
	skip := map[token.Pos]bool{}
	var out []namingFinding
	add := func(pos token.Pos, text string) {
		if allowed[pos] || skip[pos] || !namingPattern.MatchString(text) {
			return
		}
		p := fset.Position(pos)
		out = append(out, namingFinding{File: path, Line: p.Line, Ident: text})
	}
	ast.Inspect(file, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.SelectorExpr:
			// Ссылки на привязки каталога servicecatalog.Legacy* — не
			// именные условия: это константы адаптера каталога.
			if id, ok := x.X.(*ast.Ident); ok && id.Name == "servicecatalog" && strings.HasPrefix(x.Sel.Name, "Legacy") {
				skip[x.Sel.Pos()] = true
			}
		case *ast.Ident:
			add(x.NamePos, x.Name)
		case *ast.BasicLit:
			if x.Kind == token.STRING {
				if value, err := strconv.Unquote(x.Value); err == nil {
					if namingPattern.MatchString(value) {
						add(x.ValuePos, x.Value)
					}
				}
			}
		}
		return true
	})
	return out, nil
}

// scanNamingDir сканирует все .go-файлы (кроме тестов) в каталоге пакета.
func scanNamingDir(dir string) ([]namingFinding, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var out []namingFinding
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") || strings.HasSuffix(entry.Name(), "_test.go") {
			continue
		}
		found, err := scanNamingFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			return nil, err
		}
		out = append(out, found...)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].File != out[j].File {
			return out[i].File < out[j].File
		}
		if out[i].Line != out[j].Line {
			return out[i].Line < out[j].Line
		}
		return out[i].Ident < out[j].Ident
	})
	return out, nil
}

// cmdNaming — запрет новых именных условий по сервисам в
// internal/kernel/routing: ноль совпадений — pass, остаток — fail со
// списком file:line: идентификатор.
func cmdNaming(args []string, stdout io.Writer) (report, error) {
	rep := newReport("naming")
	fs := flag.NewFlagSet("naming", flag.ContinueOnError)
	fs.SetOutput(stdout)
	dir := fs.String("C", ".", "каталог Go-модуля")
	if err := fs.Parse(args); err != nil {
		return rep, err
	}
	root := filepath.Join(*dir, "internal", "kernel", "routing")
	rep.Expected = "в internal/kernel/routing нет именных условий по сервисам (кроме compat.go и объявлений DTO plan.go)"
	findings, err := scanNamingDir(root)
	if err != nil {
		rep.Actual = "сканирование не выполнено: " + err.Error()
		rep.Result = "fail"
		return rep, nil
	}
	exclusions := "исключения: compat.go (адаптер совместимости), plan.go (только объявления полей DTO Settings/Budgets/Decision), *_test.go"
	if len(findings) == 0 {
		rep.Actual = "совпадений: 0; " + exclusions
		rep.Result = "pass"
		return rep, nil
	}
	parts := make([]string, 0, len(findings))
	for i, f := range findings {
		rel, rerr := filepath.Rel(*dir, f.File)
		if rerr != nil {
			rel = f.File
		}
		line := fmt.Sprintf("%s:%d: %s", filepath.ToSlash(rel), f.Line, f.Ident)
		fmt.Fprintln(stdout, line)
		parts = append(parts, line)
		_ = i
	}
	rep.Actual = fmt.Sprintf("совпадений: %d: %s; %s", len(findings), strings.Join(parts, "; "), exclusions)
	rep.Result = "fail"
	return rep, nil
}
