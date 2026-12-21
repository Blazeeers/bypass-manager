package udpresponder

import (
	"bytes"
	"errors"
	"testing"
)

func TestProtocolRoundTrip(t *testing.T) {
	payload := []byte{1, 2, 3, 0xAA, 0x55}
	req := EncodeRequest(0x1122334455667788, 424242, payload)
	if len(req) != HeaderSize+len(payload) {
		t.Fatalf("request length = %d, want %d", len(req), HeaderSize+len(payload))
	}
	if string(req[0:4]) != Magic {
		t.Fatalf("magic = %q", req[0:4])
	}
	// Заголовок big-endian: session[4:12], seq[12:16], flags[16:18].
	want := []byte{0x11, 0x22, 0x33, 0x44, 0x55, 0x66, 0x77, 0x88, 0x00, 0x06, 0x79, 0x32, 0x00, 0x00}
	if !bytes.Equal(req[4:18], want) {
		t.Fatalf("header bytes = % x, want % x", req[4:18], want)
	}
	s, seq, pl, err := DecodeRequest(req)
	if err != nil {
		t.Fatalf("DecodeRequest: %v", err)
	}
	if s != 0x1122334455667788 || seq != 424242 || !bytes.Equal(pl, payload) {
		t.Fatalf("request round-trip = %x %d %x", s, seq, pl)
	}
	if _, _, _, err := DecodeResponse(req); !errors.Is(err, ErrNotResponse) {
		t.Fatalf("DecodeResponse(request) = %v, want ErrNotResponse", err)
	}

	resp := EncodeResponse(0x1122334455667788, 424242, payload)
	if resp[16] != 0x00 || resp[17] != byte(FlagResponse) {
		t.Fatalf("response flags = % x", resp[16:18])
	}
	s, seq, pl, err = DecodeResponse(resp)
	if err != nil {
		t.Fatalf("DecodeResponse: %v", err)
	}
	if s != 0x1122334455667788 || seq != 424242 || !bytes.Equal(pl, payload) {
		t.Fatalf("response round-trip = %x %d %x", s, seq, pl)
	}
	if _, _, _, err := DecodeRequest(resp); !errors.Is(err, ErrNotRequest) {
		t.Fatalf("DecodeRequest(response) = %v, want ErrNotRequest", err)
	}

	// Пустой payload допустим.
	emptyReq := EncodeRequest(1, 2, nil)
	if len(emptyReq) != HeaderSize {
		t.Fatalf("empty request length = %d", len(emptyReq))
	}
	if s, seq, pl, err := DecodeRequest(emptyReq); err != nil || s != 1 || seq != 2 || len(pl) != 0 {
		t.Fatalf("empty request = %x %d %x %v", s, seq, pl, err)
	}
}

func TestProtocolShortAndAlienPacket(t *testing.T) {
	for _, n := range []int{0, 1, 4, HeaderSize - 1} {
		short := make([]byte, n)
		if _, _, _, err := DecodeRequest(short); !errors.Is(err, ErrShortPacket) {
			t.Fatalf("DecodeRequest(%d bytes) = %v, want ErrShortPacket", n, err)
		}
		if _, _, _, err := DecodeResponse(short); !errors.Is(err, ErrShortPacket) {
			t.Fatalf("DecodeResponse(%d bytes) = %v, want ErrShortPacket", n, err)
		}
	}
	alien := EncodeResponse(7, 1, []byte("x"))
	alien[0] = 'X'
	if _, _, _, err := DecodeResponse(alien); !errors.Is(err, ErrBadMagic) {
		t.Fatalf("DecodeResponse(alien) = %v, want ErrBadMagic", err)
	}
	if _, _, _, err := DecodeRequest(alien); !errors.Is(err, ErrBadMagic) {
		t.Fatalf("DecodeRequest(alien) = %v, want ErrBadMagic", err)
	}
}
