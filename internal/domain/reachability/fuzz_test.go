package reachability

import "testing"

// FuzzNormalizeHost — нормализация хоста не паникует на произвольных строках
// (план §9.9); невалидные/двусмысленные литералы — ошибка ErrBadKey.
func FuzzNormalizeHost(f *testing.F) {
	f.Add("example.com")
	f.Add("192.168.1.1")
	f.Add("010.000.000.001")
	f.Add("")
	f.Add("ex\nample")
	f.Fuzz(func(t *testing.T, s string) {
		_, _, _ = NormalizeHost(s) // не паникует
	})
}

// FuzzNewEndpointKey — построение ключа не паникует (невалидный транспорт,
// хост или порт — ошибка, не паника).
func FuzzNewEndpointKey(f *testing.F) {
	f.Add("n", "p", "s", "tcp", "example.com", 443)
	f.Add("n", "p", "s", "udp", "1.2.3.4", 0)
	f.Fuzz(func(t *testing.T, netID, policyID, scopeID, transport, host string, port int) {
		_, _ = NewEndpointKey(netID, policyID, scopeID, Transport(transport), host, port)
	})
}
