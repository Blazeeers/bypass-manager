package flowproxy

import (
	"context"
	"io"
	"net"
	"testing"
	"time"
)

func startHalfCloseUpstream(t *testing.T, reply bool) string {
	t.Helper()
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				buf := make([]byte, 256)
				for {
					if _, err := c.Read(buf); err != nil {
						break
					}
				}
				if reply {
					_, _ = c.Write([]byte("OK"))
				}
				if tc, ok := c.(*net.TCPConn); ok {
					_ = tc.SetLinger(0)
				}
			}(conn)
		}
	}()
	return ln.Addr().String()
}

func tcpRelayPair(t *testing.T, upstreamAddr string) (net.Conn, net.Conn, net.Conn) {
	t.Helper()
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	accepted := make(chan net.Conn, 1)
	go func() {
		c, err := ln.Accept()
		if err == nil {
			accepted <- c
		}
	}()
	clientPeer, err := net.DialTimeout("tcp4", ln.Addr().String(), 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	clientConn := <-accepted
	upstream, err := net.DialTimeout("tcp4", upstreamAddr, 2*time.Second)
	if err != nil {
		clientPeer.Close()
		clientConn.Close()
		t.Fatal(err)
	}
	return clientConn, clientPeer, upstream
}

func TestPOL47SecondHalfResetAfterClientCloseWriteAttributed(t *testing.T) {
	resetAddr := startHalfCloseUpstream(t, false)
	clientConn, clientPeer, upstream := tcpRelayPair(t, resetAddr)
	defer clientPeer.Close()
	defer clientConn.Close()
	defer upstream.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	stats := &LiveStats{}
	outCh := make(chan relayOutcome, 1)
	go func() {
		outCh <- relayAdvanced(ctx, clientConn, upstream, stats)
	}()
	if _, err := clientPeer.Write([]byte("request")); err != nil {
		t.Fatal(err)
	}
	_ = clientPeer.(*net.TCPConn).CloseWrite()
	select {
	case out := <-outCh:
		if out.upstreamError == nil {
			t.Fatalf("second-half upstream reset not attributed: %+v", out)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("relay stalled after closewrite reset")
	}
}

func TestPOL47SuccessfulHalfCloseResponseNotUpstreamError(t *testing.T) {
	replyAddr := startHalfCloseUpstream(t, true)
	clientConn, clientPeer, upstream := tcpRelayPair(t, replyAddr)
	defer clientPeer.Close()
	defer clientConn.Close()
	defer upstream.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	stats := &LiveStats{}
	outCh := make(chan relayOutcome, 1)
	go func() {
		outCh <- relayAdvanced(ctx, clientConn, upstream, stats)
	}()
	if _, err := clientPeer.Write([]byte("request")); err != nil {
		t.Fatal(err)
	}
	_ = clientPeer.(*net.TCPConn).CloseWrite()
	reply, err := io.ReadAll(clientPeer)
	if err != nil && len(reply) == 0 {
		t.Fatalf("response read error: %v", err)
	}
	select {
	case out := <-outCh:
		if out.upstreamError != nil {
			t.Fatalf("successful half-close response attributed as upstream error: %v", out.upstreamError)
		}
		if string(reply) != "OK" {
			t.Fatalf("response = %q, want OK", reply)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("relay stalled after successful half-close")
	}
}
