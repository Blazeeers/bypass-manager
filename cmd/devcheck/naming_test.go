package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestNamingGate — в реальном internal/kernel/routing именных условий по
// сервисам вне compat.go и объявлений DTO plan.go нет: гейт проходит.
func TestNamingGate(t *testing.T) {
	var out, errb bytes.Buffer
	code := run([]string{"naming", "-C", "../.."}, &out, &errb)
	if code != 0 {
		t.Fatalf("naming по реальному модулю: код %d, вывод %q, ошибка %q", code, out.String(), errb.String())
	}
	if !strings.Contains(out.String(), "result=pass") {
		t.Errorf("отчёт не pass: %q", out.String())
	}
	if !strings.Contains(out.String(), "совпадений: 0") {
		t.Errorf("ожидался ноль совпадений: %q", out.String())
	}
}

// TestNamingDetects — гейт ловит именные условия (идентификатор, поле,
// строковый литерал), но пропускает compat.go, _test.go и комментарии.
func TestNamingDetects(t *testing.T) {
	root := t.TempDir()
	pkg := filepath.Join(root, "internal", "kernel", "routing")
	if err := os.MkdirAll(pkg, 0o700); err != nil {
		t.Fatal(err)
	}
	write := func(name, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(pkg, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("bad.go", `package routing

// youtube в комментарии не считается
func bad() string {
	youtubeEnabled := true
	_ = youtubeEnabled
	return "discord.com"
}

type x struct {
	LastAppliedYouTube bool
}
`)
	// Адаптер и тесты не сканируются (содержимое compat.go даже не
	// разбирается как Go: файл исключён до парсинга).
	write("compat.go", "package routing\n\nfunc compat() bool { return youtube }\n")
	write("bad_test.go", "package routing\n\nfunc youtubeTest() {}\n")

	findings, err := scanNamingDir(pkg)
	if err != nil {
		t.Fatal(err)
	}
	idents := map[string]bool{}
	for _, f := range findings {
		idents[f.Ident] = true
	}
	for _, want := range []string{"youtubeEnabled", "LastAppliedYouTube", `"discord.com"`} {
		if !idents[want] {
			t.Errorf("не найдено %q в %v", want, findings)
		}
	}
	if len(findings) != 4 {
		t.Errorf("ожидалось 4 находки (объявление и использование youtubeEnabled, литерал, поле; комментарий/compat/test не в счёт), получено: %v", findings)
	}

	var out, errb bytes.Buffer
	code := run([]string{"naming", "-C", root}, &out, &errb)
	if code != 1 {
		t.Fatalf("ожидался код 1 (остаток), получен %d, вывод %q, ошибка %q", code, out.String(), errb.String())
	}
	if !strings.Contains(out.String(), "result=fail") {
		t.Errorf("отчёт не fail: %q", out.String())
	}
	for _, want := range []string{"bad.go", "youtubeEnabled", "LastAppliedYouTube", `"discord.com"`} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("в выводе нет %q: %q", want, out.String())
		}
	}
	for _, line := range strings.Split(out.String(), "\n") {
		if strings.Contains(line, "routing/compat.go") || strings.Contains(line, `routing\compat.go`) || strings.Contains(line, "bad_test.go") {
			t.Errorf("исключённый файл попал в вывод: %q", line)
		}
	}
}
