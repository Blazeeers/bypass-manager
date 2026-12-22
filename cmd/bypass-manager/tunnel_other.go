//go:build !windows && !linux

package main

import (
	"context"
	"errors"
)

func openTunnel(target string, port int, routes []string) (func() error, error) {
	return nil, errors.New("TUN bridge requires Windows")
}

func openFullTunnel(port int, exclude []string) (func() error, error) {
	return nil, errors.New("TUN на этой ОС не реализован")
}

func openFullTunnelWith(ctx context.Context, dir, registry string, managed, leased bool, iface string, port int, exclude []string) (func() error, string, error) {
	_ = ctx
	release, err := openFullTunnel(port, exclude)
	return release, "", err
}
