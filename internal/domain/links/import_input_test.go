package links

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

// TestParseInput_MatchFixtures — сверка ParseInput с эталонами A05 (E03).
func TestParseInput_MatchFixtures(t *testing.T) {
	inputFormats := map[string]bool{"parse_input": true}
	for _, sc := range loadScenarios(t) {
		if !inputFormats[sc.Format] {
			continue
		}
		t.Run(sc.ID, func(t *testing.T) {
			expected := loadExpected(t, sc.ID)
			got := ParseInput(sc.Input)
			raw, err := json.Marshal(got)
			if err != nil {
				t.Fatal(err)
			}
			var gotMap map[string]any
			if err := json.Unmarshal(raw, &gotMap); err != nil {
				t.Fatal(err)
			}
			wantResult, _ := expected["result"].(map[string]any)
			if wantResult == nil {
				t.Fatal("в fixture нет result")
			}
			if !reflect.DeepEqual(gotMap, wantResult) {
				t.Errorf("ParseInput не совпал с эталоном:\ngot  = %v\nwant = %v", gotMap, wantResult)
			}
		})
	}
}

// Лимиты и построчные предупреждения (E03.2/E03.3).
func TestParseInput_LimitsAndWarnings(t *testing.T) {
	// Пустой ввод — kind=empty, не ошибка.
	r := ParseInput("")
	if r.Kind != "empty" || r.OK {
		t.Errorf("пустой ввод = %+v", r)
	}
	// Одиночная http(s)-ссылка — subscription.
	r = ParseInput("https://example.invalid/sub.txt")
	if r.Kind != "subscription" || r.Subscription == "" {
		t.Errorf("подписка = %+v", r)
	}
	// Битая строка — предупреждение, валидные ссылки сохраняются (порядок).
	good := "vless://11111111-2222-3333-4444-555555555555@example.invalid:443?security=none#a"
	r = ParseInput("мусор без схемы\n" + good)
	if len(r.Servers) != 1 {
		t.Errorf("серверов = %d, хотим 1 (битая строка — предупреждение)", len(r.Servers))
	}
	if len(r.Warnings) == 0 {
		t.Error("битая строка не дала предупреждения")
	}
	// Duplicates: одинаковые ссылки — одна.
	r = ParseInput(good + "\n" + good)
	if len(r.Links) != 1 {
		t.Errorf("дубликаты не схлопнуты: %v", r.Links)
	}
}

// DecodeSubscription — base64 и текст.
func TestDecodeSubscription(t *testing.T) {
	link := "vless://11111111-2222-3333-4444-555555555555@example.invalid:443?security=none#a"
	if got := DecodeSubscription(link); len(got) != 1 || got[0] != link {
		t.Errorf("текст: %v", got)
	}
}

const (
	p02Link1 = "vless://11111111-2222-3333-4444-555555555555@example.invalid:443?security=none#a1"
	p02Link2 = "vless://22222222-3333-4444-5555-666666666666@example.invalid:443?security=none#a2"
)

// TestParseInput_MixedData — смешанные данные: валидные ссылки, мусор,
// дубликаты; известный результат и номера проблемных строк (Q4-P02).
func TestParseInput_MixedData(t *testing.T) {
	r := ParseInput(p02Link1 + "\nмусор\n" + p02Link1 + "\n" + p02Link2)
	if r.Kind != "links" || !r.OK {
		t.Fatalf("kind/ok = %v/%v", r.Kind, r.OK)
	}
	if len(r.Links) != 2 {
		t.Errorf("ссылок = %d, хотим 2 (дубликат схлопнут): %v", len(r.Links), r.Links)
	}
	if len(r.Servers) != 2 {
		t.Errorf("серверов = %d, хотим 2", len(r.Servers))
	}
	if len(r.Warnings) != 1 || !strings.Contains(r.Warnings[0], "строка 2") {
		t.Errorf("предупреждение о мусоре с номером строки: %v", r.Warnings)
	}
	// Вывод не содержит секретов ссылок (UUID).
	for _, w := range r.Warnings {
		if strings.Contains(w, "11111111-2222-3333-4444-555555555555") {
			t.Errorf("предупреждение раскрывает ссылку: %s", w)
		}
	}
}

// TestParseInput_LineNumbers — номера проблемных строк точны
// (мусор и неподдерживаемый протокол).
func TestParseInput_LineNumbers(t *testing.T) {
	r := ParseInput("мусор1\n" + p02Link1 + "\nмусор2\nftp://example.invalid/x\n")
	joined := strings.Join(r.Warnings, "\n")
	for _, want := range []string{"строка 1", "строка 3", "строка 4", "ftp"} {
		if !strings.Contains(joined, want) {
			t.Errorf("предупреждения не содержат %q: %v", want, r.Warnings)
		}
	}
	if len(r.Servers) != 1 {
		t.Errorf("серверов = %d, хотим 1", len(r.Servers))
	}
}

// TestParseInput_Limits — превышение лимитов: число ссылок и байты
// (Q4-P02): предупреждение и обрезка, известный результат.
func TestParseInput_Limits(t *testing.T) {
	// Свыше MaxLinks: предупреждение и усечение.
	var b strings.Builder
	for i := range MaxLinks + 1 {
		if i > 0 {
			b.WriteByte('\n')
		}
		fmt.Fprintf(&b, "vless://11111111-2222-3333-4444-555555555555@example.invalid:443?security=none#srv%d", i)
	}
	r := ParseInput(b.String())
	if len(r.Links) != MaxLinks {
		t.Errorf("ссылок = %d, предел %d", len(r.Links), MaxLinks)
	}
	joined := strings.Join(r.Warnings, "\n")
	if !strings.Contains(joined, "слишком много ссылок") {
		t.Errorf("нет предупреждения о лимите: %v", r.Warnings)
	}
	// Свыше MaxInputBytes: обрезка по границе UTF-8 и предупреждение.
	long := strings.Repeat("ссылка-с-кириллицей-для-проверки-границы-utf8-", 20000) // > 512 КБ
	r = ParseInput(long)
	joined = strings.Join(r.Warnings, "\n")
	if !strings.Contains(joined, "остаток отброшен") {
		t.Errorf("нет предупреждения об обрезке: %v", r.Warnings)
	}
}

// TestParseInput_Encodings — BOM и CRLF нормализуются; JSON-вставка
// распознаётся (Q4-P02).
func TestParseInput_Encodings(t *testing.T) {
	r := ParseInput("\ufeff" + p02Link1 + "\r\n" + p02Link2 + "\r")
	if r.Kind != "links" || len(r.Links) != 2 || len(r.Servers) != 2 {
		t.Errorf("BOM/CRLF: %+v", r)
	}
	r = ParseInput(`["` + p02Link1 + `"]`)
	if r.Kind != "json" || len(r.Links) != 1 || len(r.Servers) != 1 {
		t.Errorf("json-вставка: %+v", r)
	}
	// Пустой ввод после нормализации (только BOM/пробелы).
	if r := ParseInput("\ufeff  \r\n"); r.Kind != "empty" {
		t.Errorf("пустой ввод: %+v", r)
	}
}
