// Package transfer — мастер онбординга и перенос настроек (карточка E07):
// перенос core/domain/wizard.py (чистое ядро FSM) и core/domain/transfer.py
// (чистое ядро export/import обеих сторон).
//
// Модуль чистый: без файлов и сети; время передаётся параметром now (порт
// Clock, nil — time.Now). Оркестрация (файлы, бэкап, применение, состояние
// подписки) — вызывающая сторона. Tray-сторона мастера (schema 1→2,
// results/notes) — follow-up: ядро несёт канонический FSM.
package transfer

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Steps — шаги мастера онбординга (общий словарь сторон).
var Steps = []string{
	"transfer",
	"components",
	"vpn",
	"telegram",
	"profiles",
	"strategy",
	"verify",
	"autostart",
}

// Skippable — что можно пропустить: подбор стратегии нельзя, остальное можно.
var Skippable = func() []string {
	var out []string
	for _, step := range Steps {
		if step != "strategy" {
			out = append(out, step)
		}
	}
	return out
}()

const (
	// SnoozeSeconds — отложить показ на неделю.
	SnoozeSeconds = 7 * 24 * 60 * 60
	minSnooze     = 60.0
	maxSnooze     = float64(365 * 24 * 60 * 60)
	doneStep      = "done"
)

func nowOr(now *float64) float64 {
	if now != nil {
		return *now
	}
	return float64(time.Now().UnixMilli()) / 1000
}

func containsStep(list []string, step string) bool {
	for _, item := range list {
		if item == step {
			return true
		}
	}
	return false
}

func indexOfStep(step string) int {
	for i, item := range Steps {
		if item == step {
			return i
		}
	}
	return -1
}

// Blank — чистое состояние мастера: первый шаг, ничего не пройдено.
func Blank() map[string]any {
	done := []string{}
	skipped := []string{}
	return map[string]any{
		"needed":       true,
		"step":         Steps[0],
		"done":         done,
		"skipped":      skipped,
		"done_at":      0.0,
		"snooze_until": 0.0,
	}
}

func numberAny(value any) float64 {
	switch t := value.(type) {
	case bool:
		return 0
	case float64:
		if t < 0 {
			return 0
		}
		return t
	case int:
		if t < 0 {
			return 0
		}
		return float64(t)
	case string:
		parsed, err := strconv.ParseFloat(strings.TrimSpace(t), 64)
		if err != nil || parsed < 0 {
			return 0
		}
		return parsed
	}
	return 0
}

// Normalise — привести сохранённое состояние к полному набору ключей.
// Недостающее добавляем, мусор отбрасываем, но шаг и отметку о завершении
// не сбрасываем — иначе обновление снова звало бы мастер у всех.
func Normalise(raw any) map[string]any {
	base := Blank()
	obj, ok := raw.(map[string]any)
	if !ok {
		return base
	}
	step, _ := obj["step"].(string)
	if step == doneStep || containsStep(Steps, step) {
		base["step"] = step
	}
	if needed, ok := obj["needed"].(bool); ok {
		base["needed"] = needed
	}
	if list, ok := obj["done"].([]any); ok {
		var done []string
		seen := map[string]bool{}
		for _, item := range list {
			s := strOf(item)
			if containsStep(Steps, s) && !seen[s] {
				seen[s] = true
				done = append(done, s)
			}
		}
		if done == nil {
			done = []string{}
		}
		base["done"] = done
	}
	if list, ok := obj["skipped"].([]any); ok {
		var skipped []string
		seen := map[string]bool{}
		for _, item := range list {
			s := strOf(item)
			if containsStep(Skippable, s) && !seen[s] {
				seen[s] = true
				skipped = append(skipped, s)
			}
		}
		if skipped == nil {
			skipped = []string{}
		}
		base["skipped"] = skipped
	}
	base["done_at"] = numberAny(obj["done_at"])
	base["snooze_until"] = numberAny(obj["snooze_until"])
	return base
}

func strOf(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

func wizardData(state map[string]any) (map[string]any, error) {
	if state == nil {
		return nil, fmt.Errorf("состояние должно быть объектом")
	}
	data := Normalise(state["wizard"])
	state["wizard"] = data
	return data, nil
}

func copyData(data map[string]any) map[string]any {
	out := make(map[string]any, len(data))
	for key, value := range data {
		switch t := value.(type) {
		case []string:
			list := make([]string, len(t))
			copy(list, t)
			out[key] = list
		default:
			out[key] = value
		}
	}
	return out
}

func report(data map[string]any) map[string]any {
	current, _ := data["step"].(string)
	index := indexOfStep(current)
	if index < 0 {
		index = len(Steps)
	}
	done, _ := data["done"].([]string)
	skipped, _ := data["skipped"].([]string)
	doneList := make([]string, len(done))
	copy(doneList, done)
	skippedList := make([]string, len(skipped))
	copy(skippedList, skipped)
	stepsList := make([]string, len(Steps))
	copy(stepsList, Steps)
	return map[string]any{
		"ok":           true,
		"wizard":       copyData(data),
		"step":         current,
		"index":        index,
		"total":        len(Steps),
		"steps":        stepsList,
		"done":         doneList,
		"skipped":      skippedList,
		"done_at":      data["done_at"],
		"snooze_until": data["snooze_until"],
		"needed":       data["needed"],
		"finished":     current == doneStep,
		"can_back":     index >= 0 && index > 0,
		"can_next":     index >= 0 && index < len(Steps)-1,
	}
}

// Status — текущий шаг, прогресс и доступные кнопки.
func Status(state map[string]any) (map[string]any, error) {
	data, err := wizardData(state)
	if err != nil {
		return nil, err
	}
	return report(data), nil
}

func advance(data map[string]any, now *float64) {
	current, _ := data["step"].(string)
	if indexOfStep(current) < 0 {
		return
	}
	done, _ := data["done"].([]string)
	if !containsStep(done, current) {
		data["done"] = append(done, current)
	}
	index := indexOfStep(current)
	if index+1 < len(Steps) {
		data["step"] = Steps[index+1]
	} else {
		data["step"] = doneStep
		data["needed"] = false
		data["done_at"] = nowOr(now)
	}
}

// Next — перейти к следующему шагу, отметив текущий пройденным. step, если
// передан, должен совпадать с текущим: так панель не «перескочит» шаг из-за
// устаревшего снапшота. На done повторный вызов ничего не меняет.
func Next(state map[string]any, step *string, now *float64) (map[string]any, error) {
	data, err := wizardData(state)
	if err != nil {
		return nil, err
	}
	current, _ := data["step"].(string)
	// Сначала валидация перехода, затем изменение состояния — отказ
	// (устаревший шаг) не должен сбрасывать отсрочку.
	if step != nil && *step != current {
		return nil, fmt.Errorf("сейчас шаг «%s», а не «%s»", current, *step)
	}
	data["snooze_until"] = 0.0
	if current == doneStep {
		return report(data), nil
	}
	if indexOfStep(current) < 0 {
		data["step"] = Steps[0]
		return report(data), nil
	}
	advance(data, now)
	// Успешно завершённый шаг больше не «пропущен».
	if skipped, _ := data["skipped"].([]string); containsStep(skipped, current) {
		var filtered []string
		for _, item := range skipped {
			if item != current {
				filtered = append(filtered, item)
			}
		}
		if filtered == nil {
			filtered = []string{}
		}
		data["skipped"] = filtered
	}
	return report(data), nil
}

// Back — вернуться на предыдущий шаг; с первого и с done — отказ.
func Back(state map[string]any, step *string) (map[string]any, error) {
	data, err := wizardData(state)
	if err != nil {
		return nil, err
	}
	current, _ := data["step"].(string)
	if step != nil && *step != current {
		return nil, fmt.Errorf("сейчас шаг «%s», а не «%s»", current, *step)
	}
	if current == doneStep {
		return nil, fmt.Errorf("мастер уже завершён")
	}
	index := indexOfStep(current)
	if index < 0 {
		return nil, fmt.Errorf("неизвестный шаг мастера: %q", current)
	}
	if index == 0 {
		return nil, fmt.Errorf("это первый шаг мастера")
	}
	data["snooze_until"] = 0.0
	data["step"] = Steps[index-1]
	return report(data), nil
}

// Skip — пропустить текущий шаг; подбор стратегии пропускать нельзя.
func Skip(state map[string]any, step *string, now *float64) (map[string]any, error) {
	data, err := wizardData(state)
	if err != nil {
		return nil, err
	}
	current, _ := data["step"].(string)
	name := current
	if step != nil {
		name = *step
	}
	if name != current {
		return nil, fmt.Errorf("сейчас шаг «%s», а не «%s»", current, name)
	}
	if indexOfStep(name) < 0 {
		return nil, fmt.Errorf("неизвестный шаг мастера: %q", name)
	}
	if !containsStep(Skippable, name) {
		return nil, fmt.Errorf("шаг «%s» пропустить нельзя", name)
	}
	data["snooze_until"] = 0.0
	skipped, _ := data["skipped"].([]string)
	if !containsStep(skipped, name) {
		data["skipped"] = append(skipped, name)
	}
	advance(data, now)
	if done, _ := data["done"].([]string); containsStep(done, name) {
		var filtered []string
		for _, item := range done {
			if item != name {
				filtered = append(filtered, item)
			}
		}
		if filtered == nil {
			filtered = []string{}
		}
		data["done"] = filtered
	}
	return report(data), nil
}

// Finish — закрыть мастер с любого шага и снять признак «нужен мастер».
func Finish(state map[string]any, now *float64) (map[string]any, error) {
	data, err := wizardData(state)
	if err != nil {
		return nil, err
	}
	data["step"] = doneStep
	data["needed"] = false
	data["done_at"] = nowOr(now)
	data["snooze_until"] = 0.0
	return report(data), nil
}

// Later — отложить автоматический показ мастера, не меняя шаг.
func Later(state map[string]any, seconds *float64, now *float64) (map[string]any, error) {
	data, err := wizardData(state)
	if err != nil {
		return nil, err
	}
	delay := 0.0
	if seconds != nil {
		delay = *seconds
	}
	if delay <= 0 {
		delay = float64(SnoozeSeconds)
	}
	if delay < minSnooze {
		delay = minSnooze
	}
	if delay > maxSnooze {
		delay = maxSnooze
	}
	data["snooze_until"] = nowOr(now) + delay
	return report(data), nil
}

// Reset — чистое состояние мастера для повторного прохождения.
func Reset() map[string]any { return Blank() }

// Configured — у профиля уже есть рабочая настройка: мастер не надо звать
// сам. Признаки намеренные и дешёвые: включённый профиль маршрутов или
// живой VPN-профиль в снапшоте.
func Configured(state any, settings any) bool {
	if cfg, ok := settings.(map[string]any); ok {
		if profiles, ok := cfg["profiles"].([]any); ok {
			for _, raw := range profiles {
				if profile, ok := raw.(map[string]any); ok {
					if enabled, ok := profile["enabled"].(bool); ok && enabled {
						return true
					}
				}
			}
		}
	}
	if snapshot, ok := state.(map[string]any); ok {
		if vpn, ok := snapshot["vpn"].(map[string]any); ok {
			if strings.TrimSpace(strOf(vpn["profile_name"])) != "" {
				return true
			}
			if strings.TrimSpace(strOf(vpn["state"])) == "on" {
				return true
			}
		}
	}
	return false
}

// NeedsRun — нужно ли открывать мастер автоматически на этом профиле.
func NeedsRun(settings any, state map[string]any, now *float64) bool {
	raw, _ := state["wizard"].(map[string]any)
	if raw == nil {
		return true
	}
	data := Normalise(raw)
	moment := nowOr(now)
	if numberAny(data["snooze_until"]) > moment {
		return false
	}
	step, _ := data["step"].(string)
	if step == doneStep {
		if needed, _ := data["needed"].(bool); !needed {
			// Завершённый мастер на пустом профиле снова уместен.
			if settings == nil {
				return true
			}
			if cfg, ok := settings.(map[string]any); ok && len(cfg) == 0 {
				return true
			}
			return false
		}
	}
	return !Configured(state, settings)
}
