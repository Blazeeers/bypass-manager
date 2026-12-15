package daemon

import (
	"testing"

	"github.com/Blazeeers/bypass-manager/internal/protocol"
)

// TestExecutionMapGap фиксирует состояние карты исполнения (Q4-R01,
// обновлено в Q4-R03 и Q4-H04/H05): checks.run и управление сеансом
// (connection.start/stop/restart) подключены к исполнителям; методы
// обновления (core.*_update) всё ещё не имеют исполнителя
// (FEATURE_UNAVAILABLE — фаза U). Очередь пуста, пока работа не принята:
// чтение и отмена используют ту же очередь.
func TestExecutionMapGap(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	// Методы без исполнителя (фаза обновления не подключена).
	workCreators := []string{"core.prepare_update", "core.commit_update"}
	for _, name := range workCreators {
		if _, ok := GetMethod(name); !ok {
			t.Fatalf("%s отсутствует в реестре контракта", name)
		}
		if _, e := s.dispatch(name, map[string]any{}); e == nil || e.Kind != protocol.KindFeatureUnavailable {
			t.Errorf("%s: ожидался FEATURE_UNAVAILABLE, получено %v", name, e)
		}
	}

	// checks.run и управление сеансом подключены: без параметров —
	// INVALID_PARAMS, а не FEATURE_UNAVAILABLE.
	if _, e := s.dispatch("checks.run", map[string]any{}); e == nil || e.Kind != protocol.KindInvalidParams {
		t.Errorf("checks.run без параметров: %v", e)
	}
	if _, e := s.dispatch("connection.start", map[string]any{}); e == nil || e.Kind != protocol.KindInvalidParams {
		t.Errorf("connection.start без параметров: %v", e)
	}

	// Ни одно задание не было принято: очередь пуста.
	if n := s.jobsQueue.Len(); n != 0 {
		t.Errorf("очередь заданий содержит %d записей после вызова методов создания работы", n)
	}

	// Чтение очереди подтверждает: список пуст, отмена нечего отменять.
	out, e := s.dispatch("jobs.list", map[string]any{})
	if e != nil {
		t.Fatal(e)
	}
	if n, _ := out["count"].(int); n != 0 {
		t.Errorf("jobs.list: count=%v, ожидался 0", out["count"])
	}
}
