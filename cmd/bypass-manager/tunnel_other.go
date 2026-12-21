//go:build !windows

package main

import "errors"

func openTunnel(target string, port int, routes []string) (func() error, error) {
	return nil, errors.New("TUN bridge requires Windows")
}

// Split capture for non-Windows (policy-routed TUN with a dedicated local
// inbound) is not implemented yet; refuse safely before touching anything.
func openSplitTunnel(port int, exclude []string) (func() error, error) {
	return nil, &capabilityMissingError{Feature: "tun_split on this OS: policy-routed TUN adapter is not implemented"}
}

func openFullTunnel(port int, exclude []string) (func() error, error) {
	return nil, errors.New("TUN на этой ОС не реализован")
}
