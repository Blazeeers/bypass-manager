package main

import (
	"strings"
	"testing"
)

func TestPrivateEngineInput(t *testing.T) {
	for i, s := range []string{`{"Token":"test","Upstream":"localhost:42"}`, `{}`, `{"Token":"test"}`, strings.Repeat(" ", 8193) + `{}`} {
		if _, ok := readEngineInput(strings.NewReader(s)); ok != (i == 0) {
			t.Fatal(i)
		}
	}
}
