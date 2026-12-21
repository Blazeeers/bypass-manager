// Package udpresponder — доверенный UDP-ответчик и активная проба к нему
// (план §3 п.4–5): заголовок с идентификатором сессии и номером пакета,
// измерение RTT по совпавшей паре, jitter EWMA |Δ| с коэффициентом 1/16,
// потери по ненайденным номерам после окна переупорядочивания, дубли и
// перестановки — отдельными счётчиками. Только stdlib.
package udpresponder

import (
	"encoding/binary"
	"errors"
)

// Формат заголовка (18 байт, big-endian):
//
//	magic "BMU1" | session uint64 | seq uint32 | flags uint16
//
// За полезной нагрузкой заголовка идёт payload (эхо запроса в ответе).
const (
	HeaderSize = 18
	Magic      = "BMU1"
	// FlagResponse выставлен в ответе; запрос его не содержит.
	FlagResponse uint16 = 1
	// MaxPayload — верхняя граница payload, которую принимает декодер.
	MaxPayload = 64 << 10
)

// Ошибки декодирования.
var (
	ErrShortPacket     = errors.New("udpresponder: packet shorter than header")
	ErrBadMagic        = errors.New("udpresponder: bad magic")
	ErrNotRequest      = errors.New("udpresponder: packet is not a request")
	ErrNotResponse     = errors.New("udpresponder: packet is not a response")
	ErrPayloadTooLarge = errors.New("udpresponder: payload too large")
)

func encodePacket(session uint64, seq uint32, flags uint16, payload []byte) []byte {
	b := make([]byte, HeaderSize+len(payload))
	copy(b[0:4], Magic)
	binary.BigEndian.PutUint64(b[4:12], session)
	binary.BigEndian.PutUint32(b[12:16], seq)
	binary.BigEndian.PutUint16(b[16:18], flags)
	copy(b[HeaderSize:], payload)
	return b
}

func decodePacket(b []byte) (session uint64, seq uint32, flags uint16, payload []byte, err error) {
	if len(b) < HeaderSize {
		return 0, 0, 0, nil, ErrShortPacket
	}
	if string(b[0:4]) != Magic {
		return 0, 0, 0, nil, ErrBadMagic
	}
	if len(b)-HeaderSize > MaxPayload {
		return 0, 0, 0, nil, ErrPayloadTooLarge
	}
	session = binary.BigEndian.Uint64(b[4:12])
	seq = binary.BigEndian.Uint32(b[12:16])
	flags = binary.BigEndian.Uint16(b[16:18])
	payload = b[HeaderSize:]
	return session, seq, flags, payload, nil
}

// EncodeRequest собирает запрос пробы: flags=0, payload копируется.
func EncodeRequest(session uint64, seq uint32, payload []byte) []byte {
	return encodePacket(session, seq, 0, payload)
}

// EncodeResponse собирает ответ ответчика: flags=FlagResponse, payload — эхо.
func EncodeResponse(session uint64, seq uint32, payload []byte) []byte {
	return encodePacket(session, seq, FlagResponse, payload)
}

// DecodeRequest разбирает запрос; ответ (с FlagResponse) — ErrNotRequest.
func DecodeRequest(b []byte) (session uint64, seq uint32, payload []byte, err error) {
	session, seq, flags, payload, err := decodePacket(b)
	if err != nil {
		return 0, 0, nil, err
	}
	if flags&FlagResponse != 0 {
		return 0, 0, nil, ErrNotRequest
	}
	return session, seq, payload, nil
}

// DecodeResponse разбирает ответ; запрос (без FlagResponse) — ErrNotResponse.
func DecodeResponse(b []byte) (session uint64, seq uint32, payload []byte, err error) {
	session, seq, flags, payload, err := decodePacket(b)
	if err != nil {
		return 0, 0, nil, err
	}
	if flags&FlagResponse == 0 {
		return 0, 0, nil, ErrNotResponse
	}
	return session, seq, payload, nil
}
