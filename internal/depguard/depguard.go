// Package depguard проверяет границы архитектурных импортов проекта.
//
// Граф строится командой `go list -json ./...` (файлы с суффиксами _windows.go
// и _linux.go попадают в Imports автоматически — go list учитывает теги
// сборки текущего GOOS). Проверяются только прямые импорты проекта;
// внутренности стандартной библиотеки нарушением не считаются.
// Production-импорты (Imports) и тестовые (TestImports/XTestImports)
// различаются: правило может запрещать или разрешать их отдельно.
package depguard

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"
)

// ModulePath — префикс внутренних импортов проекта.
const ModulePath = "github.com/Blazeeers/bypass-manager"

// Edge — прямое импортирование внутри проекта или из стандартной библиотеки.
type Edge struct {
	Importer string // путь импортирующего пакета
	Importee string // путь импортируемого пакета
	Test     bool   // пришло из TestImports/XTestImports
	Stdlib   bool   // импортируемый пакет — стандартная библиотека
}

// Violation — нарушенное правило.
type Violation struct {
	Importer string
	Importee string
	Rule     string
	Test     bool
}

func (v Violation) String() string {
	kind := "prod"
	if v.Test {
		kind = "test"
	}
	return fmt.Sprintf("%s -> %s (%s, %s)", v.Importer, v.Importee, v.Rule, kind)
}

// Rule запрещает импорты с указанных префиксов пакету-владельцу.
// Allow — исключения из запрета (проверяются после Forbidden).
// StdlibForbidden — запрещённые префиксы пакетов стандартной библиотеки
// (M02: чистая логика без сети/диска/ОС); проверяются по рёбрам Stdlib.
type Rule struct {
	Package         string   // суффикс пути импортирующего пакета, напр. "internal/domain"
	Forbidden       []string // запрещённые суффиксы импортируемых пакетов проекта
	Allow           []string // разрешённые исключения
	StdlibForbidden []string // запрещённые префиксы stdlib (net, os, syscall, ...)
	Note            string
}

// Rules — таблица границ (docs/GO-PLAN.md §2 «Карта кода», docs/architecture.md).
// Суффиксы сопоставляются по пути после префикса модуля.
var Rules = []Rule{
	{Package: "internal/domain", Forbidden: []string{"internal/"},
		Allow: []string{"internal/domain"},
		Note:  "domain — чистая логика: без внутренних зависимостей"},
	{Package: "internal/protocol", Forbidden: []string{
		"internal/kernel", "internal/daemon", "internal/platform", "internal/storage",
		"internal/transport", "internal/supervisor", "internal/worker", "internal/client",
		"internal/rpc", "internal/update", "internal/migration", "internal/observability"},
		Note: "protocol — DTO и схемы без зависимостей от kernel и платформ"},
	{Package: "internal/kernel", Forbidden: []string{
		"internal/daemon", "internal/platform", "internal/transport", "internal/client",
		"internal/rpc", "internal/supervisor", "internal/worker", "internal/update",
		"internal/migration", "cmd"},
		Note: "kernel зависит от domain; адаптеры и сервер — через порты; без cmd"},
	{Package: "internal/kernel/session",
		Forbidden: []string{
			"internal/storage", "internal/component", "internal/engine", "internal/helper",
			"internal/observability"},
		StdlibForbidden: []string{"net", "os", "syscall"},
		Note: "kernel/session — чистая модель переходов: без сети, диска и ОС; " +
			"часы — параметр now (wall clock вне модели)"},
	{Package: "internal/client", Forbidden: []string{
		"internal/daemon", "internal/kernel", "internal/rpc", "internal/supervisor",
		"internal/worker", "internal/platform", "internal/update", "internal/migration"},
		Note: "client/sdk — без импортов реализации сервера (transport — общий, DialContext)"},
	{Package: "internal/daemon", Forbidden: []string{"internal/platform", "internal/client"},
		Note: "daemon не содержит правил конкретной ОС"},
	{Package: "internal/storage", Forbidden: []string{
		"internal/daemon", "internal/client", "internal/rpc", "internal/update",
		"internal/migration"},
		Note: "storage — хранилище и миграции"},
	{Package: "internal/platform", Forbidden: []string{
		"internal/daemon", "internal/client", "internal/rpc", "internal/supervisor",
		"internal/worker", "internal/update", "internal/migration"},
		Note: "platform — адаптеры ОС"},
	{Package: "internal/supervisor", Forbidden: []string{
		"internal/daemon", "internal/client", "internal/rpc", "internal/update",
		"internal/migration"},
		Note: "supervisor — жизненный цикл worker-процессов"},
	{Package: "internal/worker", Forbidden: []string{
		"internal/daemon", "internal/kernel", "internal/client", "internal/rpc",
		"internal/platform", "internal/update", "internal/migration"},
		Note: "worker — изолированный процесс"},
	{Package: "internal/rpc", Forbidden: []string{
		"internal/daemon", "internal/kernel", "internal/platform", "internal/update",
		"internal/migration"},
		Note: "rpc — обработчики API"},
	{Package: "internal/transport", Forbidden: []string{
		"internal/daemon", "internal/kernel", "internal/client", "internal/rpc",
		"internal/update", "internal/migration"},
		Note: "transport — локальный транспорт"},
	{Package: "internal/update", Forbidden: []string{
		"internal/daemon", "internal/client", "internal/rpc"},
		Note: "update — не зависит от запущенного daemon"},
	{Package: "internal/migration", Forbidden: []string{
		"internal/daemon", "internal/client", "internal/rpc", "internal/update"},
		Note: "migration — односторонняя зависимость от storage"},
	{Package: "internal/observability", Forbidden: []string{
		"internal/daemon", "internal/kernel", "internal/platform", "internal/client",
		"internal/rpc", "internal/update", "internal/migration"},
		Note: "observability — сквозная наблюдаемость"},
}

// suffixOf возвращает суффикс пути пакета после префикса модуля.
func suffixOf(pkg string) (string, bool) {
	if !strings.HasPrefix(pkg, ModulePath+"/") {
		return "", false
	}
	return strings.TrimPrefix(pkg, ModulePath+"/"), true
}

func matchesAny(suffix string, prefixes []string) bool {
	for _, p := range prefixes {
		p = strings.TrimSuffix(p, "/")
		if suffix == p || strings.HasPrefix(suffix, p+"/") {
			return true
		}
	}
	return false
}

// CheckEdges проверяет рёбра графа по таблице Rules. Рёбра проекта
// проверяются по Forbidden/Allow; рёбра stdlib — по StdlibForbidden.
func CheckEdges(edges []Edge) []Violation {
	var violations []Violation
	for _, e := range edges {
		importer, ok := suffixOf(e.Importer)
		if !ok {
			continue
		}
		for _, r := range Rules {
			if importer != r.Package && !strings.HasPrefix(importer, r.Package+"/") {
				continue
			}
			if e.Stdlib {
				if len(r.StdlibForbidden) > 0 && matchesAny(e.Importee, r.StdlibForbidden) {
					violations = append(violations, Violation{
						Importer: e.Importer, Importee: e.Importee,
						Rule: r.Note, Test: e.Test,
					})
				}
				continue
			}
			importee, ok := suffixOf(e.Importee)
			if !ok {
				continue // внутренность stdlib — не нарушение
			}
			if matchesAny(importee, r.Forbidden) && !matchesAny(importee, r.Allow) {
				violations = append(violations, Violation{
					Importer: e.Importer, Importee: e.Importee,
					Rule: r.Note, Test: e.Test,
				})
				break
			}
		}
	}
	return violations
}

// goListPackage — одна запись вывода `go list -json`.
type goListPackage struct {
	ImportPath   string   `json:"ImportPath"`
	Imports      []string `json:"Imports"`
	TestImports  []string `json:"TestImports"`
	XTestImports []string `json:"XTestImports"`
	Error        *struct {
		Err string `json:"Err"`
	} `json:"Error"`
}

// ParseGoList разбирает поток объектов `go list -json ./...` в рёбра проекта.
func ParseGoList(r io.Reader) ([]Edge, error) {
	dec := json.NewDecoder(r)
	var edges []Edge
	for {
		var pkg goListPackage
		if err := dec.Decode(&pkg); err != nil {
			if err == io.EOF {
				break
			}
			return nil, fmt.Errorf("go list: разбор: %w", err)
		}
		if pkg.Error != nil {
			return nil, fmt.Errorf("go list: %s: %s", pkg.ImportPath, pkg.Error.Err)
		}
		add := func(imports []string, test bool) {
			for _, imp := range imports {
				if _, ok := suffixOf(imp); ok {
					edges = append(edges, Edge{Importer: pkg.ImportPath, Importee: imp, Test: test})
					continue
				}
				// Не проект: stdlib (нет точки в первом сегменте пути) помечается
				// для StdlibForbidden-правил; внешние модули отбрасываются.
				if isStdlib(imp) {
					edges = append(edges, Edge{Importer: pkg.ImportPath, Importee: imp, Test: test, Stdlib: true})
				}
			}
		}
		add(pkg.Imports, false)
		add(pkg.TestImports, true)
		add(pkg.XTestImports, true)
	}
	return edges, nil
}

// isStdlib — путь стандартной библиотеки: в первом сегменте нет точки
// (внешние модули вида golang.org/x/... отбрасываются).
func isStdlib(imp string) bool {
	seg := imp
	if i := strings.IndexByte(imp, '/'); i >= 0 {
		seg = imp[:i]
	}
	return !strings.Contains(seg, ".")
}
