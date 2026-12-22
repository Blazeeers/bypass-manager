//go:build !windows && !linux

package main

import (
	"context"

	"github.com/Blazeeers/bypass-manager/internal/daemon"
	"github.com/Blazeeers/bypass-manager/internal/domain/routing"
)

// otherNetInfo — сеть неизвестна на неподдерживаемых платформах.
type otherNetInfo struct{}

func netInfoPort() daemon.NetworkDetector { return otherNetInfo{} }

func (otherNetInfo) Current(ctx context.Context) (ssid, gateway, mac string) {
	return "", "", ""
}

func (otherNetInfo) Snapshot(ctx context.Context) routing.NetworkSnapshot {
	return routing.NetworkSnapshot{}
}

// Watch — событий ОС нет, остаётся резервный опрос.
func (otherNetInfo) Watch(ctx context.Context) <-chan struct{} { return nil }
