package main

import (
	"github.com/Blazeeers/bypass-manager/internal/domain/links"
	"strings"
	"testing"
)

func TestOmarchyProfileLinks(t *testing.T) {
	const out = `{"protocol":"vless","settings":{"vnext":[{"address":"server.example","port":443,"users":[{"id":"00000000-0000-4000-8000-000000000001","encryption":"none"}]}]},"streamSettings":{"network":"grpc","security":"tls","tlsSettings":{"serverName":"server.example"},"grpcSettings":{"serviceName":"svc"}}}`
	wrap := func(s string) string { return `{"outbounds":[` + s + `],"inbounds":[{"port":1234}]}` }
	p := wrap(out)
	for _, raw := range []string{p, "[" + p + "," + p + "]"} {
		got := profileLinks([]byte(raw))
		parsed := links.ParseInput(got)
		if !parsed.OK || len(parsed.Servers) != 1 || !strings.Contains(got, "serviceName=svc") || strings.Contains(got, "1234") {
			t.Fatal("expected one independent gRPC link")
		}
	}
	for _, raw := range []string{wrap(out + "," + out), strings.Replace(p, `"serverName":`, `"allowInsecure":true,"serverName":`, 1), strings.Replace(p, `"network":`, `"sockopt":{"dialerProxy":"other"},"network":`, 1), `{"outbounds":[]}`} {
		if profileLinks([]byte(raw)) != "" {
			t.Fatal("accepted unsupported profile")
		}
	}
}

func TestOmarchyCompactProfile(t *testing.T) {
	raw := `{"outbounds":[{"protocol":"vless","settings":{"address":"server.example","port":443,"id":"00000000-0000-4000-8000-000000000001"},"streamSettings":{"security":"tls","tlsSettings":{"serverName":"server.example"}}}]}`
	if !strings.Contains(profileLinks([]byte(raw)), "type=tcp") {
		t.Fatal("compact VLESS not recognized")
	}
	if profileLinks([]byte(strings.Replace(raw, `"address"`, `"vnext":[],"address"`, 1))) != "" {
		t.Fatal("mixed endpoint formats accepted")
	}
}
