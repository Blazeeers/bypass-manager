package daemon

import (
	"testing"

	"github.com/Blazeeers/bypass-manager/internal/protocol"
)

// TestExecutionMapGap демонстрирует разрыв на исходной версии (Q4-R01):
// очередь internal/kernel/jobs и механизм worker (internal/worker,
// internal/supervisor) существуют, но ни один публичный метод не отправляет
// работу в них. Методы, способные создать работу (checks.run,
// connection.start/stop/restart), возвращают FEATURE_UNAVAILABLE, очередь
// остаётся пустой, а worker под надзором выполняет только рукопожатие
// Ready — задания через него не проходят.
func TestExecutionMapGap(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	// Методы, через которые клиент мог бы создать работу.
	workCreators := []string{"checks.run", "connection.start", "connection.stop", "connection.restart"}
	for _, name := range workCreators {
		if _, ok := GetMethod(name); !ok {
			t.Fatalf("%s отсутствует в реестре контракта", name)
		}
		if _, e := s.dispatch(name, map[string]any{}); e == nil || e.Kind != protocol.KindFeatureUnavailable {
			t.Errorf("%s: ожидался FEATURE_UNAVAILABLE, получено %v", name, e)
		}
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