package component

import (
	"github.com/Blazeeers/bypass-manager/internal/childproc"
	"os/exec"
	"runtime"
)

func startBound(cmd *exec.Cmd) (func(), error) { return childproc.Start(cmd) }

// StartLinuxBridge uses the same pinned binary checks as Start.
func StartLinuxBridge(dir string, cfg map[string]any) (*Child, error) {
	return startBoundForArch(runtime.GOARCH, runtime.GOOS, dir, "sing-box", cfg, childproc.StartBridge)
}
