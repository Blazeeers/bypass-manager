package routing

import "testing"

func TestOmarchyNoEscalationDuringFullCapture(t *testing.T) {
	in := Input{Settings: Settings{TunEnabled: true}, Broken: []string{"youtube"}}
	if len(policyEscalation(in)) != 0 {
		t.Fatal("unnecessary full tunnel restart")
	}
	in.Settings.TunSplit = true
	if len(policyEscalation(in)) == 0 {
		t.Fatal("split fallback disabled")
	}
}
