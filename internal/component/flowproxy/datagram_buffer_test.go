package flowproxy

import "testing"

func TestDatagramReuse(t *testing.T) {
	var held []*[udpMaxDatagram]byte
	for range cap(idleDatagrams) + 1 {
		b := acquireDatagram()
		if b[0] != 0 || b[len(b)-1] != 0 {
			t.Fatal("stale payload")
		}
		b[0], b[len(b)-1] = 1, 2
		held = append(held, b)
	}
	for _, b := range held {
		releaseDatagram(b)
	}
	if n := testing.AllocsPerRun(100, func() { b := acquireDatagram(); releaseDatagram(b) }); n != 0 {
		t.Fatalf("steady allocations: %v", n)
	}
}
func BenchmarkDatagramReuse(b *testing.B) {
	b.ReportAllocs()
	for b.Loop() {
		buf := acquireDatagram()
		releaseDatagram(buf)
	}
}
