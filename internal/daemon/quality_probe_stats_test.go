package daemon

import "testing"

func TestQualityProbeStatsCounters(t *testing.T) {
	var q qualityProbeStats
	q.request()
	q.request()
	q.run()
	q.skip("cooldown")
	q.skip("cooldown")
	q.skip("no_dial")
	q.attempt()
	q.tcpResult(false, 4096)
	q.attempt()
	q.tcpResult(true, 512)
	q.udpResult(false, 1024, 4)
	s := q.snapshot()
	if s.QualityRequests != 2 || s.QualityRuns != 1 || s.Attempts != 2 || s.OK != 2 || s.Failed != 1 {
		t.Fatalf("счётчики: %+v", s)
	}
	if s.Skipped != 3 || s.SkipReasons["cooldown"] != 2 || s.SkipReasons["no_dial"] != 1 {
		t.Fatalf("пропуски: %+v", s.SkipReasons)
	}
	if s.TCPBytes != 4608 || s.UDPBytes != 1024 || s.UDPPackets != 4 {
		t.Fatalf("объём проб: tcp=%d udp=%d packets=%d", s.TCPBytes, s.UDPBytes, s.UDPPackets)
	}
	// Снимок не разделяет карту причин с оригиналом.
	s.SkipReasons["cooldown"] = 99
	if q.snapshot().SkipReasons["cooldown"] != 2 {
		t.Fatal("снимок делит карту причин с оригиналом")
	}
}
