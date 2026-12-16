package model

import (
	"strings"
	"testing"
)

const vlessLink = "vless://11111111-2222-3333-4444-555555555555@example.invalid:443?security=none#min"

// Идентичность: детерминированный отпечаток, не содержит секрет/ссылку.
func TestServer_Identity(t *testing.T) {
	s1, err := NewServer(vlessLink)
	if err != nil {
		t.Fatal(err)
	}
	s2, _ := NewServer(vlessLink)
	if s1.ID != s2.ID {
		t.Errorf("идентичность недетерминирована: %s != %s", s1.ID, s2.ID)
	}
	// Другая ссылка — иная идентичность.
	other, _ := NewServer("vless://11111111-2222-3333-4444-555555555555@other.invalid:443?security=none#min")
	if s1.ID == other.ID {
		t.Error("разные серверы имеют одинаковую идентичность")
	}
	// ID — отпечаток, не содержит хост/ссылку/секрет.
	if strings.Contains(string(s1.ID), "example.invalid") || strings.Contains(string(s1.ID), "vless://") {
		t.Errorf("ID содержит данные ссылки: %s", s1.ID)
	}
	if len(s1.ID) != 16 {
		t.Errorf("длина ID = %d, хотим 16", len(s1.ID))
	}
}

func TestServer_VersionAndProtocol(t *testing.T) {
	s, err := NewServer(vlessLink)
	if err != nil {
		t.Fatal(err)
	}
	if s.Version != ModelVersion {
		t.Errorf("версия = %d, хотим %d", s.Version, ModelVersion)
	}
	if s.Protocol != ProtocolVLESS {
		t.Errorf("протокол = %s", s.Protocol)
	}
	if s.Host != "example.invalid" || s.Port != 443 || s.Name != "min" {
		t.Errorf("сервер = %+v", s)
	}
}

func TestServer_Protocols(t *testing.T) {
	cases := map[string]Protocol{
		"vless://11111111-2222-3333-4444-555555555555@h.invalid:443?security=none#n": ProtocolVLESS,
		"vmess://eyJhZGQiOiJoLmludmFsaWQiLCAicG9ydCI6IDQ0MywgImlkIjogInV1aWQifQ==":   ProtocolVMess,
		"trojan://pass@h.invalid:443?security=tls#n":                                 ProtocolTrojan,
		"ss://chacha20-ietf-poly1305:pass@h.invalid:8388#n":                          ProtocolShadowsocks,
		"socks://h.invalid:1080#n":                                                   ProtocolSocks,
	}
	for link, want := range cases {
		s, err := NewServer(link)
		if err != nil {
			t.Errorf("%s: %v", want, err)
			continue
		}
		if s.Protocol != want {
			t.Errorf("протокол = %s, хотим %s", s.Protocol, want)
		}
	}
}

// Взаимное исключение режимов: один допустимый режим на правило.
func TestRoutingMode_Exclusive(t *testing.T) {
	modes := []RoutingMode{ModeDirect, ModeProxy, ModeBlock}
	for _, m := range modes {
		if !m.Valid() {
			t.Errorf("режим %d невалиден", int(m))
		}
		if m.String() == "unknown" {
			t.Errorf("режим %d без имени", int(m))
		}
	}
	if ModeDirect == ModeProxy || ModeProxy == ModeBlock || ModeDirect == ModeBlock {
		t.Error("режимы не взаимно исключительны")
	}
	if RoutingMode(99).Valid() {
		t.Error("недопустимый режим принят")
	}
}

func TestRule_Validate(t *testing.T) {
	if err := (Rule{Domain: "example.com", Mode: ModeProxy}).Validate(); err != nil {
		t.Errorf("валидное правило отклонено: %v", err)
	}
	if err := (Rule{Domain: "", Mode: ModeProxy}).Validate(); err == nil {
		t.Error("правило без домена принято")
	}
	if err := (Rule{Domain: "example.com", Mode: RoutingMode(99)}).Validate(); err == nil {
		t.Error("правило с недопустимым режимом принято")
	}
}

func TestPresetAndTransfer(t *testing.T) {
	p := Preset{Name: "default", Modes: map[string]RoutingMode{"youtube": ModeProxy, "steam": ModeDirect}, Version: ModelVersion}
	if p.Modes["youtube"] != ModeProxy || p.Modes["steam"] != ModeDirect {
		t.Errorf("пресет = %v", p.Modes)
	}
	tr := Transfer{Version: ModelVersion, Payload: map[string]any{"profiles": 2}}
	if tr.Version != ModelVersion {
		t.Errorf("версия переноса = %d", tr.Version)
	}
	// Секреты не включаются в перенос по умолчанию (Payload — без секретов).
	if _, ok := tr.Payload["secret"]; ok {
		t.Error("перенос содержит секрет")
	}
}
