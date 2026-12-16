//go:build linux && amd64

package kit

import (
	"syscall"
	"unsafe"
)

// Linux x86-64 renameat2(RENAME_EXCHANGE). The frozen syscall package
// omits this syscall on amd64. Other architectures use the journal fallback.
func exchangeDirs(a, b string) (bool, error) {
	const (
		sysRenameat2   = 316
		atFDCWD        = ^uintptr(99) // -100
		renameExchange = 2
	)
	x, err := syscall.BytePtrFromString(a)
	if err != nil {
		return false, err
	}
	y, err := syscall.BytePtrFromString(b)
	if err != nil {
		return false, err
	}
	_, _, errno := syscall.Syscall6(sysRenameat2, atFDCWD, uintptr(unsafe.Pointer(x)), atFDCWD, uintptr(unsafe.Pointer(y)), renameExchange, 0)
	switch errno {
	case 0:
		return true, nil
	case syscall.ENOSYS, syscall.EINVAL, syscall.EOPNOTSUPP:
		return false, nil
	default:
		return false, errno
	}
}
