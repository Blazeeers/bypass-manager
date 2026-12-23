package component

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"time"
)

// Transport — способ доставки трафика к движку.
type Transport string

// Capability — проверяемая возможность движка в данном транспорте.
type Capability string

// SupportState — состояние поддержки возможности.
type SupportState string

const (
	TransportSocks    Transport = "socks"
	TransportTunHost  Transport = "tun_host"
	TransportTunSplit Transport = "tun_split"
	TransportTunFull  Transport = "tun_full"

	CapabilityTCPv4          Capability = "tcp_v4"
	CapabilityUDPv4          Capability = "udp_v4"
	CapabilitySocksUDPv6     Capability = "socks_udp_v6"
	CapabilityTunUDPv6Bridge Capability = "tun_udp_v6_bridge"

	StateSupported     SupportState = "supported"
	StateCompatibility SupportState = "compatibility"
	StateUnsupported   SupportState = "unsupported"
	StateUnknown       SupportState = "unknown"
)

// CapabilityRecord — строка таблицы возможностей: встроенная или
// полученная selfcheck-проверкой (файл <data-dir>/engine-capabilities.json).
type CapabilityRecord struct {
	Engine     string       `json:"engine"`
	Version    string       `json:"version"`
	OS         string       `json:"os"`
	Transport  Transport    `json:"transport"`
	Capability Capability   `json:"capability"`
	State      SupportState `json:"state"`
	Source     string       `json:"source"`
	CheckedAt  time.Time    `json:"checked_at"`
	Evidence   string       `json:"evidence,omitempty"`
}

const capabilityOverridesFile = "engine-capabilities.json"

// BuiltinCapabilities — встроенная таблица для закреплённых версий
// (docs/EXTERNAL.md): Xray 26.11.9 и sing-box 1.14.9. В TUN-режиме
// sing-box кладёт в UDP ASSOCIATE адрес назначения; socks-inbound Xray
// 26.11.9 такую ассоциацию принимает, но датаграммы не релеит — нужен
// адаптер совместимости. Остальные сочетания — unknown.
func BuiltinCapabilities() []CapabilityRecord {
	out := make([]CapabilityRecord, 0, 20)
	add := func(engine, version, goos, tr string, caps []Capability, state SupportState, evidence string) {
		for _, cap := range caps {
			out = append(out, CapabilityRecord{
				Engine: engine, Version: version, OS: goos, Transport: Transport(tr),
				Capability: cap, State: state, Source: "builtin", Evidence: evidence,
			})
		}
	}
	socksCaps := []Capability{CapabilityTCPv4, CapabilityUDPv4, CapabilitySocksUDPv6}
	tunCaps := []Capability{CapabilityTunUDPv6Bridge}
	for _, goos := range []string{"windows", "linux"} {
		add("xray", "26.11.9", goos, "socks", socksCaps, StateSupported, "loopback socks verified")
		add("xray", "26.11.9", goos, "tun_host", tunCaps, StateCompatibility, "socks-inbound UDP ASSOCIATE with destination DST does not relay")
		add("xray", "26.11.9", goos, "tun_split", tunCaps, StateCompatibility, "socks-inbound UDP ASSOCIATE with destination DST does not relay")
		add("xray", "26.11.9", goos, "tun_full", tunCaps, StateCompatibility, "socks-inbound UDP ASSOCIATE with destination DST does not relay")
		add("sing-box", "1.14.9", goos, "socks", socksCaps, StateSupported, "loopback socks verified")
		add("sing-box", "1.14.9", goos, "tun_host", tunCaps, StateSupported, "sing-box socks-inbound relays UDP ASSOCIATE with destination DST")
		add("sing-box", "1.14.9", goos, "tun_split", tunCaps, StateSupported, "sing-box socks-inbound relays UDP ASSOCIATE with destination DST; TUN lab verified")
		add("sing-box", "1.14.9", goos, "tun_full", tunCaps, StateSupported, "sing-box socks-inbound relays UDP ASSOCIATE with destination DST; TUN lab verified")
	}
	return out
}

func validSupportState(s SupportState) bool {
	switch s {
	case StateSupported, StateCompatibility, StateUnsupported, StateUnknown:
		return true
	}
	return false
}

// Evaluate возвращает запись возможностей: selfcheck-override с совпадением
// всех ключей (Engine, Version, OS, Transport, Capability) и самым свежим
// CheckedAt важнее встроенной таблицы; записи с другим Source и без
// CheckedAt (нулевое время) игнорируются. Нет ни override, ни встроенной
// записи — unknown.
func Evaluate(engine, version, goos string, tr Transport, capability Capability, overrides []CapabilityRecord) CapabilityRecord {
	best := CapabilityRecord{
		Engine: engine, Version: version, OS: goos, Transport: tr,
		Capability: capability, State: StateUnknown, Source: "builtin",
	}
	for _, rec := range BuiltinCapabilities() {
		if rec.Engine == engine && rec.Version == version && rec.OS == goos &&
			rec.Transport == tr && rec.Capability == capability {
			best = rec
			break
		}
	}
	var chosen *CapabilityRecord
	for i := range overrides {
		rec := overrides[i]
		if rec.Source != "selfcheck" || !validSupportState(rec.State) || rec.CheckedAt.IsZero() {
			continue
		}
		if rec.Engine != engine || rec.Version != version || rec.OS != goos ||
			rec.Transport != tr || rec.Capability != capability {
			continue
		}
		if chosen == nil || rec.CheckedAt.After(chosen.CheckedAt) {
			c := rec
			chosen = &c
		}
	}
	if chosen != nil {
		return *chosen
	}
	return best
}

// NeedsUDPCompatibilityAdapter сообщает, нужен ли адаптер совместимости
// (SOCKS5 → noauth-вход Xray) для UDP в TUN-транспорте: compatibility и
// unknown требуют адаптер, supported и unsupported — нет.
func NeedsUDPCompatibilityAdapter(engine, version, goos string, tr Transport, overrides []CapabilityRecord) bool {
	state := Evaluate(engine, version, goos, tr, CapabilityTunUDPv6Bridge, overrides).State
	return state == StateCompatibility || state == StateUnknown
}

// ReadCapabilityOverrides читает <data-dir>/engine-capabilities.json.
// Отсутствующий файл, недоступный каталог или битый JSON — пустой список
// без ошибки.
func ReadCapabilityOverrides(dataDir string) []CapabilityRecord {
	if dataDir == "" {
		return nil
	}
	raw, err := os.ReadFile(filepath.Join(dataDir, capabilityOverridesFile))
	if err != nil {
		return nil
	}
	var records []CapabilityRecord
	if err := json.Unmarshal(raw, &records); err != nil {
		return nil
	}
	return records
}

// WriteCapabilityOverrides атомарно пишет <data-dir>/engine-capabilities.json
// через временный файл в том же каталоге и rename.
func WriteCapabilityOverrides(dataDir string, records []CapabilityRecord) error {
	if dataDir == "" {
		return errors.New("component: пустой data-dir")
	}
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(records, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dataDir, ".engine-capabilities-*.tmp")
	if err != nil {
		return err
	}
	name := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(name)
		}
	}()
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(name, filepath.Join(dataDir, capabilityOverridesFile)); err != nil {
		return err
	}
	cleanup = false
	return nil
}
