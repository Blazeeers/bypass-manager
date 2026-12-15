package platform

import "testing"

// RunContractSuite — общий набор контрактных тестов порта (H01, шаг 3):
// прогоняется на имитаторе и на адаптерах с инъектированными бэкендами
// (офлайн); на настоящих ОС-реализациях — после приёмки на VM.
func RunContractSuite(t *testing.T, newPort func() Port, resource string, priv Privilege) {
	t.Helper()
	p := newPort()
	if p.Resource() != resource {
		t.Fatalf("ресурс = %s", p.Resource())
	}
	st, err := p.Read()
	if err != nil || !st.Enabled {
		t.Fatalf("Read = %+v, %v", st, err)
	}
	if priv == PrivilegeNone {
		res, err := p.Apply(State{Enabled: false, OwnerTag: "x"}, Initiator{Owner: OwnerSession, Name: "test"})
		if err != nil || !res.OK {
			t.Fatalf("Apply (session): %+v, %v", res, err)
		}
		if !res.Previous.Enabled {
			t.Errorf("Previous не сохранён: %+v", res.Previous)
		}
		v, _ := p.Verify()
		if v.Enabled {
			t.Errorf("Verify после Apply: %+v", v)
		}
		if res2, err := p.Cancel(Initiator{Owner: OwnerSession, Name: "test"}); err != nil || !res2.OK {
			t.Fatalf("Cancel: %+v, %v", res2, err)
		}
		if res3, err := p.Restore(State{Enabled: true}, Initiator{Owner: OwnerSession, Name: "test"}); err != nil || !res3.OK {
			t.Fatalf("Restore: %+v, %v", res3, err)
		}
		v, _ = p.Verify()
		if !v.Enabled {
			t.Errorf("Verify после Restore: %+v", v)
		}
	} else {
		res, err := p.Apply(State{Enabled: false}, Initiator{Owner: OwnerSession, Name: "test"})
		if err != nil {
			t.Fatalf("Apply (session, elevated): %v", err)
		}
		if !res.Denied {
			t.Errorf("сессия на привилегированном порту: %+v", res)
		}
		res, err = p.Apply(State{Enabled: false}, Initiator{Owner: OwnerService, Name: "test"})
		if err != nil || !res.OK {
			t.Errorf("служба на привилегированном порту: %+v, %v", res, err)
		}
	}
}
