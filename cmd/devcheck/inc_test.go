package main

// Отрицательный контроль агента INC: нулевое число совпавших тестов не должно
// давать pass. Сценарий с отсутствующим именем теста — незавершённая проверка.

import (
	"regexp"
	"testing"
)

// TestParseIncJSONZeroMatch — поток без события нужного теста: Ran=false
// (нулевое число совпавших тестов не считается выполнением).
func TestParseIncJSONZeroMatch(t *testing.T) {
	out := []byte(`{"Action":"run","Package":"./internal/component/pathquality","Test":"TestOther"}` + "\n" +
		`{"Action":"pass","Package":"./internal/component/pathquality","Test":"TestOther"}` + "\n" +
		`{"Action":"output","Output":"ok\n"}` + "\n")
	res := parseIncJSON(out, regexp.MustCompile(`^TestVariantA$`))
	if res.Ran || res.Passed {
		t.Errorf("нулевое совпадение: ran=%v passed=%v, хотим false/false", res.Ran, res.Passed)
	}
}

// TestParseIncJSONPass — тест выполнен и завершён с pass.
func TestParseIncJSONPass(t *testing.T) {
	out := []byte(`{"Action":"run","Test":"TestVariantA"}` + "\n" +
		`{"Action":"pass","Test":"TestVariantA"}` + "\n")
	res := parseIncJSON(out, regexp.MustCompile(`^TestVariantA$`))
	if !res.Ran || !res.Passed {
		t.Errorf("ran=%v passed=%v, хотим true/true", res.Ran, res.Passed)
	}
}

// TestParseIncJSONFail — тест выполнен, но упал: Passed=false.
func TestParseIncJSONFail(t *testing.T) {
	out := []byte(`{"Action":"run","Test":"TestVariantA"}` + "\n" +
		`{"Action":"fail","Test":"TestVariantA"}` + "\n")
	res := parseIncJSON(out, regexp.MustCompile(`^TestVariantA$`))
	if !res.Ran || res.Passed {
		t.Errorf("ran=%v passed=%v, хотим true/false", res.Ran, res.Passed)
	}
}

// TestIncNegativeControlMissingTest — отрицательный контроль на реальном
// go test: сценарий с отсутствующим именем теста не даёт pass (Ran=false).
func TestIncNegativeControlMissingTest(t *testing.T) {
	res, err := runIncScenario("^TestThisTestDoesNotExist$", ".")
	if err != nil {
		// go test при нулевом совпадении завершается успешно (warning),
		// но err допустим и при ошибке запуска — контроль в Ran.
		_ = err
	}
	if res.Ran || res.Passed {
		t.Errorf("отсутствующий тест: ran=%v passed=%v, хотим false/false (не pass)", res.Ran, res.Passed)
	}
}
