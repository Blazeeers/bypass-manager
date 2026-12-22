//go:build !windows && !linux

package main

func startSplitBridge(*splitPlan, int, map[string]any) (func() error, func() bool, error) {
	return nil, nil, &capabilityMissingError{Feature: "unsupported split platform"}
}
