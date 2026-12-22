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

// fakeFullBackend — бэкенд с StartFullBridge (P1.4.2): запись вызова.
type fakeFullBackend struct {
	fakeBackend
	fullName    string
	fullPort    int
	fullExclude []string
}

func (f *fakeFullBackend) StartFullBridge(name string, port int, exclude []string) error {
	f.fullName, f.fullPort, f.fullExclude = name, port, exclude
	return nil
}

// TestExecuteFullTunnel — tun_create с Full вызывает StartFullBridge
// (не TUNCreate), передавая имя/порт/exclude.
func TestExecuteFullTunnel(t *testing.T) {
	b := &fakeFullBackend{}
	res := Execute(b, Request{Type: OpTUNCreate, Name: "bypass-tun-full", Port: 1080, Full: true, Exclude: []string{"10.0.0.0/8"}})
	if !res.OK {
		t.Fatalf("full tun_create: %+v", res)
	}
	if b.fullName != "bypass-tun-full" || b.fullPort != 1080 || len(b.fullExclude) != 1 || b.fullExclude[0] != "10.0.0.0/8" {
		t.Errorf("StartFullBridge: %v %d %v", b.fullName, b.fullPort, b.fullExclude)
	}
	if len(b.tunCreated) != 0 {
		t.Errorf("TUNCreate не должен вызываться при full: %v", b.tunCreated)
	}
}

// TestExecuteFullTunnelNoBridge — бэкенд без StartFullBridge — отказ.
func TestExecuteFullTunnelNoBridge(t *testing.T) {
	b := &fakeBackend{}
	res := Execute(b, Request{Type: OpTUNCreate, Name: "x", Port: 1080, Full: true})
	if res.OK || res.Error == "" {
		t.Errorf("full без StartFullBridge: %+v", res)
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

type splitBackend struct {
	fakeBackend
	name string
	port int
}

func (b *splitBackend) StartSplitBridge(name string, port int) error {
	b.name, b.port = name, port
	return nil
}
func TestSplitHelper(t *testing.T) {
	b := &splitBackend{}
	req := Request{Type: OpTUNCreate, Name: "bypass-tun-12ab", Port: 1080, Split: true}
	if r := Execute(b, req); !r.OK || b.name != req.Name || b.port != req.Port {
		t.Fatal(r)
	}
	req.Full = true
	if Execute(b, req).OK {
		t.Fatal("ambiguous request accepted")
	}
	req.Full = false
	req.Exclude = []string{"0.0.0.0/0"}
	if Execute(b, req).OK {
		t.Fatal("global exclusion accepted")
	}
}
