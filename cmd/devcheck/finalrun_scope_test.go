package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// scopeModuleDir — временный модуль с журналом и parity.tsv для проверки
// текущего объёма (-scope current). parity: заголовок + 362 строки данных,
// четыре ID закрыты (DONE/TESTED + ссылка на тест).
func scopeModuleDir(t *testing.T, baseSHA string, openMEvidence map[string]string, idStatus map[string][2]string, parityDataLines int) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "docs", "progress"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "contracts"), 0o755); err != nil {
		t.Fatal(err)
	}
	// Журнал: все M00–M18, открытые M с заданными доказательствами.
	base := loadScopeBaseline()
	var b strings.Builder
	b.WriteString(`{"run":"test","base_sha":"` + baseSHA + `","code":"40e3d27","milestones":[`)
	for i, id := range finalRunMilestones {
		ev := "доказательство"
		if custom, ok := openMEvidence[id]; ok {
			ev = custom
		}
		if i > 0 {
			b.WriteString(",")
		}
		b.WriteString(`{"id":"` + id + `","status":"PASS","evidence":"` + ev + `","remaining":"-","excluded_tests":` + jsonString(base.Excluded[id]) + `}`)
	}
	b.WriteString("]}")
	if err := os.WriteFile(filepath.Join(dir, "docs", "progress", "final-run.json"), []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	// parity.tsv: заголовок + parityDataLines строк данных.
	var p strings.Builder
	p.WriteString("id\tcategory\tname\tdescription\tsource_app\toses\texpected_behavior\tgo_location\tgo_plan_task\tport_status\ttest_status\tknown_divergences\n")
	ids := append([]string{}, currentScopeIDs...)
	for _, name := range base.IDs {
		if !slices.Contains(currentScopeIDs, name) {
			ids = append(ids, name)
		}
	}
	for i := 0; i < parityDataLines; i++ {
		if i < len(currentScopeIDs) {
			id := ids[i]
			st := [2]string{"DONE", "TESTED"}
			if custom, ok := idStatus[id]; ok {
				st = custom
			}
			ref := "TestX"
			if st[0] == "DONE" && st[1] == "TESTED" {
				ref = "TestReal"
			}
			p.WriteString(id + "\tcat\tname\tdesc\tcore\tlinux;windows\tbeh\tinternal/daemon\tD07\t" + st[0] + "\t" + st[1] + "\t" + ref + "\n")
			continue
		}
		p.WriteString(ids[i] + "\tcat\tname\tdesc\tcore\tlinux\tbeh\tinternal/daemon\tX\tNOT_STARTED\tNOT_TESTED\t-\n")
	}
	if err := os.WriteFile(filepath.Join(dir, "contracts", "parity.tsv"), []byte(p.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "internal", "daemon"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "real_test.go"), []byte("package sample\nimport \"testing\"\nfunc TestReal(t *testing.T){ t.Log(1) }"), 0600); err != nil {
		t.Fatal(err)
	}
	var steps strings.Builder
	steps.WriteString("package sample\nimport \"testing\"\n")
	for _, name := range base.Steps {
		steps.WriteString("func " + name + "(t *testing.T){ t.Log(1) }\n")
	}
	if err := os.WriteFile(filepath.Join(dir, "steps_test.go"), []byte(steps.String()), 0600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestScopeCurrent_Valid(t *testing.T) {
	dir := scopeModuleDir(t, currentScopeBase, nil, nil, currentScopeParityLines)
	found := checkCurrentScope(dir)
	if len(found) != 0 {
		t.Fatalf("валидный текущий объём: %v", found)
	}
}

func TestScopeCurrent_WrongBase(t *testing.T) {
	dir := scopeModuleDir(t, "0000000000000000000000000000000000000000", nil, nil, currentScopeParityLines)
	found := checkCurrentScope(dir)
	if len(found) == 0 {
		t.Fatal("чужая база должна отклоняться")
	}
}

func TestScopeCurrent_EmptyMEvidence(t *testing.T) {
	dir := scopeModuleDir(t, currentScopeBase, map[string]string{"M05": ""}, nil, currentScopeParityLines)
	found := checkCurrentScope(dir)
	if len(found) == 0 {
		t.Fatal("открытый M без доказательства должен отклоняться")
	}
}

func TestScopeCurrent_IDNotDone(t *testing.T) {
	dir := scopeModuleDir(t, currentScopeBase, nil, map[string][2]string{"FMT-SECRETS": {"NOT_STARTED", "NOT_TESTED"}}, currentScopeParityLines)
	found := checkCurrentScope(dir)
	if len(found) == 0 {
		t.Fatal("ID не DONE/TESTED должен отклоняться")
	}
}

func TestScopeCurrent_WrongParityCount(t *testing.T) {
	dir := scopeModuleDir(t, currentScopeBase, nil, nil, currentScopeParityLines-1)
	found := checkCurrentScope(dir)
	if len(found) == 0 {
		t.Fatal("неверный parity-знаменатель должен отклоняться")
	}
}

func TestScopeRejectsFailedJournalAndMissingTest(t *testing.T) {
	dir := scopeModuleDir(t, currentScopeBase, nil, nil, currentScopeParityLines)
	path := filepath.Join(dir, "docs", "progress", "final-run.json")
	b, _ := os.ReadFile(path)
	if err := os.WriteFile(path, []byte(strings.ReplaceAll(string(b), "PASS", "FAIL")), 0600); err != nil {
		t.Fatal(err)
	}
	if len(checkCurrentScope(dir)) == 0 {
		t.Fatal("FAIL accepted")
	}
	if err := os.WriteFile(path, b, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, "real_test.go")); err != nil {
		t.Fatal(err)
	}
	if len(checkCurrentScope(dir)) == 0 {
		t.Fatal("missing test accepted")
	}
}

func jsonString(s string) string { b, _ := json.Marshal(s); return string(b) }
func TestScopeRejectsReplacedObligation(t *testing.T) {
	dir := scopeModuleDir(t, currentScopeBase, nil, nil, currentScopeParityLines)
	path := filepath.Join(dir, "contracts", "parity.tsv")
	b, _ := os.ReadFile(path)
	if err := os.WriteFile(path, []byte(strings.Replace(string(b), "IPC-CORE-HELLO", "UNRELATED", 1)), 0600); err != nil {
		t.Fatal(err)
	}
	if len(checkCurrentScope(dir)) == 0 {
		t.Fatal("renamed obligation accepted")
	}
}
