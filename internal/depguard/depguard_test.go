package depguard

import (
	"strings"
	"testing"
)

const mod = ModulePath + "/"

func TestCheckEdges_ForbiddenLinkFails(t *testing.T) {
	// Приёмка B02: временная связь domain -> storage должна быть поймана.
	edges := []Edge{
		{Importer: mod + "internal/domain", Importee: mod + "internal/storage"},
	}
	v := CheckEdges(edges)
	if len(v) != 1 {
		t.Fatalf("ожидалось 1 нарушение, получено %d: %v", len(v), v)
	}
	if !strings.Contains(v[0].String(), "internal/storage") {
		t.Errorf("нарушение не указывает на importee: %v", v[0])
	}
}

func TestCheckEdges_AllowedLinks(t *testing.T) {
	edges := []Edge{
		{Importer: mod + "internal/kernel", Importee: mod + "internal/domain"},
		{Importer: mod + "internal/protocol", Importee: mod + "internal/domain"},
		{Importer: mod + "internal/daemon", Importee: mod + "internal/rpc"},
		{Importer: mod + "internal/daemon", Importee: mod + "internal/transport"},
		{Importer: mod + "internal/daemon", Importee: mod + "internal/supervisor"},
		{Importer: mod + "internal/storage", Importee: mod + "internal/kernel"},
		{Importer: mod + "internal/update", Importee: mod + "internal/storage"},
	}
	if v := CheckEdges(edges); len(v) != 0 {
		t.Fatalf("допустимые связи отмечены как нарушения: %v", v)
	}
}

func TestCheckEdges_KernelForbidsCmd(t *testing.T) {
	// PR 07: kernel не импортирует cmd (ни main-пакет, ни подпакеты).
	edges := []Edge{
		{Importer: mod + "internal/kernel/session", Importee: mod + "cmd/bypass-manager"},
		{Importer: mod + "internal/kernel", Importee: mod + "cmd/bypass-updater"},
	}
	v := CheckEdges(edges)
	if len(v) != 2 {
		t.Fatalf("ожидалось 2 нарушения (kernel -> cmd), получено %d: %v", len(v), v)
	}
	for _, x := range v {
		if !strings.Contains(x.Importee, "cmd/") {
			t.Errorf("нарушение не указывает на cmd: %v", x)
		}
	}
}

func TestCheckEdges_StdlibIgnored(t *testing.T) {
	edges := []Edge{
		{Importer: mod + "internal/domain", Importee: "fmt", Stdlib: true},
		{Importer: mod + "internal/daemon", Importee: "encoding/json", Stdlib: true},
	}
	if v := CheckEdges(edges); len(v) != 0 {
		t.Fatalf("внутренности stdlib отмечены как нарушения: %v", v)
	}
}

// M02 (отрицательный контроль): kernel/session — чистая модель: сеть, диск
// и ОС запрещены; допустимые импорты (time, protocol, domain) не нарушают.
func TestCheckEdges_SessionStdlibForbidden(t *testing.T) {
	bad := []Edge{
		{Importer: mod + "internal/kernel/session", Importee: "net/http", Stdlib: true},
		{Importer: mod + "internal/kernel/session", Importee: "os", Stdlib: true},
		{Importer: mod + "internal/kernel/session", Importee: "syscall", Stdlib: true},
		{Importer: mod + "internal/kernel/session", Importee: mod + "internal/storage"},
	}
	if v := CheckEdges(bad); len(v) != 4 {
		t.Fatalf("ожидалось 4 нарушения (net/os/syscall/storage), получено %d: %v", len(v), v)
	}
	good := []Edge{
		{Importer: mod + "internal/kernel/session", Importee: "time", Stdlib: true},
		{Importer: mod + "internal/kernel/session", Importee: "context", Stdlib: true},
		{Importer: mod + "internal/kernel/session", Importee: mod + "internal/protocol"},
		{Importer: mod + "internal/kernel/session", Importee: mod + "internal/domain/model"},
	}
	if v := CheckEdges(good); len(v) != 0 {
		t.Fatalf("допустимые связи session отмечены как нарушения: %v", v)
	}
	// Правило session не затрагивает другие пакеты kernel.
	other := []Edge{
		{Importer: mod + "internal/kernel", Importee: "os", Stdlib: true},
	}
	if v := CheckEdges(other); len(v) != 0 {
		t.Fatalf("правило session применено не к тому пакету: %v", v)
	}
}

func TestCheckEdges_TestEdgesFlagged(t *testing.T) {
	edges := []Edge{
		{Importer: mod + "internal/domain", Importee: mod + "internal/storage", Test: true},
	}
	v := CheckEdges(edges)
	if len(v) != 1 || !v[0].Test {
		t.Fatalf("тестовое нарушение не отмечено: %v", v)
	}
	if !strings.Contains(v[0].String(), "test") {
		t.Errorf("строка нарушения не различает prod/test: %v", v[0])
	}
}

func TestParseGoList(t *testing.T) {
	stream := strings.Join([]string{
		`{"ImportPath":"` + mod + `internal/domain","Imports":["fmt","` + mod + `internal/domain/sub"]}`,
		`{"ImportPath":"` + mod + `internal/kernel","Imports":["` + mod + `internal/domain"],"TestImports":["` + mod + `internal/storage"]}`,
		`{"ImportPath":"` + mod + `cmd/bypass-manager","Imports":["` + mod + `internal/daemon"],"XTestImports":["fmt"]}`,
		``,
	}, "\n")
	edges, err := ParseGoList(strings.NewReader(stream))
	if err != nil {
		t.Fatalf("ParseGoList: %v", err)
	}
	// domain -> domain/sub (внутреннее), kernel -> domain (prod),
	// kernel -> storage (test), cmd -> daemon (prod). fmt — stdlib-ребро
	// с флагом Stdlib (проверяется StdlibForbidden-правилами).
	prod, test, stdlib := 0, 0, 0
	for _, e := range edges {
		if e.Stdlib {
			stdlib++
		}
		if e.Test {
			test++
		} else {
			prod++
		}
	}
	if prod != 4 || test != 2 || stdlib != 2 {
		t.Fatalf("ожидалось prod=4 test=2 stdlib=2, получено prod=%d test=%d stdlib=%d: %v", prod, test, stdlib, edges)
	}
}

func TestParseGoList_Error(t *testing.T) {
	stream := `{"ImportPath":"` + mod + `broken","Error":{"Err":"syntax error"}}` + "\n"
	if _, err := ParseGoList(strings.NewReader(stream)); err == nil {
		t.Fatal("ожидалась ошибка на повреждённом пакете")
	}
}

func TestParseGoList_WindowsFileImports(t *testing.T) {
	// go list для GOOS=windows включает импорты из файлов *_windows.go;
	// для проверки достаточно, чтобы пакет с платформенным импортом попал в граф.
	// Внешний модуль (golang.org/x/...) не stdlib и в графе границ не участвует.
	stream := `{"ImportPath":"` + mod + `internal/transport","Imports":["` + mod + `internal/transport/inner","golang.org/x/sys/windows"]}` + "\n"
	edges, err := ParseGoList(strings.NewReader(stream))
	if err != nil {
		t.Fatalf("ParseGoList: %v", err)
	}
	if len(edges) != 1 || edges[0].Importee != mod+"internal/transport/inner" || edges[0].Stdlib {
		t.Fatalf("неожиданный граф: %v", edges)
	}
}
