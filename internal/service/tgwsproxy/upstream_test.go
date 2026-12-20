package tgwsproxy

// Контрактный тест пина upstream (P4.4): адаптер закреплён на снимке
// Flowseal/tg-ws-proxy 22e3bb1; Go-константы и рецепт сборки (UPSTREAM.json)
// должны совпадать. Расхождение — ошибка сборки/адаптера, а не «обновление».

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestUpstreamPin(t *testing.T) {
	// Пин-файл рецепта сборки рядом с лаунчером.
	pinPath := filepath.Join("..", "..", "..", "tools", "module-tgws", "UPSTREAM.json")
	raw, err := os.ReadFile(pinPath)
	if err != nil {
		t.Fatalf("UPSTREAM.json: %v", err)
	}
	var pin struct {
		Repo  string            `json:"repo"`
		SHA   string            `json:"sha"`
		Files map[string]string `json:"files"`
	}
	if err := json.Unmarshal(raw, &pin); err != nil {
		t.Fatalf("UPSTREAM.json: %v", err)
	}
	if pin.SHA != UpstreamSHA {
		t.Errorf("SHA рецепта %q != пин адаптера %q", pin.SHA, UpstreamSHA)
	}
	if len(pin.Files) != len(UpstreamFiles) {
		t.Fatalf("число файлов: рецепт %d, адаптер %d", len(pin.Files), len(UpstreamFiles))
	}
	for path, want := range UpstreamFiles {
		got, ok := pin.Files[path]
		if !ok {
			t.Errorf("рецепт: файл %q отсутствует", path)
			continue
		}
		if got != want {
			t.Errorf("рецепт: %q дайджест %q != адаптер %q", path, got, want)
		}
	}
	// SHA снимка — полный 40-символьный (не latest, не короткий).
	if len(UpstreamSHA) != 40 {
		t.Errorf("SHA = %q: требуется полный 40-символьный", UpstreamSHA)
	}
}
