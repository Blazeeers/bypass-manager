package main

import (
	"context"
	"net/netip"
	"testing"
)

func TestResolveUDPTarget(t *testing.T) {
	ctx := context.Background()
	if got, err := resolveUDPTarget(ctx, "192.0.2.7:5353"); err != nil || got != netip.MustParseAddrPort("192.0.2.7:5353") {
		t.Fatalf("numeric target: got %v err %v", got, err)
	}
	got, err := resolveUDPTarget(ctx, "localhost:5353")
	if err != nil {
		t.Fatalf("hostname target: %v", err)
	}
	if !got.Addr().IsLoopback() || !got.IsValid() || got.Port() != 5353 {
		t.Fatalf("hostname target resolved to %v", got)
	}
	if _, err := resolveUDPTarget(ctx, "localhost:notaport"); err == nil {
		t.Fatalf("bad port must fail")
	}
	if _, err := resolveUDPTarget(ctx, "no-port"); err == nil {
		t.Fatalf("missing port must fail")
	}
}
