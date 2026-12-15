package platform

import (
	"errors"
	"testing"
)

var (
	sessionInit = Initiator{Owner: OwnerSession, Name: "tray"}
	serviceInit = Initiator{Owner: OwnerService, Name: "helper"}
)

// RunContractSuite — общий набор контрактных тестов порта (H01, шаг 3):
// прогоняется на имитаторе; на настоящей реализации — после приёмки на ОС.
func RunContractSuite(t *testing.T, newPort func() Port, resource string, priv Privilege) {
	t.Helper()
	p := newPort()
	if p.Resource() != resource {
		t.Fatalf("ресурс = %s", p.Resource())
	}
	// Чтение: начальное состояние.
	st, err := p.Read()
	if err != nil || !st.Enabled {
		t.Fatalf("Read = %+v, %v", st, err)
	}
	// Применение непривилегированное — сессией разрешено.
	if priv == PrivilegeNone {
		res, err := p.Apply(State{Enabled: false, OwnerTag: "x"}, sessionInit)
		if err != nil || !res.OK {
			t.Fatalf("Apply (session): %+v, %v", res, err)
		}
		if res.Previous.Enabled != true {
			t.Errorf("Previous не сохранён: %+v", res.Previous)
		}
		// Наблюдение отражает применение.
		v, _ := p.Verify()
		if v.Enabled {
			t.Errorf("Verify после Apply: %+v", v)
		}
		// Отмена и восстановление.
		if res2, err := p.Cancel(sessionInit); err != nil || !res2.OK {
			t.Fatalf("Cancel: %+v, %v", res2, err)
		}
		if res3, err := p.Restore(State{Enabled: true}, sessionInit); err != nil || !res3.OK {
			t.Fatalf("Restore: %+v, %v", res3, err)
		}
		v, _ = p.Verify()
		if !v.Enabled {
			t.Errorf("Verify после Restore: %+v", v)
		}
	} else {
		// Привилегированное: сессия — типизированный отказ; служба — можно.
		res, err := p.Apply(State{Enabled: false}, sessionInit)
		if err != nil {
			t.Fatalf("Apply (session, elevated): %v", err)
		}
		if !res.Denied {
			t.Errorf("сессия на привилегированном порту: %+v", res)
		}
		res, err = p.Apply(State{Enabled: false}, serviceInit)
		if err != nil || !res.OK {
			t.Errorf("служба на привилегированном порту: %+v, %v", res, err)
		}
	}
}

func TestContractSimSessionPort(t *testing.T) {
	RunContractSuite(t, func() Port {
		return NewSimPort(ResourceSystemProxy, PrivilegeNone, State{Enabled: true, OwnerTag: "bypass-tray"}, false)
	}, ResourceSystemProxy, PrivilegeNone)
}

func TestContractSimElevatedPort(t *testing.T) {
	RunContractSuite(t, func() Port {
		return NewSimPort(ResourceTUN, PrivilegeElevated, State{Enabled: true}, false)
	}, ResourceTUN, PrivilegeElevated)
}

func TestContractSimForeignPort(t *testing.T) {
	// Чужой ресурс: мутации отказывают типизированно, чтение работает.
	p := NewSimPort(ResourceSystemProxy, PrivilegeNone, State{Enabled: true, OwnerTag: "other-app"}, true)
	res, err := p.Apply(State{Enabled: false}, sessionInit)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Foreign {
		t.Errorf("чужой ресурс: %+v", res)
	}
	if _, err := p.Cancel(sessionInit); err != nil {
		t.Fatal(err)
	}
	st, err := p.Read()
	if err != nil || st.OwnerTag != "other-app" {
		t.Errorf("чужой ресурс не тронут: %+v, %v", st, err)
	}
}

func TestInitiatorAndParams(t *testing.T) {
	if err := (Initiator{Owner: OwnerSession}).CanPerform(PrivilegeNone); err != nil {
		t.Errorf("непривилегированное: %v", err)
	}
	if err := (Initiator{Owner: OwnerSession}).CanPerform(PrivilegeElevated); !errors.Is(err, ErrPermissionDenied) {
		t.Errorf("сессия на повышенном: %v", err)
	}
	if err := (Initiator{Owner: OwnerService}).CanPerform(PrivilegeElevated); err != nil {
		t.Errorf("служба на повышенном: %v", err)
	}
	allowed := map[string]bool{"proxy_host": true}
	if err := CheckParams(allowed, "shell", "rm -rf /"); err == nil {
		t.Error("недоверенный параметр должен отвергаться")
	}
	if err := CheckParams(allowed, "proxy_host", "127.0.0.1:10818"); err != nil {
		t.Errorf("доверенный параметр: %v", err)
	}
}

func TestTableCompleteness(t *testing.T) {
	// Таблица H01: каждый ресурс имеет владельца, права, наблюдение, восстановление.
	seen := map[string]bool{}
	for _, spec := range Table {
		if seen[spec.Resource] {
			t.Errorf("повтор ресурса %s", spec.Resource)
		}
		seen[spec.Resource] = true
		if spec.Owner == "" || spec.Observe == "" || spec.Recover == "" {
			t.Errorf("неполная строка %s", spec.Resource)
		}
	}
	if len(Table) != 5 {
		t.Errorf("строк = %d, хотим 5", len(Table))
	}
}