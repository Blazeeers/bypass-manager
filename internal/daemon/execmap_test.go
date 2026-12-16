package daemon

import (
	"testing"

	"github.com/Blazeeers/bypass-manager/internal/protocol"
)

// TestExecutionMapGap фиксирует состояние карты исполнения (Q4-R01,
// обновлено в Q4-R03, Q4-H04/H05, Q4-U03/U04 и фазе H): checks.run, управление
// сеансом, транзакции обновления и реальная смена бинарников
// (updater.install/rollback → kit-адаптер) подключены. Очередь пуста, пока
// работа не принята: чтение и отмена используют ту же очередь.
func TestExecutionMapGap(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	// Фаза H: updater.install/rollback подключены к kit-адаптеру — без
	// параметров INVALID_PARAMS (метод доступен, не FEATURE_UNAVAILABLE).
	for _, name := range []string{"updater.install", "updater.rollback"} {
		if _, ok := GetMethod(name); !ok {
			t.Fatalf("%s отсутствует в реестре контракта", name)
		}
		if _, e := s.dispatch(name, map[string]any{}); e == nil || e.Kind != protocol.KindInvalidParams {
			t.Errorf("%s без параметров: %v (хотим INVALID_PARAMS)", name, e)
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
