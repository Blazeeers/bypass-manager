//go:build lab && !windows && !linux

package main

func countTimeWaitLocalPorts() (int, error) { return 0, errTimeWaitUnsupported }
