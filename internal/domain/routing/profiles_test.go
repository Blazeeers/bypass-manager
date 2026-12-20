package routing

import (
	"encoding/json"
	"testing"
)

func TestProfileStrictValidation(t *testing.T) {
	for _, rule := range []string{
		`{"domains":["example.org"],"path":"other"}`,
		`{"domains":["example.org"],"path":"direct","server":"hidden"}`,
		`{"game_port":10819,"path":"vpn"}`,
		`{"process":"../untrusted","path":"block"}`,
		`{"domains":["203.0.113.1/99"],"path":"vpn"}`,
		`{"service":"missing","path":"vpn"}`,
		`{"domains":["one.example"],"path":"direct","typo":1}`,
		`{"domains":["one.example"],"path":"direct"},{"domains":["one.example"],"path":"vpn"}`,
	} {
		var data map[string]any
		if err := json.Unmarshal([]byte(`{"routing_profiles":{"a":{"rules":[`+rule+`]}},"routing_active":"a"}`), &data); err != nil {
			t.Fatal(err)
		}
		if _, err := ResolveProfiles(data); err == nil {
			t.Error(rule)
		}
	}
}
