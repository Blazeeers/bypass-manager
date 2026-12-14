package links

import (
	"encoding/json"
	"reflect"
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
