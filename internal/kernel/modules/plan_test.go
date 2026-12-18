package modules

// Тесты решателя M04.5: детерминированный план, топологический порядок,
// проверка платформы/API, конфликты, циклы, нехватка зависимостей.

import (
	"strings"
	"testing"

	mod "github.com/Blazeeers/bypass-manager/contracts/modules/v1"
)

var host = Host{OS: "linux", Arch: "amd64", HostAPI: 1}

func mk(id, version string, provides, requires, conflicts []string) mod.Manifest {
	return mod.Manifest{
		Schema: 1, ID: id, Version: version, Kind: mod.KindService,
		OS: "linux", Arch: "amd64", HostAPI: mod.APIRange{Min: 1, Max: 1},
		ModuleAPI: 1, Entry: "bin/" + id,
		Provides: provides, Requires: requires, Conflicts: conflicts,
		Files: []mod.FileEntry{{Path: "bin/" + id, SHA256: strings.Repeat("a", 64), Size: 1}},
	}
}

func ids(order []mod.Manifest) []string {
	out := make([]string, 0, len(order))
	for _, m := range order {
		out = append(out, m.ID)
	}
	return out
}

func eq(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestResolveSimple(t *testing.T) {
	cat := map[string][]mod.Manifest{"m": {mk("m", "1.0.0", nil, nil, nil)}}
	plan, err := Resolve(cat, []Want{{ID: "m"}}, host)
	if err != nil {
		t.Fatal(err)
	}
	if !eq(ids(plan.StartOrder), []string{"m"}) {
		t.Errorf("порядок = %v, хотим [m]", ids(plan.StartOrder))
	}
	if !eq(ids(plan.StopOrder), []string{"m"}) {
		t.Errorf("остановка = %v, хотим [m]", ids(plan.StopOrder))
	}
}

func TestResolveDependencyOrder(t *testing.T) {
	// A требует возможность, которую предоставляет B: B раньше A.
	cat := map[string][]mod.Manifest{
		"a": {mk("a", "1.0.0", []string{"a.feat"}, []string{"b.feat"}, nil)},
		"b": {mk("b", "1.0.0", []string{"b.feat"}, nil, nil)},
	}
	plan, err := Resolve(cat, []Want{{ID: "a"}}, host)
	if err != nil {
		t.Fatal(err)
	}
	if !eq(ids(plan.StartOrder), []string{"b", "a"}) {
		t.Errorf("порядок = %v, хотим [b a] (зависимость раньше)", ids(plan.StartOrder))
	}
	// Остановка — обратный порядок.
	if !eq(ids(plan.StopOrder), []string{"a", "b"}) {
		t.Errorf("остановка = %v, хотим [a b]", ids(plan.StopOrder))
	}
}

func TestResolveVersionSelection(t *testing.T) {
	cat := map[string][]mod.Manifest{
		"m": {mk("m", "1.9.0", nil, nil, nil), mk("m", "1.10.0", nil, nil, nil)},
	}
	// "" — наибольшая по числовому правилу: 1.10.0 > 1.9.0.
	plan, err := Resolve(cat, []Want{{ID: "m"}}, host)
	if err != nil {
		t.Fatal(err)
	}
	if plan.StartOrder[0].Version != "1.10.0" {
		t.Errorf("версия = %q, хотим 1.10.0 (числовое сравнение)", plan.StartOrder[0].Version)
	}
	// Точная версия.
	plan2, err := Resolve(cat, []Want{{ID: "m", Version: "1.9.0"}}, host)
	if err != nil {
		t.Fatal(err)
	}
	if plan2.StartOrder[0].Version != "1.9.0" {
		t.Errorf("версия = %q, хотим 1.9.0", plan2.StartOrder[0].Version)
	}
	// Несуществующая версия — ошибка.
	if _, err := Resolve(cat, []Want{{ID: "m", Version: "2.0.0"}}, host); err == nil {
		t.Error("несуществующая версия должна давать ошибку")
	}
}

func TestResolvePlatformMismatch(t *testing.T) {
	cat := map[string][]mod.Manifest{"m": {mk("m", "1.0.0", nil, nil, nil)}}
	// Хост с другой ОС.
	if _, err := Resolve(cat, []Want{{ID: "m"}}, Host{OS: "windows", Arch: "amd64", HostAPI: 1}); err == nil {
		t.Error("несовпадение ОС должно давать ошибку")
	}
	// HostAPI вне диапазона.
	m := mk("m", "1.0.0", nil, nil, nil)
	m.HostAPI = mod.APIRange{Min: 2, Max: 3}
	cat2 := map[string][]mod.Manifest{"m": {m}}
	if _, err := Resolve(cat2, []Want{{ID: "m"}}, host); err == nil {
		t.Error("host_api вне диапазона должен давать ошибку")
	}
}

func TestResolveConflict(t *testing.T) {
	cat := map[string][]mod.Manifest{
		"a": {mk("a", "1.0.0", nil, nil, []string{"b"})},
		"b": {mk("b", "1.0.0", nil, nil, nil)},
	}
	if _, err := Resolve(cat, []Want{{ID: "a"}, {ID: "b"}}, host); err == nil {
		t.Error("конфликт выбранных модулей должен давать ошибку")
	}
}

func TestResolveCycle(t *testing.T) {
	cat := map[string][]mod.Manifest{
		"a": {mk("a", "1.0.0", []string{"a.feat"}, []string{"b.feat"}, nil)},
		"b": {mk("b", "1.0.0", []string{"b.feat"}, []string{"a.feat"}, nil)},
	}
	if _, err := Resolve(cat, []Want{{ID: "a"}}, host); err == nil {
		t.Error("цикл должен давать ошибку")
	}
}

func TestResolveMissingProvider(t *testing.T) {
	cat := map[string][]mod.Manifest{"a": {mk("a", "1.0.0", nil, []string{"ghost.feat"}, nil)}}
	if _, err := Resolve(cat, []Want{{ID: "a"}}, host); err == nil {
		t.Error("нехватка поставщика возможности должна давать ошибку")
	}
}

func TestResolveMissingModule(t *testing.T) {
	cat := map[string][]mod.Manifest{}
	if _, err := Resolve(cat, []Want{{ID: "nope"}}, host); err == nil {
		t.Error("отсутствующий модуль должен давать ошибку")
	}
}

func TestResolveDeterminism(t *testing.T) {
	cat := map[string][]mod.Manifest{
		"c": {mk("c", "1.0.0", []string{"c.feat"}, []string{"b.feat"}, nil)},
		"b": {mk("b", "1.0.0", []string{"b.feat"}, []string{"a.feat"}, nil)},
		"a": {mk("a", "1.0.0", []string{"a.feat"}, nil, nil)},
	}
	wants := []Want{{ID: "c"}}
	p1, err := Resolve(cat, wants, host)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 5; i++ {
		p2, err := Resolve(cat, wants, host)
		if err != nil {
			t.Fatal(err)
		}
		if !eq(ids(p1.StartOrder), ids(p2.StartOrder)) {
			t.Errorf("недетерминизм: %v vs %v", ids(p1.StartOrder), ids(p2.StartOrder))
		}
	}
	// Цепочка c→b→a: порядок a, b, c.
	if !eq(ids(p1.StartOrder), []string{"a", "b", "c"}) {
		t.Errorf("порядок = %v, хотим [a b c]", ids(p1.StartOrder))
	}
}
