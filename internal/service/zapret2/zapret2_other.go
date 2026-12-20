//go:build !windows

package zapret2

import (
	"context"
	"errors"

	"github.com/Blazeeers/bypass-manager/internal/service"
)

// detectExternalWindows — на не-Windows хостах ветка Windows-детекта
// недостижима (Dispatch по runtime.GOOS); заглушка для компиляции.
func (a *Adapter) detectExternalWindows(ctx context.Context) service.Detection {
	return service.Detection{Mode: service.ModeUnknown, Reason: "не Windows-хост"}
}

// windowsPrereqs — на не-Windows хостах недостижима (Dispatch по runtime.GOOS).
func (a *Adapter) windowsPrereqs(ctx context.Context) error {
	return errors.New("не Windows-хост")
}
