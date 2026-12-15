package routes

import (
	"errors"
	"reflect"
	"testing"
)

// TestN09_GroupNodeSelection — регрессия N09 (§5 GO-PLAN): узлы b1, b10 и
// группы b?, b; затем b1, b10, b100 и группы b?, b??. Первая пара групп
// выбирает один и два узла соответственно; b?? выбирает только b10.
// Алгоритм — один проход (ограниченное число попыток тривиально).
func TestN09_GroupNodeSelection(t *testing.T) {
	cases := []struct {
		group string
		nodes []string
		want  []string
	}{
		{"b?", []string{"b1", "b10"}, []string{"b1"}},
		{"b", []string{"b1", "b10"}, []string{"b1", "b10"}},
		{"b?", []string{"b1", "b10", "b100"}, []string{"b1"}},
		{"b??", []string{"b1", "b10", "b100"}, []string{"b10"}},
		// Конечный набор конфликтующих имён: перекрывающиеся шаблоны.
		{"b*", []string{"b1", "b10", "b100", "c1"}, []string{"b1", "b10", "b100"}},
		{"b1?", []string{"b1", "b10", "b100"}, []string{"b10"}},
	}
	for _, tc := range cases {
		got, err := MatchGroup(tc.group, tc.nodes)
		if err != nil {
			t.Errorf("%s: %v", tc.group, err)
			continue
		}
		if len(got) == 0 && len(tc.want) == 0 {
			continue
		}
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("группа %s при %v: %v, хотим %v", tc.group, tc.nodes, got, tc.want)
		}
	}
}

// TestMatchGroup_Deterministic — повторные вызовы и любой порядок входа
// дают один отсортированный результат (детерминизм нормализации, Q4-P04).
func TestMatchGroup_Deterministic(t *testing.T) {
	nodes := []string{"b10", "b1", "b100", "a1"}
	first, err := MatchGroup("b*", nodes)
	if err != nil {
		t.Fatal(err)
	}
	for range 20 {
		// Перестановка входа (порядок map-обхода в Go произвольнен).
		shuffled := append([]string(nil), nodes...)
		for i := range shuffled {
			j := (i*7 + 3) % len(shuffled)
			shuffled[i], shuffled[j] = shuffled[j], shuffled[i]
		}
		got, err := MatchGroup("b*", shuffled)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got, first) {
			t.Fatalf("результат зависит от порядка входа: %v vs %v", got, first)
		}
	}
}

// TestMatchGroup_Errors — пустое имя и битый шаблон: явные ошибки,
// ограниченное завершение.
func TestMatchGroup_Errors(t *testing.T) {
	if _, err := MatchGroup("  ", []string{"b1"}); !errors.Is(err, ErrEmptyGroupName) {
		t.Errorf("пустое имя: %v", err)
	}
	if _, err := MatchGroup("b[", []string{"b1"}); err == nil {
		t.Error("битый шаблон должен давать ошибку")
	}
}
