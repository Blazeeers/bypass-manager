//go:build windows

package transport

import (
	"os"
	"strconv"
	"syscall"
	"unsafe"
)

type fileHandle = *os.File

type overlapped struct {
	internal     uintptr
	internalHigh uintptr
	offset       uint32
	offsetHigh   uint32
	event        uintptr
}

var procLockFileEx = syscall.NewLazyDLL("kernel32.dll").NewProc("LockFileEx")

const (
	lockFileExclusive       = 0x00000002 // LOCKFILE_EXCLUSIVE_LOCK
	lockFileFailImmediately = 0x00000001 // LOCKFILE_FAIL_IMMEDIATELY
)

func lockFileEx(h syscall.Handle, lock bool) error {
	flags := uint32(lockFileExclusive | lockFileFailImmediately)
	if !lock {
		flags = 0
	}
	var ov overlapped
	r1, _, err := procLockFileEx.Call(
		uintptr(h), uintptr(flags), 0, 1, 0, uintptr(unsafe.Pointer(&ov)))
	if r1 == 0 {
		return err
	}
	return nil
}

func (l *ProfileLock) acquirePlatform() error {
	f, err := os.OpenFile(l.path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	if err := lockFileEx(syscall.Handle(f.Fd()), true); err != nil {
		f.Close()
		return ErrProfileBusy
	}
	l.file = f
	f.Truncate(0)
	f.WriteString(strconv.Itoa(os.Getpid()))
	return nil
}

func (l *ProfileLock) releasePlatform() {
	if l.file == nil {
		return
	}
	f := l.file
	l.file = nil
	lockFileEx(syscall.Handle(f.Fd()), false)
	f.Close()
}

// Acquire захватывает блокировку; чужой экземпляр — ErrProfileBusy.
func (l *ProfileLock) Acquire() error { return l.acquirePlatform() }

// Release освобождает блокировку (только свой экземпляр).
func (l *ProfileLock) Release() { l.releasePlatform() }
