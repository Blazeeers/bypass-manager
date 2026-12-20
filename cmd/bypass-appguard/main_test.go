package main

import (
	"errors"
	"testing"
)

type fakeEngine struct {
	saved, working pair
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
		if _, err := apply(b, "arm", "local-proxy-only"); err == nil || !b.aborted || b.saved != (pair{}) {
			t.Fatal(fail)
		}
	}
	b := new(fakeEngine)
	if _, err := apply(b, "arm", ""); err == nil {
		t.Fatal("missing confirmation")
	}
	p, e := apply(b, "arm", "local-proxy-only")
	if e != nil || p != (pair{21, 22}) {
		t.Fatal(e)
	}
	if _, err := apply(b, "release", "21-23"); err == nil {
		t.Fatal("stale handle")
	}
	b.fail = "remove"
	if _, err := apply(b, "release", p.String()); err == nil || b.saved != p {
		t.Fatal("partial release")
	}
	b.fail = ""
	if _, err := apply(b, "release", p.String()); err != nil || b.saved != (pair{}) {
		t.Fatal("release")
	}
}
