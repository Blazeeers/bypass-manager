//go:build !linux && !windows

package childproc

import (
	"errors"
	"os/exec"
)

func Start(cmd *exec.Cmd) (func(), error) { return nil, errors.New("unsupported OS") }
