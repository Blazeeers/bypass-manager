package component

import (
	"context"
	"fmt"
	"io"
	"net"
	"testing"
	"time"
)

func serveProbeSOCKSServer(t *testing.T, reply func(net.Conn)) string {
	t.Helper()
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		greeting := make([]byte, 3)
		if _, err := io.ReadFull(conn, greeting); err != nil {
			return
		}
		if _, err := conn.Write([]byte{0x05, 0x00}); err != nil {
			return
		}
		head := make([]byte, 4)
		if _, err := io.ReadFull(conn, head); err != nil {
			return
		}
		var skip int
		switch head[3] {
		case 0x01:
			skip = 6
		case 0x03:
			n := make([]byte, 1)
			if _, err := io.ReadFull(conn, n); err != nil {
				return
			}
			skip = int(n[0]) + 2
		case 0x04:
			skip = 18
		default:
			return
		}
		if _, err := io.ReadFull(conn, make([]byte, skip)); err != nil {
			return
		}
		reply(conn)
		buf := make([]byte, 4)
		if _, err := io.ReadFull(conn, buf); err != nil || string(buf) != "ping" {
			return
		}
		_, _ = conn.Write([]byte("pong"))
	}()
	return ln.Addr().String()
}

func TestPOL133ProbeSOCKS5ReplyFramingRegression18(t *testing.T) {
	cases := []struct {
		name  string
		reply []byte
	}{
		{"ipv4", []byte{0x05, 0x00, 0x00, 0x01, 127, 0, 0, 1, 0, 80}},
		{"ipv6", []byte{0x05, 0x00, 0x00, 0x04, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 1, 0, 80}},
		{"domain", append([]byte{0x05, 0x00, 0x00, 0x03, 12}, append([]byte("proxy.local."), 0, 80)...)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			addr := serveProbeSOCKSServer(t, func(conn net.Conn) {
				_, _ = conn.Write(tc.reply)
			})
			tr := probeTransport(addr)
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			conn, err := tr.DialContext(ctx, "tcp", "target.example:80")
			if err != nil {
				t.Fatalf("dial: %v", err)
			}
			defer conn.Close()
			if _, err := conn.Write([]byte("ping")); err != nil {
				t.Fatal(err)
			}
			buf := make([]byte, 4)
			if _, err := io.ReadFull(conn, buf); err != nil || string(buf) != "pong" {
				t.Fatalf("echo=%q err=%v", buf, err)
			}
		})
	}
}

func TestPOL133ProbeSOCKS5StalledHandshakeDisconnectedRegression18(t *testing.T) {
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	serverClosed := make(chan struct{}, 1)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		greeting := make([]byte, 3)
		if _, err := io.ReadFull(conn, greeting); err != nil {
			serverClosed <- struct{}{}
			return
		}
		// Stop responding to the handshake; wait for client close.
		buf := make([]byte, 1)
		_, _ = conn.Read(buf)
		serverClosed <- struct{}{}
	}()
	tr := probeTransport(ln.Addr().String())
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := tr.DialContext(ctx, "tcp", "target.example:80"); err == nil {
		t.Fatal("stalled handshake unexpectedly succeeded")
	}
	if time.Since(start) > time.Second {
		t.Fatalf("stalled handshake exceeded deadline: %v", time.Since(start))
	}
	select {
	case <-serverClosed:
	case <-time.After(time.Second):
		t.Fatal("server did not observe client disconnect")
	}
}

func TestProbeSOCKS5ConnectEncodesIPv6ATYP04Regression23(t *testing.T) {
	cases := []struct {
		name     string
		target   string
		wantATYP byte
		wantAddr []byte
		reply    []byte
	}{
		{
			name:     "ipv6",
			target:   "[2001:db8::1]:443",
			wantATYP: 0x04,
			wantAddr: []byte{0x20, 0x01, 0x0d, 0xb8, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 1},
			reply:    []byte{0x05, 0x00, 0x00, 0x04, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0x01, 0xbb},
		},
		{
			name:     "ipv4",
			target:   "192.0.2.1:80",
			wantATYP: 0x01,
			wantAddr: []byte{192, 0, 2, 1},
			reply:    []byte{0x05, 0x00, 0x00, 0x01, 127, 0, 0, 1, 0, 80},
		},
		{
			name:     "domain",
			target:   "probe.example:443",
			wantATYP: 0x03,
			wantAddr: append([]byte{byte(len("probe.example"))}, []byte("probe.example")...),
			reply:    []byte{0x05, 0x00, 0x00, 0x01, 127, 0, 0, 1, 0, 80},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			client, server := net.Pipe()
			defer client.Close()
			defer server.Close()
			errCh := make(chan error, 1)
			go func() {
				defer server.Close()
				hello := make([]byte, 3)
				if _, err := io.ReadFull(server, hello); err != nil {
					errCh <- err
					return
				}
				_, _ = server.Write([]byte{0x05, 0x00})
				head := make([]byte, 4)
				if _, err := io.ReadFull(server, head); err != nil {
					errCh <- err
					return
				}
				if head[3] != tc.wantATYP {
					errCh <- fmt.Errorf("ATYP=%#x want %#x", head[3], tc.wantATYP)
					return
				}
				addr := make([]byte, len(tc.wantAddr))
				if _, err := io.ReadFull(server, addr); err != nil {
					errCh <- err
					return
				}
				if string(addr) != string(tc.wantAddr) {
					errCh <- fmt.Errorf("addr=%x want %x", addr, tc.wantAddr)
					return
				}
				port := make([]byte, 2)
				if _, err := io.ReadFull(server, port); err != nil {
					errCh <- err
					return
				}
				_, _ = server.Write(tc.reply)
				errCh <- nil
			}()
			if err := probeSOCKS5Connect(client, tc.target); err != nil {
				t.Fatalf("probeSOCKS5Connect: %v", err)
			}
			if err := <-errCh; err != nil {
				t.Fatal(err)
			}
		})
	}
}
