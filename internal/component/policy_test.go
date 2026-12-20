package component

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestCompileRoutes(t *testing.T) {
	for _, engine := range []string{"xray", "sing-box"} {
		n := Node{Engine: engine, Outbound: json.RawMessage(`{"tag":"original"}`), Policy: &Policy{Rules: []TrafficRule{
			{"exact", "example.net", "proxy", 2}, {"suffix", "Example.ORG.", "direct", 2}, {"ip", "192.0.2.1", "block", 3}, {"cidr", "2001:db8::/32", "proxy", 0},
		}}}
		cfg, err := n.Compile(1080)
		if err != nil {
			t.Fatal(err)
		}
		b, err := json.Marshal(cfg)
		s := string(b)
		if err != nil || !strings.Contains(s, "192.0.2.1/32") || !strings.Contains(s, "example.org") || strings.Index(s, "example.org") > strings.Index(s, "example.net") || strings.Index(s, "192.0.2.1/32") > strings.Index(s, "example.org") || strings.Contains(s, "original") {
			t.Fatal(s)
		}
		n.TUN = true
		if _, err = n.Compile(1080); err == nil {
			t.Fatal("TUN accepted")
		}
		n.TUN = false
		for _, r := range []TrafficRule{{"exact", "evil/path", "direct", 0}, {"cidr", "192.0.2.1/24", "proxy", 1}, {"bad", "x", "block", 0}, {"suffix", "example.org", "other", 1}} {
			n.Policy.Rules = []TrafficRule{r}
			if _, err = n.Compile(1080); err == nil {
				t.Fatal(r)
			}
		}
	}
}
