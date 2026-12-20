package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// writeFinalRun — временный журнал final-run из готового текста.
func writeFinalRun(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "final-run.json")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

const validFinalRun = `{
  "run": "test",
  "base_sha": "2d2ea7199bb76b4b514a3ba145afe403e682dd17",
  "code": "2d2ea71",
  "milestones": [
    {"id": "M00", "status": "PASS", "evidence": "база зафиксирована", "remaining": "-"},
    {"id": "M01", "status": "PARTIAL", "evidence": "локально проверено", "remaining": "живые стенды"},
    {"id": "M02", "status": "PASS", "evidence": "тесты пройдены", "remaining": "-"},
    {"id": "M03", "status": "PASS", "evidence": "тесты пройдены", "remaining": "-"},
    {"id": "M04", "status": "PASS", "evidence": "тесты пройдены", "remaining": "-"},
    {"id": "M05", "status": "PASS", "evidence": "тесты пройдены", "remaining": "-"},
    {"id": "M06", "status": "PASS", "evidence": "тесты пройдены", "remaining": "-"},
    {"id": "M07", "status": "PASS", "evidence": "тесты пройдены", "remaining": "-"},
    {"id": "M08", "status": "PASS", "evidence": "тесты пройдены", "remaining": "-"},
    {"id": "M09", "status": "BLOCKED", "evidence": "сценарии подготовлены", "remaining": "нет выделенной ВМ"},
    {"id": "M10", "status": "PASS", "evidence": "тесты пройдены", "remaining": "-"},
    {"id": "M11", "status": "PASS", "evidence": "тесты пройдены", "remaining": "-"},
    {"id": "M12", "status": "PASS", "evidence": "тесты пройдены", "remaining": "-"},
    {"id": "M13", "status": "PASS", "evidence": "тесты пройдены", "remaining": "-"},
    {"id": "M14", "status": "PASS", "evidence": "тесты пройдены", "remaining": "-"},
    {"id": "M15", "status": "PASS", "evidence": "тесты пройдены", "remaining": "-"},
    {"id": "M16", "status": "BLOCKED", "evidence": "сценарии подготовлены", "remaining": "нет выделенной ВМ"},
    {"id": "M17", "status": "PASS", "evidence": "замеры выполнены", "remaining": "-"},
    {"id": "M18", "status": "PASS", "evidence": "документация обновлена", "remaining": "-"}
  ]
}`

func TestFinalRun_Valid(t *testing.T) {
	path := writeFinalRun(t, validFinalRun)
	found, counts, err := checkFinalRunFile(path, false)
	if err != nil {
		t.Fatalf("валидный журнал: %v", err)
	}
	if len(found) != 0 {
		t.Fatalf("находки на валидном журнале: %v", found)
	}
	if counts["PASS"] != 16 || counts["PARTIAL"] != 1 || counts["BLOCKED"] != 2 {
		t.Fatalf("счётчики: %v", counts)
	}
}

func TestFinalRun_StrictRequiresAllPass(t *testing.T) {
	path := writeFinalRun(t, validFinalRun)
	found, _, err := checkFinalRunFile(path, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(found) != 3 {
		t.Fatalf("строгая проверка должна указать PARTIAL и два BLOCKED, получено: %v", found)
	}
}

func TestFinalRun_MissingID(t *testing.T) {
	doc := strings.Replace(validFinalRun,
		`{"id": "M07", "status": "PASS", "evidence": "тесты пройдены", "remaining": "-"},`, "", 1)
	path := writeFinalRun(t, doc)
	found, _, err := checkFinalRunFile(path, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(found) != 1 || found[0].id != "M07" || !strings.Contains(found[0].reason, "отсутствует") {
		t.Fatalf("ожидался пропуск M07, получено: %v", found)
	}
}

func TestFinalRun_DuplicateID(t *testing.T) {
	doc := strings.Replace(validFinalRun,
		`{"id": "M18", "status": "PASS", "evidence": "документация обновлена", "remaining": "-"}`,
		`{"id": "M00", "status": "PASS", "evidence": "дубль", "remaining": "-"}`, 1)
	path := writeFinalRun(t, doc)
	found, _, err := checkFinalRunFile(path, false)
	if err != nil {
		t.Fatal(err)
	}
	var dup bool
	for _, p := range found {
		if p.id == "M00" && strings.Contains(p.reason, "дубль") {
			dup = true
		}
	}
	if !dup {
		t.Fatalf("ожидался дубль M00, получено: %v", found)
	}
}

func TestFinalRun_PassWithoutEvidence(t *testing.T) {
	doc := strings.Replace(validFinalRun,
		`{"id": "M02", "status": "PASS", "evidence": "тесты пройдены", "remaining": "-"}`,
		`{"id": "M02", "status": "PASS", "evidence": "", "remaining": "-"}`, 1)
	path := writeFinalRun(t, doc)
	found, _, err := checkFinalRunFile(path, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(found) != 1 || found[0].id != "M02" {
		t.Fatalf("ожидалась пустая ссылка M02, получено: %v", found)
	}
}

func TestFinalRun_UnknownStatus(t *testing.T) {
	doc := strings.Replace(validFinalRun, `"status": "PARTIAL"`, `"status": "WIP"`, 1)
	path := writeFinalRun(t, doc)
	found, _, err := checkFinalRunFile(path, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(found) != 1 || found[0].id != "M01" || !strings.Contains(found[0].reason, "неизвестный статус") {
		t.Fatalf("ожидался неизвестный статус M01, получено: %v", found)
	}
}

func TestFinalRun_BadSHA(t *testing.T) {
	doc := strings.Replace(validFinalRun,
		`"base_sha": "2d2ea7199bb76b4b514a3ba145afe403e682dd17"`,
		`"base_sha": "not-a-sha"`, 1)
	path := writeFinalRun(t, doc)
	found, _, err := checkFinalRunFile(path, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(found) != 1 || !strings.Contains(found[0].reason, "base_sha") {
		t.Fatalf("ожидалась ошибка base_sha, получено: %v", found)
	}
}

func TestFinalRun_BlockedWithoutRemaining(t *testing.T) {
	doc := strings.Replace(validFinalRun,
		`{"id": "M09", "status": "BLOCKED", "evidence": "сценарии подготовлены", "remaining": "нет выделенной ВМ"}`,
		`{"id": "M09", "status": "BLOCKED", "evidence": "сценарии подготовлены", "remaining": ""}`, 1)
	path := writeFinalRun(t, doc)
	found, _, err := checkFinalRunFile(path, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(found) != 1 || found[0].id != "M09" {
		t.Fatalf("ожидался остаток M09, получено: %v", found)
	}
}

func TestFinalRun_UnknownIDRejected(t *testing.T) {
	doc := strings.Replace(validFinalRun, `"id": "M00"`, `"id": "M99"`, 1)
	path := writeFinalRun(t, doc)
	found, _, err := checkFinalRunFile(path, false)
	if err != nil {
		t.Fatal(err)
	}
	var outside bool
	for _, p := range found {
		if p.id == "M99" && strings.Contains(p.reason, "вне перечня") {
			outside = true
		}
	}
	if !outside {
		t.Fatalf("ожидался ID вне перечня M99, получено: %v", found)
	}
}

func TestFinalRun_BrokenJSON(t *testing.T) {
	path := writeFinalRun(t, "{не json")
	_, _, err := checkFinalRunFile(path, false)
	if err == nil {
		t.Fatal("ожидалась ошибка разбора")
	}
}

func TestRun_FinalRun_RealJournal(t *testing.T) {
	// Журнал репозитория должен проходить промежуточную проверку
	// (структура и непустые ссылки); strict — по состоянию прогона.
	var out, errb strings.Builder
	code := run([]string{"finalrun", "-C", "../.."}, &out, &errb)
	if code != 0 {
		t.Fatalf("промежуточная проверка журнала репозитория: код %d, вывод %q, ошибка %q",
			code, out.String(), errb.String())
	}
	if !strings.Contains(out.String(), "result=pass") {
		t.Errorf("отчёт не pass: %q", out.String())
	}
}
