// Package model — доменные типы ядра (карточка E01): сервер, профиль, режим
// маршрутизации, правило, пресет, шаг мастера, перенос и ошибки.
//
// Идентичность (стабильный ID), версия контракта и взаимное исключение
// режимов. Домен: без I/O; сервер строится из результата парсера ссылок.
package model

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"

	"github.com/Blazeeers/bypass-manager/go/internal/domain/links"
)

// Version — версия доменной модели (контракта).
type Version int

// ModelVersion — текущая версия модели.
const ModelVersion Version = 1

// ServerID — стабильная идентичность сервера (от протокола, адреса, порта и
// имени; не содержит секрета — отпечаток, а не ссылка).
type ServerID string

// Protocol — протокол сервера.
type Protocol string

const (
	ProtocolVLESS       Protocol = "vless"
	ProtocolVMess       Protocol = "vmess"
	ProtocolTrojan      Protocol = "trojan"
	ProtocolShadowsocks Protocol = "shadowsocks"
	ProtocolSocks       Protocol = "socks"
)

// Server — типизированный сервер (фасад над результатом парсера ссылок).
type Server struct {
	ID       ServerID
	Name     string
	Host     string
	Port     int
	Protocol Protocol
	Version  Version
}

// NewServer строит сервер из разобранной ссылки; ошибка парсинга — ошибка
// модели (ссылка не печатается — в ней секрет).
func NewServer(link string) (Server, error) {
	p, err := links.ParseLink(link)
	if err != nil {
		return Server{}, err
	}
	proto, err := protocolOf(p.Outbound)
	if err != nil {
		return Server{}, err
	}
	s := Server{
		Name: p.Name, Host: p.Host, Port: p.Port,
		Protocol: proto, Version: ModelVersion,
	}
	s.ID = computeID(s)
	return s, nil
}

func protocolOf(outbound map[string]any) (Protocol, error) {
	proto, _ := outbound["protocol"].(string)
	switch proto {
	case "vless":
		return ProtocolVLESS, nil
	case "vmess":
		return ProtocolVMess, nil
	case "trojan":
		return ProtocolTrojan, nil
	case "shadowsocks":
		return ProtocolShadowsocks, nil
	case "socks":
		return ProtocolSocks, nil
	}
	return "", fmt.Errorf("model: неизвестный протокол outbound: %v", proto)
}

// computeID — детерминированный отпечаток идентичности (без секрета).
func computeID(s Server) ServerID {
	h := sha256.New()
	fmt.Fprintf(h, "%s|%s|%d|%s", s.Protocol, s.Host, s.Port, s.Name)
	return ServerID(hex.EncodeToString(h.Sum(nil))[:16])
}

// RoutingMode — режим маршрутизации; взаимно исключительны (один на правило/профиль).
type RoutingMode int

const (
	ModeDirect RoutingMode = iota // напрямую
	ModeProxy                     // через VPN
	ModeBlock                     // блокировать
)

func (m RoutingMode) String() string {
	switch m {
	case ModeDirect:
		return "direct"
	case ModeProxy:
		return "proxy"
	case ModeBlock:
		return "block"
	}
	return "unknown"
}

// Valid — допустим ли режим.
func (m RoutingMode) Valid() bool {
	return m == ModeDirect || m == ModeProxy || m == ModeBlock
}

// Rule — правило маршрутизации: домен → режим (один режим, взаимное исключение).
type Rule struct {
	Domain string
	Mode   RoutingMode
}

// Validate — правило корректно (домен непуст, режим допустим).
func (r Rule) Validate() error {
	if r.Domain == "" {
		return fmt.Errorf("model: правило без домена")
	}
	if !r.Mode.Valid() {
		return fmt.Errorf("model: недопустимый режим правила %d", int(r.Mode))
	}
	return nil
}

// Preset — именованный набор режимов (пресет маршрутизации).
type Preset struct {
	Name    string
	Modes   map[string]RoutingMode
	Version Version
}

// WizardStep — шаг мастера установки (идентичность + порядок).
type WizardStep struct {
	ID    string
	Order int
}

// Transfer — перенос настроек (версия формата; секреты не включаются по умолчанию).
type Transfer struct {
	Version Version
	// Payload — переносимые данные без секретов (секреты — через SecretStore).
	Payload map[string]any
}

// Errors — типизированные ошибки домена.
var (
	ErrInvalidLink = fmt.Errorf("model: некорректная ссылка")
	ErrInvalidRule = fmt.Errorf("model: некорректное правило")
	ErrInvalidMode = fmt.Errorf("model: недопустимый режим")
)
