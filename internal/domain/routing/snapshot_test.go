package routing

import "testing"

func TestPushSnapshotRollback(t *testing.T) {
	var list []Snapshot
	for i := 1; i <= 4; i++ {
		list = PushSnapshot(list, Snapshot{AtMS: int64(i), Reason: "r"}, 3)
	}
	if len(list) != 3 {
		t.Fatalf("после 4 push = %d, хотим 3", len(list))
	}
	if list[0].AtMS != 2 {
		t.Errorf("хранятся %v, хотим снимки 2..4", list)
	}
	list[2].Layers.User = map[string]Path{"x.com": PathProxy}
	layers, rest, ok := RollbackLast(list)
	if !ok || len(rest) != 2 || layers.User["x.com"] != PathProxy {
		t.Errorf("rollback = %+v, rest=%v, ok=%v", layers, rest, ok)
	}
	if rest[len(rest)-1].AtMS != 3 {
		t.Errorf("после rollback последний = %v, хотим 3", rest)
	}
	if _, _, ok := RollbackLast(nil); ok {
		t.Error("rollback пустого списка = true")
	}
}

func TestServiceDomains(t *testing.T) {
	for _, service := range []string{"youtube", "discord", "telegram"} {
		if len(ServiceDomains(service)) == 0 {
			t.Errorf("ServiceDomains(%q) пуст", service)
		}
	}
	if ServiceDomains("unknown") != nil {
		t.Error("неизвестный сервис не nil")
	}
}
