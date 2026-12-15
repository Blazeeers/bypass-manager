package transfer

import (
	"strings"
	"testing"
)

func TestWizardNormalise(t *testing.T) {
	base := Normalise(nil)
	if base["step"] != Steps[0] || base["needed"] != true {
		t.Errorf("мусор → чистое состояние: %v", base)
	}
	data := Normalise(map[string]any{
		"step":    "vpn",
		"done":    []any{"transfer", "components", "мусор", "transfer"},
		"skipped": []any{"strategy", "verify"}, // strategy нельзя пропускать
	})
	if data["step"] != "vpn" {
		t.Errorf("шаг сохранён: %v", data["step"])
	}
	done, _ := data["done"].([]string)
	if len(done) != 2 || done[0] != "transfer" || done[1] != "components" {
		t.Errorf("done без мусора и дублей: %v", done)
	}
	skipped, _ := data["skipped"].([]string)
	if len(skipped) != 1 || skipped[0] != "verify" {
		t.Errorf("skipped без strategy: %v", skipped)
	}
}

func TestWizardNextBackSkip(t *testing.T) {
	state := map[string]any{}
	now := 1000.0
	rep, err := Next(state, nil, &now)
	if err != nil {
		t.Fatal(err)
	}
	if rep["step"] != Steps[1] {
		t.Errorf("next: %v", rep["step"])
	}
	done, _ := rep["done"].([]string)
	if len(done) != 1 || done[0] != Steps[0] {
		t.Errorf("done: %v", done)
	}
	// Устаревший шаг — отказ, состояние не меняется.
	stale := Steps[0]
	if _, err := Next(state, &stale, &now); err == nil {
		t.Error("устаревший шаг должен отвергаться")
	}
	if rep2, _ := Next(state, nil, &now); rep2["step"] != Steps[2] {
		t.Errorf("next после отказа: %v", rep2["step"])
	}
	// Back на первый шаг — отказ.
	if _, err := Back(state, nil); err != nil {
		t.Errorf("back со второго шага: %v", err)
	}
	// Skip стратегии нельзя.
	state["wizard"].(map[string]any)["step"] = "strategy"
	if _, err := Skip(state, nil, &now); err == nil ||
		!strings.Contains(err.Error(), "пропустить нельзя") {
		t.Errorf("skip strategy: %v", err)
	}
	// Skip обычного шага: фиксируется в skipped и двигает дальше.
	state["wizard"].(map[string]any)["step"] = "components"
	rep, err = Skip(state, nil, &now)
	if err != nil {
		t.Fatal(err)
	}
	if rep["step"] != "vpn" {
		t.Errorf("skip двигает: %v", rep["step"])
	}
	skipped, _ := rep["skipped"].([]string)
	if len(skipped) != 1 || skipped[0] != "components" {
		t.Errorf("skipped: %v", skipped)
	}
}

func TestWizardFinishAndLastStep(t *testing.T) {
	state := map[string]any{}
	now := 2000.0
	// Пройти все шаги: done_at ставится на последнем.
	for i := 0; i < len(Steps); i++ {
		rep, err := Next(state, nil, &now)
		if err != nil {
			t.Fatal(err)
		}
		if i == len(Steps)-1 {
			if rep["step"] != "done" || rep["needed"] != false || rep["done_at"] != now {
				t.Errorf("последний шаг: %v", rep)
			}
		}
	}
	// Повторный next на done — без изменений.
	rep, err := Next(state, nil, &now)
	if err != nil || rep["step"] != "done" {
		t.Errorf("next на done: %v %v", rep, err)
	}
	if _, err := Back(state, nil); err == nil {
		t.Error("back на done — отказ")
	}
}

func TestWizardLaterAndNeedsRun(t *testing.T) {
	state := map[string]any{}
	now := 5000.0
	rep, err := Later(state, nil, &now)
	if err != nil {
		t.Fatal(err)
	}
	if rep["snooze_until"] != now+float64(SnoozeSeconds) {
		t.Errorf("snooze на неделю: %v", rep["snooze_until"])
	}
	// Пока не пора — мастер не открывать.
	if NeedsRun(nil, state, &now) {
		t.Error("отложенный показ — не нужен")
	}
	later := now + float64(SnoozeSeconds) + 1
	if !NeedsRun(nil, state, &later) {
		t.Error("после отложения — нужен")
	}
	// Нет состояния вовсе — нужен.
	if !NeedsRun(nil, map[string]any{}, &now) {
		t.Error("нет wizard — нужен")
	}
	// Завершённый мастер на пустом профиле снова уместен.
	state["wizard"] = map[string]any{"step": "done", "needed": false}
	if !NeedsRun(nil, state, &now) {
		t.Error("done+needed=false+пустой профиль — нужен")
	}
	// settings непустой (есть ключ profiles) — мастер не нужен.
	if NeedsRun(map[string]any{"profiles": []any{}}, state, &now) {
		t.Error("непустые настройки — не нужен")
	}
}

func TestWizardConfigured(t *testing.T) {
	if !Configured(nil, map[string]any{"profiles": []any{map[string]any{"enabled": true}}}) {
		t.Error("включённый профиль — настроено")
	}
	if !Configured(map[string]any{"vpn": map[string]any{"state": "on"}}, nil) {
		t.Error("живой VPN — настроено")
	}
	if Configured(nil, map[string]any{"profiles": []any{map[string]any{"enabled": false}}}) {
		t.Error("выключенный профиль — не настроено")
	}
}
