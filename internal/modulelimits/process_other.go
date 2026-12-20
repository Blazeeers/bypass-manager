//go:build !linux && !windows

package modulelimits

import (
	"os/exec"
)

// startLimited — платформа без поддержки лимитов процессов: явный отказ
// до запуска (не ложный успех).
func startLimited(cmd *exec.Cmd, lim Limits) (func(), Applied, *Diagnostics, error) {
	return nil, Applied{}, nil, ErrUnsupported
}
