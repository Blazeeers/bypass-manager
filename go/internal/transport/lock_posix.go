//go:build !windows

package transport

import (
	"os"
	"strconv"
	"syscall"
)

type fileHandle = *os.File

func (l *ProfileLock) acquirePlatform() error {
	f, err := os.OpenFile(l.path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return ErrProfileBusy
	}
	l.file = f
	// Содержимое PID — для диагностики, блокировка уже есть.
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
	syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	f.Close()
}

// Acquire захватывает блокировку; чужой экземпляр — ErrProfileBusy.
func (l *ProfileLock) Acquire() error { return l.acquirePlatform() }

// Release освобождает блокировку (только свой экземпляр).
func (l *ProfileLock) Release() { l.releasePlatform() }
