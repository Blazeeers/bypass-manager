package flowproxy

import (
	"bytes"
	"testing"
)

// FuzzReadRequest — парсер SOCKS5-запроса не должен паниковать на произвольных
// байтах (план §9.9, ограничение памяти — дефолтный лимит go test -fuzz).
func FuzzReadRequest(f *testing.F) {
	f.Add([]byte{5, 1, 0, 1, 127, 0, 0, 1, 0x2B, 5})
	f.Add([]byte{5, 3, 0, 3, 4, 'g', 'a', 'm', 'e', 0x2B, 5})
	f.Add([]byte{4, 1, 0, 1})
	f.Add([]byte{5, 1, 0, 3, 0})
	f.Fuzz(func(t *testing.T, data []byte) {
		_, _ = ReadRequest(bytes.NewReader(data)) // не паникует; ошибки допустимы
	})
}

// FuzzParseUDPDatagram — парсер SOCKS UDP-заголовка не паникует.
func FuzzParseUDPDatagram(f *testing.F) {
	f.Add([]byte{0, 0, 0, 1, 127, 0, 0, 1, 0x2B, 5, 'd'})
	f.Add([]byte{0, 0, 1, 1, 127, 0, 0, 1})
	f.Add([]byte{0, 0, 0, 3, 4, 'g', 'a', 'm', 'e', 0, 0})
	f.Add([]byte{1, 0, 0, 1})
	f.Fuzz(func(t *testing.T, data []byte) {
		_, _, _, _ = parseUDPDatagram(data) // не паникует
	})
}

// FuzzReadResponse — парсер ответа SOCKS5 не паникует.
func FuzzReadResponse(f *testing.F) {
	f.Add([]byte{5, 0, 0, 1, 127, 0, 0, 1, 0x2B, 5})
	f.Add([]byte{5, 1, 0, 1})
	f.Fuzz(func(t *testing.T, data []byte) {
		_, _, _ = ReadResponse(bytes.NewReader(data))
	})
}
