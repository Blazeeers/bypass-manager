//go:build !linux && !windows

package component

import (
	"errors"
	"os/exec"
)

func startBound(cmd *exec.Cmd) (func(), error) { return nil, errors.New("unsupported OS") }
