package reachability

import (
	"testing"
	"time"
)

func TestReviewHold(t *testing.T) {
	tr := NewTracker(0)
	k, _ := NewEndpointKey("n", "p", "s", TransportTCP, "a.example", 443)
	r := tr.Record(k)
	r.State = StateProxyOK
	r.HoldUntil = time.Now().Add(time.Minute)
	tr.Apply(k, Event{Type: EventFirstReply, Path: PathDirect, Now: time.Now()})
	if r.State == StateDirectOK {
		t.Errorf("single direct reply cancels hold: %v", r.HoldUntil)
	}
}
func TestReviewForbiddenDirect(t *testing.T) {
	d := Decide(time.Now(), Policy{ProxyAllowed: true, DirectAllowed: false}, Snapshot{LastConfirmed: PathDirect}, Availability{})
	if d.Route == PathDirect {
		t.Errorf("forbidden direct returned: %+v", d)
	}
}
