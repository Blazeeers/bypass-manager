package links

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

// fixturesDir — путь к fixtures/legacy от каталога пакета (go/internal/domain/links).
func fixturesDir(t *testing.T) string {
	t.Helper()
	dir := "../../../../fixtures/legacy"
	if _, err := os.Stat(filepath.Join(dir, "expected")); err != nil {
		t.Skipf("fixtures не найдены: %v", err)
	}
	return dir
}

type scenario struct {
	ID     string `json:"id"`
	Format string `json:"format"`
	Input  string `json:"input"`
	Expect string `json:"expect"`
}

func loadScenarios(t *testing.T) []scenario {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(fixturesDir(t), "inputs", "links.json"))
	if err != nil {
		t.Fatal(err)
	}
	var out []scenario
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func loadExpected(t *testing.T, id string) map[string]any {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(fixturesDir(t), "expected", id+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

// toMap — JSON-круг Parsed в map (нормализация типов для сравнения).
func toMap(t *testing.T, p Parsed) map[string]any {
	t.Helper()
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

// TestParsers_MatchFixtures — сверка вывода парсеров с эталонами A05 (E02).
func TestParsers_MatchFixtures(t *testing.T) {
	protoFormats := map[string]bool{"vless": true, "vmess": true, "trojan": true, "ss": true, "socks": true}
	for _, sc := range loadScenarios(t) {
		if !protoFormats[sc.Format] {
			continue
		}
		t.Run(sc.ID, func(t *testing.T) {
			expected := loadExpected(t, sc.ID)
			got, err := ParseLink(sc.Input)
			if sc.Expect == "error" {
				if err == nil {
					t.Fatalf("ожидалась ошибка, получен результат %+v", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("неожиданная ошибка: %v", err)
			}
			wantResult, _ := expected["result"].(map[string]any)
			if wantResult == nil {
				t.Fatal("в fixture нет result")
			}
			gotMap := toMap(t, got)
			if !reflect.DeepEqual(gotMap, wantResult) {
				t.Errorf("результат не совпал с эталоном:\ngot  = %v\nwant = %v", gotMap, wantResult)
			}
		})
	}
}

// TestShareLinks_Unsupported — неподдерживаемые схемы (fixtures share-*).
func TestShareLinks_Unsupported(t *testing.T) {
	for _, sc := range loadScenarios(t) {
		if sc.Format != "share_links" {
			continue
		}
		t.Run(sc.ID, func(t *testing.T) {
			_, err := ParseShareLinks(sc.Input)
			expected := loadExpected(t, sc.ID)
			ok, _ := expected["ok"].(bool)
			if ok && err != nil {
				t.Errorf("ожидался успех, получена ошибка: %v", err)
			}
			if !ok && err == nil {
				t.Error("ожидалась ошибка (неподдерживаемая схема)")
			}
		})
	}
}

// TestLinksFromText — извлечение ссылок из текста (text-* fixtures).
func TestLinksFromText(t *testing.T) {
	for _, sc := range loadScenarios(t) {
		if sc.Format != "links_from_text" {
			continue
		}
		t.Run(sc.ID, func(t *testing.T) {
			got := LinksFromText(sc.Input)
			expected := loadExpected(t, sc.ID)
			wantResult, _ := expected["result"].([]any)
			if len(got) != len(wantResult) {
				t.Errorf("LinksFromText = %v, хотим %v", got, wantResult)
			}
			for i := range got {
				if i < len(wantResult) {
					if w, _ := wantResult[i].(string); w != got[i] {
						t.Errorf("ссылка[%d] = %q, хотим %q", i, got[i], w)
					}
				}
			}
		})
	}
}
