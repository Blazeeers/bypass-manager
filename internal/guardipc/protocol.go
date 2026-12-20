// Package guardipc defines the local, fixed-scope Linux guard protocol.
// No caller-supplied paths, addresses, namespace names or firewall commands.
package guardipc

import (
	"encoding/hex"
	"errors"
	"time"
)

const Address = "@bypass-net.guard.v1"

type Request struct {
	Scope    string `json:"scope,omitempty"`
	Action   string `json:"action"`
	Instance string `json:"instance,omitempty"`
}

type Reading struct {
	Index int    `json:"ifindex"`
	RX    uint64 `json:"rx_bytes"`
	TX    uint64 `json:"tx_bytes"`
}
type Report struct {
	Scope    string   `json:"scope,omitempty"`
	Instance string   `json:"instance"`
	State    string   `json:"state"`
	CanArm   bool     `json:"can_arm"`
	Handle   int64    `json:"handle,omitempty"`
	Counters *Reading `json:"counters,omitempty"`
	Measured int64    `json:"measured_ms"`
}

func ValidID(s string) bool {
	if len(s) != 32 {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}
func (r Report) Valid(now time.Time) bool {
	if r.Scope != "" && r.Scope != "ipv4-host" && r.Scope != "namespace" {
		return false
	}
	if !ValidID(r.Instance) || r.Measured > now.UnixMilli() || r.Measured < now.Add(-4*time.Second).UnixMilli() {
		return false
	}
	switch r.State {
	case "armed":
		return r.Handle > 0 && !r.CanArm && (r.Counters == nil || r.Counters.Index > 0)
	case "unarmed":
		return r.Handle == 0 && r.Counters == nil
	case "unknown":
		return !r.CanArm && r.Handle == 0 && r.Counters == nil
	}
	return false
}

var ErrUnavailable = errors.New("guard unavailable")

func (r Report) EffectiveScope() string {
	if r.Scope == "" {
		if r.Instance == "" {
			return "unknown"
		}
		return "ipv4-host"
	}
	return r.Scope
}
