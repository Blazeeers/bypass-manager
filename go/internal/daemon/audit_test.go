package daemon

import (
	"context"
	"encoding/json"
	"github.com/Blazeeers/bypass-manager/go/internal/kernel/jobs"
	"github.com/Blazeeers/bypass-manager/go/internal/protocol"
	"testing"
)

type packet struct{ data []byte }

func (p *packet) Recv(int) ([]byte, error) { d := p.data; p.data = nil; return d, nil }
func (p *packet) Send([]byte) error        { return nil }
func (p *packet) Close() error             { return nil }
func TestCoalescedCommands(t *testing.T) {
	s := new(Server)
	r := protocol.NewMessageReader()
	p := &packet{[]byte("one\ntwo\n")}
	for _, want := range []string{"one", "two"} {
		if v, ok := s.nextMessage(p, r); !ok || string(v) != want {
			t.Fatal("lost", want)
		}
	}
}
func TestRequiredItems(t *testing.T) {
	if typeCheck([]any{false}, ParamSpec{Type: "array", Items: "string"}) {
		t.Fatal("accepted boolean")
	}
}
func TestListJobsFilter(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	stop := make(chan struct{})
	defer close(stop)
	for range 2 {
		if _, err := s.jobsQueue.Submit("test", func(context.Context, *jobs.Job) error { <-stop; return nil }); err != nil {
			t.Fatal(err)
		}
	}
	out, e := s.handleJobsList(map[string]any{"limit": json.Number("1")})
	if e != nil || out["count"] != 1 || len(out["jobs"].([]any)) != 1 {
		t.Fatalf("%v %v", out, e)
	}
	out, e = s.handleJobsList(map[string]any{"state": "failed"})
	if e != nil || out["count"] != 0 {
		t.Fatalf("%v %v", out, e)
	}
}
