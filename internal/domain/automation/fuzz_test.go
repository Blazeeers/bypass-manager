package automation

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

// FuzzParse — строгий Parse не паникует на произвольном JSON-объекте;
// успешный разбор обязан проходить Validate, покрывать Effective все
// переключатели и переживать round-trip через ToMap/Parse.
func FuzzParse(f *testing.F) {
	f.Add(`{}`)
	f.Add(`{"preset":"manual"}`)
	f.Add(`{"version":1,"preset":"automatic","overrides":{"fallback":true,"active_checks":"configured"},"pool":{"allow":["a"],"max_ready":2},"budget":"balanced","capture":"existing"}`)
	f.Add(`{"version":2,"preset":"bogus","overrides":{"x":1},"pool":{"max_ready":-1}}`)
	f.Add(`{"overrides":{"select_node":"true"},"reset_overrides":true}`)
	f.Add(`{"version":1.5,"preset":null,"pool":[]}`)
	f.Add(`{"version":1,"pool":{"allow":["a","a"],"max_ready":9},"capture":"tun"}`)
	f.Fuzz(func(t *testing.T, raw string) {
		dec := json.NewDecoder(strings.NewReader(raw))
		dec.UseNumber()
		var data map[string]any
		if err := dec.Decode(&data); err != nil {
			return
		}
		s, err := Parse(data)
		if err != nil {
			return
		}
		if err := s.Validate(); err != nil {
			t.Fatalf("Parse принял невалидные настройки: %v", err)
		}
		eff := s.Effective()
		if len(eff) != len(AllSwitches()) {
			t.Fatalf("Effective вернул %d переключателей", len(eff))
		}
		for _, sw := range AllSwitches() {
			st, ok := eff[sw]
			if !ok || st.Reason == "" {
				t.Fatalf("нет состояния/причины для %s", sw)
			}
		}
		s2, err := Parse(s.ToMap())
		if err != nil {
			t.Fatalf("ToMap не разбирается обратно: %v", err)
		}
		if !reflect.DeepEqual(s, s2) {
			t.Fatalf("ToMap round-trip: %+v != %+v", s, s2)
		}
	})
}
