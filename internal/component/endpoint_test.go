package component

import "testing"

func TestEndpoint(t *testing.T) {
	tests := []struct {
		name   string
		engine string
		out    string
		host   string
		port   int
		ok     bool
	}{
		{"xray vless vnext", "xray", `{"protocol":"vless","settings":{"vnext":[{"address":"a.example.com","port":443}]}}`, "a.example.com", 443, true},
		{"xray vmess servers", "xray", `{"protocol":"vmess","settings":{"servers":[{"address":"s.example.com","port":8080}]}}`, "s.example.com", 8080, true},
		{"xray trojan servers", "xray", `{"protocol":"trojan","settings":{"servers":[{"address":"t.example.com","port":443}]}}`, "t.example.com", 443, true},
		{"sing-box server_port", "sing-box", `{"type":"vmess","server":"box.example.com","server_port":8443}`, "box.example.com", 8443, true},
		{"пустой объект", "xray", `{}`, "", 0, false},
		{"битый json", "xray", `not-json`, "", 0, false},
		{"нет address", "xray", `{"protocol":"vless","settings":{"vnext":[{"port":443}]}}`, "", 0, false},
		{"порт 0", "xray", `{"protocol":"vless","settings":{"vnext":[{"address":"a.example.com","port":0}]}}`, "", 0, false},
		{"порт вне диапазона", "xray", `{"protocol":"vless","settings":{"vnext":[{"address":"a.example.com","port":70000}]}}`, "", 0, false},
		{"порт строкой", "xray", `{"protocol":"vless","settings":{"vnext":[{"address":"a.example.com","port":"443"}]}}`, "a.example.com", 443, true},
		{"sing-box без server_port", "sing-box", `{"type":"vmess","server":"box.example.com"}`, "", 0, false},
		{"vnext пуст", "xray", `{"protocol":"vless","settings":{"vnext":[]}}`, "", 0, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			n := Node{Engine: tt.engine, Outbound: []byte(tt.out)}
			host, port, ok := n.Endpoint()
			if ok != tt.ok || host != tt.host || port != tt.port {
				t.Errorf("Endpoint = (%q, %d, %v), хотим (%q, %d, %v)", host, port, ok, tt.host, tt.port, tt.ok)
			}
		})
	}
}
