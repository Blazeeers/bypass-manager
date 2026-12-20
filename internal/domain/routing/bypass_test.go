package routing

import (
	"reflect"
	"testing"
)

// TestMergeBypass — слияние bypass-листа: чужие записи сохраняются,
// дедупликация, «<local>» сохраняется.
func TestMergeBypass(t *testing.T) {
	cases := []struct {
		name     string
		existing []string
		ours     []string
		want     []string
	}{
		{"пустой existing", nil, []string{"<local>", "127.0.0.1"}, []string{"<local>", "127.0.0.1"}},
		{"чужие записи сохраняются", []string{"corp.example", "<local>"}, []string{"youtube.com"},
			[]string{"corp.example", "<local>", "youtube.com"}},
		{"дубликаты без учёта регистра", []string{"Example.com"}, []string{"example.com", "EXAMPLE.COM"},
			[]string{"Example.com"}},
		{"наши дубликаты схлопываются", nil, []string{"a.com", "a.com", " b.com "},
			[]string{"a.com", "b.com"}},
		{"пустые записи отбрасываются", []string{"", "  "}, []string{""}, []string{}},
		{"<local> не теряется", []string{"<local>"}, []string{"<local>", "localhost"},
			[]string{"<local>", "localhost"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := MergeBypass(tc.existing, tc.ours)
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("MergeBypass(%q, %q) = %q, хотим %q", tc.existing, tc.ours, got, tc.want)
			}
		})
	}
}

// TestBypassEntries — наш bypass-лист: локальные адреса + домены.
// Stream-домен direct → в bypass; stream-домен proxy → не передаётся в
// streamDirectDomains (вызов решает).
func TestBypassEntries(t *testing.T) {
	got := BypassEntries([]string{"direct.example"}, []string{"youtube.com"})
	want := []string{"<local>", "127.0.0.1", "localhost", "direct.example", "youtube.com"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("BypassEntries = %q, хотим %q", got, want)
	}
	// Stream-домен идёт через proxy: вызов не передаёт его в bypass.
	got = BypassEntries(nil, nil)
	want = []string{"<local>", "127.0.0.1", "localhost"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("BypassEntries(nil, nil) = %q, хотим %q", got, want)
	}
}
