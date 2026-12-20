//go:build !windows && !linux

package main

import (
	"context"

	"github.com/Blazeeers/bypass-manager/internal/daemon"
)

// otherNetInfo — сеть неизвестна на неподдерживаемых платформах.
type otherNetInfo struct{}

func netInfoPort() daemon.NetworkDetector { return otherNetInfo{} }

func (otherNetInfo) Current(ctx context.Context) (ssid, gateway, mac string) {
	return "", "", ""
}
