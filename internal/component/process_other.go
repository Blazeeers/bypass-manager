//go:build !linux && !windows

package component

import (
	"github.com/Blazeeers/bypass-manager/internal/childproc"
	"os/exec"
)

func startBound(cmd *exec.Cmd) (func(), error) { return childproc.Start(cmd) }
