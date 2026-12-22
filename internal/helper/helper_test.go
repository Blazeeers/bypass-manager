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
	if res := Execute(b, Request{Type: OpServiceStart, Name: ServiceBypassManager}); !res.OK {
		t.Errorf("service_start: %+v", res)
	}
	if res := Execute(b, Request{Type: OpServiceStop, Name: ServiceBypassManager}); !res.OK {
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
	res = Execute(b, Request{Type: OpTUNCreate, Name: "bypass-tun-x"})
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
	res := Execute(b, Request{Type: OpTUNCreate, Name: "bypass-tun-x", Port: 1080, Full: true})
	if res.OK || res.Error == "" {
		t.Errorf("full без StartFullBridge: %+v", res)
	}
}

func TestServeProtocol(t *testing.T) {
	b := &fakeBackend{}
	in := strings.NewReader(`{"type":"tun_create","name":"bypass-tun"}` + "\n" +
		`{"type":"service_stop","name":"bypass-manager"}` + "\n" +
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

// TestExecuteRejectsForeignSchema — хелпер не принимает произвольные поля,
// имена и сочетания операции: отказ до бэкенда.
func TestExecuteRejectsForeignSchema(t *testing.T) {
	b := &splitBackend{}
	cases := []struct {
		name string
		req  Request
	}{
		{"unknown type", Request{Type: "exec", Name: "bypass-tun-a"}},
		{"foreign adapter name", Request{Type: OpTUNCreate, Name: "Tailscale Tunnel"}},
		{"short adapter name", Request{Type: OpTUNCreate, Name: "x"}},
		{"split with target", Request{Type: OpTUNCreate, Name: "bypass-tun-a", Port: 1080, Split: true, Target: "192.0.2.1"}},
		{"split with routes", Request{Type: OpTUNCreate, Name: "bypass-tun-a", Port: 1080, Split: true, Routes: []string{"192.0.2.1/32"}}},
		{"split with exclude", Request{Type: OpTUNCreate, Name: "bypass-tun-a", Port: 1080, Split: true, Exclude: []string{"10.0.0.0/8"}}},
		{"split with full", Request{Type: OpTUNCreate, Name: "bypass-tun-a", Port: 1080, Split: true, Full: true}},
		{"split without port", Request{Type: OpTUNCreate, Name: "bypass-tun-a", Split: true}},
		{"full with target", Request{Type: OpTUNCreate, Name: "bypass-tun-a", Port: 1080, Full: true, Target: "192.0.2.1"}},
		{"full with routes", Request{Type: OpTUNCreate, Name: "bypass-tun-a", Port: 1080, Full: true, Routes: []string{"192.0.2.1/32"}}},
		{"full without port", Request{Type: OpTUNCreate, Name: "bypass-tun-a", Full: true}},
		{"plain with exclude", Request{Type: OpTUNCreate, Name: "bypass-tun-a", Exclude: []string{"10.0.0.0/8"}}},
		{"plain with low port", Request{Type: OpTUNCreate, Name: "bypass-tun-a", Target: "192.0.2.1", Port: 80}},
		{"remove with port", Request{Type: OpTUNRemove, Name: "bypass-tun-a", Port: 1080}},
		{"remove with split", Request{Type: OpTUNRemove, Name: "bypass-tun-a", Split: true}},
		{"remove foreign name", Request{Type: OpTUNRemove, Name: "Ethernet"}},
		{"service with split", Request{Type: OpServiceStart, Name: ServiceBypassManager, Split: true}},
		{"service with port", Request{Type: OpServiceStop, Name: ServiceBypassManager, Port: 1080}},
		{"empty service name", Request{Type: OpServiceStart, Name: ""}},
		{"service mpssvc", Request{Type: OpServiceStart, Name: "mpssvc"}},
		{"service Dnscache", Request{Type: OpServiceStop, Name: "Dnscache"}},
		{"service random", Request{Type: OpServiceStart, Name: "bypass-manager-extra"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := Execute(b, tc.req)
			if r.OK || r.Error == "" {
				t.Fatalf("request accepted: %+v -> %+v", tc.req, r)
			}
		})
	}
	if b.name != "" || b.port != 0 || len(b.tunCreated)+len(b.tunRemoved)+len(b.svcCmds) != 0 {
		t.Fatalf("backend touched: name=%q port=%d created=%v removed=%v svc=%v", b.name, b.port, b.tunCreated, b.tunRemoved, b.svcCmds)
	}
}

// TestServiceAllowlist — elevated-хелпер управляет только службой продукта
// bypass-manager; службы ОС (mpssvc, Dnscache) и прочие имена отклоняются до
// бэкенда.
func TestServiceAllowlist(t *testing.T) {
	if !AllowedService(ServiceBypassManager) || ServiceBypassManager != "bypass-manager" {
		t.Fatalf("product service allowlist = %q", ServiceBypassManager)
	}
	for _, name := range []string{"mpssvc", "Dnscache", "WinDefend", "bypass-manager ", "BYPASS-MANAGER", "svc", "bypass-manager-extra", ""} {
		b := &fakeBackend{}
		for _, op := range []string{OpServiceStart, OpServiceStop} {
			r := Execute(b, Request{Type: op, Name: name})
			if r.OK || r.Error == "" {
				t.Errorf("%s %q accepted: %+v", op, name, r)
			}
		}
		if len(b.svcCmds) != 0 {
			t.Errorf("backend called for %q: %v", name, b.svcCmds)
		}
	}
	b := &fakeBackend{}
	for _, op := range []string{OpServiceStart, OpServiceStop} {
		if r := Execute(b, Request{Type: op, Name: ServiceBypassManager}); !r.OK {
			t.Fatalf("%s allowed service rejected: %+v", op, r)
		}
	}
	if len(b.svcCmds) != 2 || b.svcCmds[0] != "start" || b.svcCmds[1] != "stop" {
		t.Fatalf("allowed service calls: %v", b.svcCmds)
	}
}

// TestServeRejectsUnknownField — кадр с произвольным полем отклоняется
// строгим разбором JSON, затем валидный кадр продолжает обслуживаться.
func TestServeRejectsUnknownField(t *testing.T) {
	b := &fakeBackend{}
	in := strings.NewReader(`{"type":"tun_create","name":"bypass-tun-a","command":"calc.exe"}` + "\n" +
		`{"type":"tun_create","name":"bypass-tun-a","extra":1}` + "\n" +
		`{"type":"tun_create","name":"bypass-tun-a"}` + "\n")
	var out bytes.Buffer
	n, err := Serve(b, in, &out)
	if err != nil || n != 3 {
		t.Fatalf("serve: n=%d err=%v", n, err)
	}
	dec := json.NewDecoder(&out)
	var r1, r2, r3 Result
	for _, r := range []*Result{&r1, &r2, &r3} {
		if err := dec.Decode(r); err != nil {
			t.Fatal(err)
		}
	}
	if r1.OK || r1.Error == "" || !strings.Contains(r1.Error, "unknown field") {
		t.Fatalf("unknown field accepted: %+v", r1)
	}
	if r2.OK || r2.Error == "" || !strings.Contains(r2.Error, "unknown field") {
		t.Fatalf("extra field accepted: %+v", r2)
	}
	if !r3.OK || len(b.tunCreated) != 1 {
		t.Fatalf("valid frame after rejects: %+v created=%v", r3, b.tunCreated)
	}
}
