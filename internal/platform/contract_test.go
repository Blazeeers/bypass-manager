package platform

import (
	"errors"
	"testing"
)

var (
	sessionInit = Initiator{Owner: OwnerSession, Name: "tray"}
	serviceInit = Initiator{Owner: OwnerService, Name: "helper"}
)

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

// TestContractSimFailures — F3-02: отказ до действия (read), во время
// действия (apply/cancel) и при восстановлении (restore); состояние порта
// не изменяется, частичных применений нет.
func TestContractSimFailures(t *testing.T) {
	p := NewSimPort(ResourceSystemProxy, PrivilegeNone, State{Enabled: true, OwnerTag: "bypass-tray"}, false)
	// До действия: чтение недоступно.
	p.SetFailure("read", true)
	if _, err := p.Read(); err == nil {
		t.Error("отказ чтения не возвращён")
	}
	p.SetFailure("read", false)
	// Во время действия: применение отклонено, состояние прежнее.
	p.SetFailure("apply", true)
	if _, err := p.Apply(State{Enabled: false}, sessionInit); err == nil {
		t.Error("отказ применения не возвращён")
	}
	st, err := p.Read()
	if err != nil || !st.Enabled || st.OwnerTag != "bypass-tray" {
		t.Errorf("состояние изменено при отказе применения: %+v, %v", st, err)
	}
	if _, err := p.Cancel(sessionInit); err == nil {
		t.Error("отказ отмены не возвращён")
	}
	p.SetFailure("apply", false)
	// При восстановлении: отказ возвращён, состояние прежнее.
	if _, err := p.Apply(State{Enabled: false}, sessionInit); err != nil {
		t.Fatal(err)
	}
	p.SetFailure("restore", true)
	if _, err := p.Restore(State{Enabled: true, OwnerTag: "bypass-tray"}, sessionInit); err == nil {
		t.Error("отказ восстановления не возвращён")
	}
	st, _ = p.Read()
	if st.Enabled {
		t.Errorf("состояние изменено при отказе восстановления: %+v", st)
	}
	// Снятие отказа: восстановление работает.
	p.SetFailure("restore", false)
	if _, err := p.Restore(State{Enabled: true, OwnerTag: "bypass-tray"}, sessionInit); err != nil {
		t.Fatal(err)
	}
	st, _ = p.Read()
	if !st.Enabled {
		t.Errorf("восстановление не сработало после снятия отказа: %+v", st)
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
