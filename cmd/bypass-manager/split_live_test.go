//go:build linux && components

package main

import (
	"bytes"
	"context"
	"io"
	"net"
	"os"
	"testing"
	"time"
)

// This test must never change the runner's default network namespace.
func TestSplitIsolated(t *testing.T) {
	if os.Getenv("BM_SPLIT_NS") != "1" {
		t.Skip("requires disposable namespace")
	}
	self, e := os.Stat("/proc/self/ns/net")
	if e != nil {
		t.Fatal(e)
	}
	initNS, e := os.Stat("/proc/1/ns/net")
	if e != nil || os.SameFile(self, initNS) {
		t.Fatal("host network")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	iface, e := splitInterface(ctx)
	if e != nil || iface != "testwan" {
		t.Fatal(iface, e)
	}
	ln, e := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if e != nil {
		t.Fatal(e)
	}
	defer ln.Close()
	p := &splitPlan{name: "bypass-tun-1234", iface: iface, dir: "/usr/lib/bypass-manager"}
	stop, e := openSplitTunnel(ctx, ln.Addr().(*net.TCPAddr).Port, p)
	if e != nil {
		t.Fatal(e)
	}
	defer stop()
	done := make(chan error, 1)
	go func() {
		c, e := net.DialTimeout("tcp4", "203.0.113.8:443", 5*time.Second)
		if e == nil {
			defer c.Close()
			c.SetDeadline(time.Now().Add(5 * time.Second))
			if _, e = c.Write([]byte("ping")); e == nil {
				var msg [4]byte
				_, e = io.ReadFull(c, msg[:])
				if e == nil && string(msg[:]) != "pong" {
					e = io.ErrUnexpectedEOF
				}
			}
		}
		done <- e
	}()
	ln.SetDeadline(time.Now().Add(6 * time.Second))
	c, e := ln.AcceptTCP()
	if e != nil {
		t.Fatal(e)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(5 * time.Second))
	expect := func(want []byte) {
		t.Helper()
		got := make([]byte, len(want))
		if _, e := io.ReadFull(c, got); e != nil || !bytes.Equal(got, want) {
			t.Fatalf("got %x want %x err %v", got, want, e)
		}
	}
	expect([]byte{5, 1, 0})
	c.Write([]byte{5, 0})
	expect([]byte{5, 1, 0, 1, 203, 0, 113, 8, 1, 187})
	c.Write([]byte{5, 0, 0, 1, 127, 0, 0, 1, 1, 1})
	expect([]byte("ping"))
	c.Write([]byte("pong"))
	if e := <-done; e != nil {
		t.Fatal(e)
	}
	c.Close()
	if e := stop(); e != nil {
		t.Fatal(e)
	}
	if _, e := net.InterfaceByName(p.name); e == nil {
		t.Fatal("TUN still present")
	}
}
