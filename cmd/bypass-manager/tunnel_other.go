//go:build !windows

package main

import "errors"

func openTunnel(target string, port int, routes []string) (func() error, error) {
	return nil, errors.New("TUN bridge requires Windows")
}
