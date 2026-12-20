//go:build !windows

package main

import "errors"

func openTunnel(target string, port int, routes []string) (func() error, error) {
	return nil, errors.New("TUN bridge requires Windows")
}

func openFullTunnel(port int, exclude []string) (func() error, error) {
	return nil, errors.New("TUN на этой ОС не реализован")
}
