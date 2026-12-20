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
