package main

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

type fakeEngine struct {
	saved, working handles
	fail           string
	aborted        bool
}

func (b *fakeEngine) begin() error { b.working = b.saved; return nil }
func (b *fakeEngine) read(i int) (uint64, error) {
	if b.fail == "foreign" {
		return 0, errors.New("conflict")
	}
	return b.working[i], nil
}
func (b *fakeEngine) add(i int) error {
	if i == 1 && b.fail == "add" {
		return errors.New("fail")
	}
	b.working[i] = uint64(21 + i)
	return nil
}
func (b *fakeEngine) remove(i int) error {
	if i == 1 && b.fail == "remove" {
		return errors.New("fail")
	}
	b.working[i] = 0
	return nil
}
func (b *fakeEngine) commit() error {
	if b.fail == "commit" {
		return errors.New("fail")
	}
	b.saved = b.working
	return nil
}
func (b *fakeEngine) abort() { b.aborted = true }
func (b *fakeEngine) close() {}
func TestAtomicPair(t *testing.T) {
	for _, fail := range []string{"foreign", "add", "commit"} {
		b := &fakeEngine{fail: fail}
		if _, err := apply(b, appPolicy(), "arm", "local-proxy-only"); err == nil || !b.aborted || b.saved != (handles{}) {
			t.Fatal(fail)
		}
	}
	b := new(fakeEngine)
	if _, err := apply(b, appPolicy(), "arm", ""); err == nil {
		t.Fatal("missing confirmation")
	}
	p, e := apply(b, appPolicy(), "arm", "local-proxy-only")
	if e != nil || p != (handles{21, 22}) {
		t.Fatal(e)
	}
	if _, err := apply(b, appPolicy(), "release", "21-23"); err == nil {
		t.Fatal("stale handle")
	}
	b.fail = "remove"
	if _, err := apply(b, appPolicy(), "release", p.format(2)); err == nil || b.saved != p {
		t.Fatal("partial release")
	}
	b.fail = ""
	if _, err := apply(b, appPolicy(), "release", p.format(2)); err != nil || b.saved != (handles{}) {
		t.Fatal("release")
	}
}

func TestSystemPolicyTransaction(t *testing.T) {
	for _, ep := range []string{"127.0.0.1:8080", "192.168.10.1:443", "[::1]:443", "some-host:443", "192.0.2.1:0"} {
		if _, e := systemPolicy(ep); e == nil {
			t.Fatal("invalid destination", ep)
		}
	}
	p, e := systemPolicy("192.0.2.1:443")
	if e != nil {
		t.Fatal(e)
	}
	want := []rule{{0, appDiffers, 0}, {0, addressDiffers, 0xc0000201}, {0, portDiffers, 443}, {0, protocolDiffers, 6}, {1, allExternal, 0}}
	if !slices.Equal(p.rules, want) {
		t.Fatal(p.rules)
	}
	b := new(fakeEngine)
	if _, e = apply(b, p, "arm", appPolicy().confirmation); e == nil {
		t.Fatal("accepted application-only consent")
	}
	b.fail = "add"
	if _, e = apply(b, p, "arm", p.confirmation); e == nil || !b.aborted || b.saved != (handles{}) {
		t.Fatal("partial transaction")
	}
	b.fail = ""
	ids, e := apply(b, p, "arm", p.confirmation)
	if e != nil || ids.format(5) != "21-22-23-24-25" {
		t.Fatal(ids, e)
	}
	if _, e = apply(b, p, "release", ids.format(2)); e == nil {
		t.Fatal("accepted incomplete handle set")
	}
	if _, e = apply(b, p, "release", ids.format(5)); e != nil {
		t.Fatal(e)
	}
}
func TestSystemPolicyGate(t *testing.T) {
	var buf strings.Builder
	args := []string{"preview", "-system-endpoint", "192.0.2.1:443", "-app", "test.exe"}
	if e := run(args, &buf); e != nil || !strings.Contains(buf.String(), "activation=false") {
		t.Fatal(e, buf.String())
	}
	args[0] = "arm"
	if e := run(append(args, "-confirm", "system-local-proxy-only"), &buf); e == nil || !strings.Contains(e.Error(), "qualification") {
		t.Fatal("unqualified activation")
	}
}
