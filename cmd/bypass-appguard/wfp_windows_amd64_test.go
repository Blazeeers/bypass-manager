package main

import (
	"syscall"
	"testing"
	"unsafe"
)

func TestWFPLayout(t *testing.T) {
	var f filter
	if unsafe.Sizeof(f) != 200 || unsafe.Offsetof(f.conditions) != 120 || unsafe.Offsetof(f.id) != 176 || unsafe.Sizeof(condition{}) != 40 || unsafe.Sizeof(blobCondition{}) != 40 {
		t.Fatal("WFP ABI")
	}
	for _, p := range []*syscall.LazyProc{getApp, openEngine, closeEngine, beginTx, commitTx, abortTx, addFilter, deleteFilter, getFilter, free} {
		if err := p.Find(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestSystemFilterEncoding(t *testing.T) {
	p, err := systemPolicy("192.0.2.1:443")
	if err != nil {
		t.Fatal(err)
	}
	b := engine{plan: p, app: new(blob)}
	for i, r := range p.rules {
		cs := b.conditions(r)
		if cs[0].key != flagsID || cs[0].match != matchFlagsNone || cs[0].v.raw != loopback {
			t.Fatal("loopback exception")
		}
		if i == 4 {
			if len(cs) != 1 || r.family != 1 {
				t.Fatal("IPv6 rule")
			}
			continue
		}
		if len(cs) != 2 || cs[1].key != []guid{appID, remoteIP, remotePort, protocol}[i] || cs[1].match != notEqual {
			t.Fatal("bad selector", i)
		}
	}
}
