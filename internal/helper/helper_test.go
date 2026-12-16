package helper

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

type fakeBackend struct {
	tunCreated []string
	tunRemoved []string
	svcCmds    []string
	fail       bool
}

func (f *fakeBackend) TUNCreate(name string) error {
	if f.fail {
		return errors.New("отказ TUN")
	}
	f.tunCreated = append(f.tunCreated, name)
	return nil
}
func (f *fakeBackend) TUNRemove(name string) error {
	if f.fail {
		return errors.New("отказ TUN")
	}
	f.tunRemoved = append(f.tunRemoved, name)
	return nil
}
func (f *fakeBackend) ServiceControl(name, cmd string) error {
	if f.fail {
		return errors.New("отказ службы")
	}
	f.svcCmds = append(f.svcCmds, cmd)
	return nil
}

func TestExecuteFixedOperations(t *testing.T) {
	b := &fakeBackend{}
	if res := Execute(b, Request{Type: OpTUNCreate, Name: "bypass-tun"}); !res.OK {
		t.Errorf("tun_create: %+v", res)
	}
	if res := Execute(b, Request{Type: OpTUNRemove, Name: "bypass-tun"}); !res.OK {
		t.Errorf("tun_remove: %+v", res)
	}
	if res := Execute(b, Request{Type: OpServiceStart, Name: "svc"}); !res.OK {
		t.Errorf("service_start: %+v", res)
	}
	if res := Execute(b, Request{Type: OpServiceStop, Name: "svc"}); !res.OK {
		t.Errorf("service_stop: %+v", res)
	}
	if len(b.tunCreated) != 1 || len(b.tunRemoved) != 1 || len(b.svcCmds) != 2 {
		t.Errorf("вызовы бэкенда: created=%v removed=%v svc=%v", b.tunCreated, b.tunRemoved, b.svcCmds)
	}
}

func TestExecuteRejectsUnknownAndForeign(t *testing.T) {
	b := &fakeBackend{}
	// Неизвестная/произвольная команда — отказ (без выполнения).
	res := Execute(b, Request{Type: "rm -rf /", Name: "x"})
	if res.OK || res.Error == "" {
		t.Errorf("произвольная команда должна отклоняться: %+v", res)
	}
	if len(b.tunCreated)+len(b.tunRemoved)+len(b.svcCmds) != 0 {
		t.Error("бэкенд тронут при отклонении")
	}
	// Отказ бэкенда — результат с ошибкой (без ложного успеха).
	b.fail = true
	res = Execute(b, Request{Type: OpTUNCreate, Name: "x"})
	if res.OK || res.Error == "" {
		t.Errorf("отказ бэкенда: %+v", res)
	}
}

func TestServeProtocol(t *testing.T) {
	b := &fakeBackend{}
	in := strings.NewReader(`{"type":"tun_create","name":"bypass-tun"}` + "\n" +
		`{"type":"service_stop","name":"svc"}` + "\n" +
		"битый-кадр\n")
	var out bytes.Buffer
	n, err := Serve(b, in, &out)
	if err != nil {
		t.Fatal(err)
	}
	if n != 3 {
		t.Errorf("обработано кадров = %d, хотим 3", n)
	}
	dec := json.NewDecoder(&out)
	var r1, r2, r3 Result
	if err := dec.Decode(&r1); err != nil {
		t.Fatal(err)
	}
	if err := dec.Decode(&r2); err != nil {
		t.Fatal(err)
	}
	if err := dec.Decode(&r3); err != nil {
		t.Fatal(err)
	}
	if !r1.OK || r1.Type != OpTUNCreate || r1.V != ProtocolVersion {
		t.Errorf("r1 = %+v", r1)
	}
	if !r2.OK || r2.Type != OpServiceStop {
		t.Errorf("r2 = %+v", r2)
	}
	if r3.OK || r3.Error == "" {
		t.Errorf("битый кадр: %+v", r3)
	}
	if len(b.tunCreated) != 1 || len(b.svcCmds) != 1 {
		t.Errorf("бэкенд: created=%v svc=%v", b.tunCreated, b.svcCmds)
	}
}
