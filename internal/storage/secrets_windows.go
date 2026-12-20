//go:build windows

package storage

import (
	"context"
	"fmt"
	"os"
	"syscall"
	"time"
	"unsafe"
)

// acquireLockContext — межпроцессная блокировка объекта secrets.lock через
// LockFileEx (по образцу transport.lock_windows): попытки без блокировки до
// предела ожидания (ErrSecretsBusy), отмена по контексту. Блоковка
// освобождается ядром при закрытии дескриптора (включая аварийное
// завершение процесса) — устаревших блокировок не остаётся.
func (s *FileSecretsStore) acquireLockContext(ctx context.Context, limit time.Duration) (func(), error) {
	deadline := time.Now().Add(limit)
	for {
		f, err := os.OpenFile(s.lockPath(), os.O_CREATE|os.O_RDWR, secretsFileMode)
		if err != nil {
			return nil, err
		}
		if tryLockFileEx(f) {
			return func() { f.Close() }, nil
		}
		f.Close()
		if time.Now().After(deadline) {
			return nil, ErrSecretsBusy
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(20 * time.Millisecond):
		}
	}
}

var procLockFileEx = syscall.NewLazyDLL("kernel32.dll").NewProc("LockFileEx")

const (
	winLockFileExclusive       = 0x00000002 // LOCKFILE_EXCLUSIVE_LOCK
	winLockFileFailImmediately = 0x00000001 // LOCKFILE_FAIL_IMMEDIATELY
)

type winOverlapped struct {
	internal     uintptr
	internalHigh uintptr
	offset       uint32
	offsetHigh   uint32
	event        uintptr
}

func tryLockFileEx(f *os.File) bool {
	var ov winOverlapped
	r1, _, _ := procLockFileEx.Call(
		uintptr(f.Fd()), uintptr(winLockFileExclusive|winLockFileFailImmediately), 0, 1, 0,
		uintptr(unsafe.Pointer(&ov)))
	return r1 != 0
}

var procGetFileAttributes = syscall.NewLazyDLL("kernel32.dll").NewProc("GetFileAttributesW")

const winFileAttributeReparsePoint = 0x00000400

// checkReparsePoint — Windows: путь не должен быть reparse point
// (симлинк/junction): подмена каталога или файла секретов отклоняется.
func checkReparsePoint(path string) error {
	p, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	attr, _, _ := procGetFileAttributes.Call(uintptr(unsafe.Pointer(p)))
	if attr == ^uintptr(0) {
		// Файл/каталог отсутствует — проверять нечего.
		return nil
	}
	if attr&winFileAttributeReparsePoint != 0 {
		return fmt.Errorf("%w: reparse point", ErrSecretsInsecure)
	}
	return nil
}

// checkDirOwnership — Windows: профиль лежит в каталоге пользователя;
// доступ ограничивается ACL профиля (наследуется каталогом секретов).
// Отдельная проверка владельца не выполняется (ACL пользователя и службы).
func checkDirOwnership(_ string, _ os.FileInfo) error { return nil }

// enforceDirMode — Windows: права наследуются ACL каталога профиля;
// отдельной установки нет.
func enforceDirMode(string) error { return nil }

// checkFileOwnership — Windows: ACL наследуется от каталога пользователя.
func checkFileOwnership(_ string, _ os.FileInfo) error { return nil }

// checkFilePermissions — Windows: права наследуются ACL каталога профиля.
func checkFilePermissions(_ string) error { return nil }
