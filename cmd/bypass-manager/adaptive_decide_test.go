package main

import (
	"encoding/json"
	"io"
	"net"
	"net/netip"
	"strconv"
	"testing"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/component/flowproxy"
	"github.com/Blazeeers/bypass-manager/internal/daemon"
	"github.com/Blazeeers/bypass-manager/internal/domain/config"
)

// adaptiveRelayEndpoint — адрес и пароль SOCKS5-входа adaptive, которые
// installAdaptive вписал в конфиг движка.
func adaptiveRelayEndpoint(t *testing.T, engine string, cfg map[string]any) (string, string) {
	t.Helper()
	if engine == "sing-box" {
		for _, raw := range cfg["outbounds"].([]any) {
			o, _ := raw.(map[string]any)
			if o["tag"] != "adaptive" {
				continue
			}
			port, _ := o["server_port"].(int)
			return net.JoinHostPort(o["server"].(string), strconv.Itoa(port)), o["password"].(string)
		}
	} else {
		for _, o := range cfg["outbounds"].([]map[string]any) {
			if o["tag"] != "adaptive" {
				continue
			}
			server := o["settings"].(map[string]any)["servers"].([]any)[0].(map[string]any)
			port, _ := server["port"].(int)
			user := server["users"].([]any)[0].(map[string]any)
			return net.JoinHostPort(server["address"].(string), strconv.Itoa(port)), user["pass"].(string)
		}
	}
	t.Fatalf("нет outbound adaptive в конфиге %s", engine)
	return "", ""
}

// TestAdaptiveDecideRejectsWithoutRoute — installAdaptive монтирует flowproxy
// через Decide, а не Route+Fallback: CONNECT через relay к неготовой сессии
// (нулевой AdaptiveSession) получает repNotAllowed (0x02), а не общий сбой
// старого Route-колбэка.
func TestAdaptiveDecideRejectsWithoutRoute(t *testing.T) {
	for _, engine := range []string{"xray", "sing-box"} {
		t.Run(engine, func(t *testing.T) {
			n := testNode()
			n.Engine = engine
			if engine == "sing-box" {
				n.Outbound = json.RawMessage(`{"type":"direct"}`)
			}
			in := &config.Input{AdaptiveAll: true}
			value, err := engineConfig(n, "A", 10810, in)
			if err != nil {
				t.Fatal(err)
			}
			cfg := value.(map[string]any)
			a := &daemon.AdaptiveSession{Mode: "all_captured"}
			closeRelay, err := installAdaptive(cfg, engine, 10810, a, "", "")
			if err != nil {
				t.Fatal(err)
			}
			defer closeRelay()
			addr, pass := adaptiveRelayEndpoint(t, engine, cfg)
			conn, err := net.DialTimeout("tcp", addr, 2*time.Second)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
			// Приветствие: только user/pass (0x02).
			if _, err := conn.Write([]byte{0x05, 0x01, 0x02}); err != nil {
				t.Fatal(err)
			}
			sel := make([]byte, 2)
			if _, err := io.ReadFull(conn, sel); err != nil {
				t.Fatal(err)
			}
			if sel[0] != 0x05 || sel[1] != 0x02 {
				t.Fatalf("greeting: %v", sel)
			}
			auth := []byte{0x01, byte(len("adaptive"))}
			auth = append(auth, "adaptive"...)
			auth = append(auth, byte(len(pass)))
			auth = append(auth, pass...)
			if _, err := conn.Write(auth); err != nil {
				t.Fatal(err)
			}
			ar := make([]byte, 2)
			if _, err := io.ReadFull(conn, ar); err != nil {
				t.Fatal(err)
			}
			if ar[0] != 0x01 || ar[1] != 0x00 {
				t.Fatalf("auth: %v", ar)
			}
			// CONNECT (0x01) на основной вход движка.
			req := flowproxy.WriteRequestBytes(0x01, netip.MustParseAddrPort("127.0.0.1:10810"))
			if _, err := conn.Write(req); err != nil {
				t.Fatal(err)
			}
			rep, _, err := flowproxy.ReadResponse(conn)
			if err != nil {
				t.Fatal(err)
			}
			if rep != 0x02 {
				t.Fatalf("rep=%d, хотим 0x02 (not_allowed: Decide отклонил)", rep)
			}
		})
	}
}

// TestAdaptiveInstallWiresFlows — installAdaptive выставляет Flows() для
// connections.list и принимает ObserveClose из OnEvent (у пустой сессии
// passive выключен, наблюдение игнорируется и не паникует).
func TestAdaptiveInstallWiresFlows(t *testing.T) {
	n := testNode()
	in := &config.Input{AdaptiveAll: true}
	value, err := engineConfig(n, "A", 10810, in)
	if err != nil {
		t.Fatal(err)
	}
	cfg := value.(map[string]any)
	a := &daemon.AdaptiveSession{Mode: "all_captured"}
	closeRelay, err := installAdaptive(cfg, "xray", 10810, a, "", "")
	if err != nil {
		t.Fatal(err)
	}
	defer closeRelay()
	if a.Flows == nil {
		t.Fatal("installAdaptive не выставил AdaptiveSession.Flows")
	}
	if flows := a.Flows(); flows == nil || len(flows) != 0 {
		t.Fatalf("Flows() = %#v, хотим пустой непустой срез", flows)
	}
	a.ObserveClose(0, "example.com:443", "direct", false, 10, 20)
}
