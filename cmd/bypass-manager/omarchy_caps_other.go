//go:build !linux

package main

// Linux network capabilities cannot authorize TUN access on other platforms.
func omarchyNetworkCaps() bool { return false }
