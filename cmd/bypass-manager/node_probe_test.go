package main

import (
	"context"
	"testing"

	"github.com/Blazeeers/bypass-manager/internal/component"
)

// TestNodeProberTCPClosedPort — tcp-проверка закрытого порта: ok=false,
// Error — только класс из списка (без адресов и сырых ошибок). Движок не
// запускается.
func TestNodeProberTCPClosedPort(t *testing.T) {
	node := component.Node{
		Engine:   "xray",
		Outbound: []byte(`{"protocol":"vless","settings":{"vnext":[{"address":"127.0.0.1","port":1}]}}`),
	}
	p := &nodeProber{}
	res := p.CheckNode(context.Background(), node, "tcp")
	if res.OK {
		t.Fatalf("закрытый порт прошёл проверку: %+v", res)
	}
	allowed := map[string]bool{"timeout": true, "refused": true, "unreachable": true, "dns": true}
	if !allowed[res.Error] {
		t.Fatalf("класс ошибки = %q", res.Error)
	}
}

func TestNodeProberNoEndpoint(t *testing.T) {
	node := component.Node{Engine: "xray", Outbound: []byte(`{}`)}
	p := &nodeProber{}
	res := p.CheckNode(context.Background(), node, "tcp")
	if res.OK || res.Error != "no_endpoint" {
		t.Fatalf("результат = %+v", res)
	}
}
