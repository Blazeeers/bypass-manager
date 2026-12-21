package reachability

import (
	d "github.com/Blazeeers/bypass-manager/internal/domain/reachability"
	"reflect"
	"testing"
	"time"
)

func TestReviewCache(t *testing.T) {
	c := NewCoordinator(CoordinatorOptions{MaxEntries: 256})
	for i := 1; i <= 1000; i++ {
		k, _ := d.NewEndpointKey("n", "p", "s", d.TransportTCP, "a.example", i)
		c.RecordEvent(k, d.Event{Type: d.EventFirstReply, Path: d.PathDirect, Now: time.Now()})
	}
	n := reflect.ValueOf(c.tracker).Elem().FieldByName("records").Len()
	if n > 256 {
		t.Errorf("tracker=%d reported=%d", n, c.order.Len())
	}
	if x := c.Reset(false); x != 256 {
		t.Errorf("network reset removed=%d remaining=%d", x, c.order.Len())
	}
}
