package routing

import (
	"reflect"
	"testing"
)

func TestEffectivePriority(t *testing.T) {
	l := Layers{
		User:       map[string]Path{"a.com": PathDirect},
		Audit:      []Override{{Domain: "a.com", Path: PathProxy}, {Domain: "b.com", Path: PathProxy}},
		Escalation: []Override{{Domain: "b.com", Path: PathDirect}},
		ZapretOff:  []Override{{Domain: "c.com", Path: PathDirect}},
	}
	eff := l.Effective()
	want := map[string]Path{"a.com": PathDirect, "b.com": PathDirect, "c.com": PathDirect}
	if !reflect.DeepEqual(eff, want) {
		t.Errorf("Effective = %v, хотим %v", eff, want)
	}
}

func TestEnableServiceProxyIdempotent(t *testing.T) {
	l := Layers{}
	once := EnableServiceProxy(l, "youtube", SourceZapretOff, []string{"youtube.com", "youtu.be"}, 100)
	twice := EnableServiceProxy(once, "youtube", SourceZapretOff, []string{"youtube.com", "youtu.be"}, 100)
	if !reflect.DeepEqual(once.ZapretOff, twice.ZapretOff) {
		t.Errorf("не идемпотентно: %v vs %v", once.ZapretOff, twice.ZapretOff)
	}
	if len(once.ZapretOff) != 2 {
		t.Errorf("записей = %d, хотим 2", len(once.ZapretOff))
	}
	// Вход не мутирован.
	if l.ZapretOff != nil {
		t.Errorf("вход мутирован: %v", l.ZapretOff)
	}
	// User-слой: карта копируется.
	u := EnableServiceProxy(Layers{}, "youtube", SourceUser, []string{"x.com"}, 1)
	if u.User["x.com"] != PathProxy {
		t.Errorf("user-запись: %v", u.User)
	}
}

func TestRemoveBySource(t *testing.T) {
	l := Layers{
		User:       map[string]Path{"a.com": PathProxy},
		Audit:      []Override{{Domain: "b.com", Path: PathProxy, Source: SourceAudit}},
		Escalation: []Override{{Domain: "c.com", Path: PathDirect, Source: SourceEscalation}},
		ZapretOff:  []Override{{Domain: "d.com", Path: PathDirect, Source: SourceZapretOff}},
	}
	l = RemoveBySource(l, SourceZapretOff)
	if len(l.ZapretOff) != 0 {
		t.Errorf("ZapretOff не очищен: %v", l.ZapretOff)
	}
	if len(l.Audit) != 1 || len(l.Escalation) != 1 || l.User["a.com"] != PathProxy {
		t.Errorf("чужие слои тронуты: %+v", l)
	}
	l = RemoveBySource(l, SourceUser)
	if l.User != nil {
		t.Errorf("user-слой не очищен: %v", l.User)
	}
}
