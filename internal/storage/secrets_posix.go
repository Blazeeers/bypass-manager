//go:build !windows

package storage

import (
	"context"
	"fmt"
	"os"
	"syscall"
	"time"
)

// acquireLockContext — межпроцессная блокировка объекта secrets.lock через
// flock: попытки без блокировки до предела ожидания (ErrSecretsBusy),
// отмена по контексту. Блоковка освобождается ядром при завершении
// процесса (включая аварийное) — устаревших блокировок не остаётся.
func (s *FileSecretsStore) acquireLockContext(ctx context.Context, limit time.Duration) (func(), error) {
	deadline := time.Now().Add(limit)
	for {
		f, err := os.OpenFile(s.lockPath(), os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, secretsFileMode)
		if err != nil {
			return nil, err
		}
		if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err == nil {
			return func() {
				syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
				f.Close()
			}, nil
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

// checkReparsePoint — на posix симлинки отклоняются проверкой ModeSymlink
// (Lstat) до открытия; отдельная проверка не требуется.
func checkReparsePoint(string) error { return nil }

// enforceDirMode — права только владельца (0700) на каталоге секретов.
func enforceDirMode(dir string) error {
	fd, err := syscall.Open(dir, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_DIRECTORY|syscall.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer syscall.Close(fd)
	var st syscall.Stat_t
	if syscall.Fstat(fd, &st) != nil || st.Uid != uint32(os.Getuid()) {
		return ErrSecretsInsecure
	}
	return syscall.Fchmod(fd, secretsDirMode)
}

// checkDirOwnership — Linux: каталог должен принадлежать текущему
// пользователю и не давать прав группе/остальным (0700).
func checkDirOwnership(_ string, info os.FileInfo) error {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return nil
	}
	if st.Uid != uint32(os.Getuid()) {
		return fmt.Errorf("%w: каталог принадлежит другому пользователю", ErrSecretsInsecure)
	}
	if info.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("%w: права каталога шире 0700", ErrSecretsInsecure)
	}
	return nil
}

// checkFileOwnership — Linux: файл секретов принадлежит текущему пользователю.
func checkFileOwnership(_ string, info os.FileInfo) error {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return nil
	}
	if st.Uid != uint32(os.Getuid()) {
		return fmt.Errorf("%w: файл принадлежит другому пользователю", ErrSecretsInsecure)
	}
	return nil
}

// checkFilePermissions — файл секретов: права только владельца (0600).
func checkFilePermissions(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if info.Mode().Perm() != secretsFileMode {
		return fmt.Errorf("%w: права файла шире 0600", ErrSecretsInsecure)
	}
	return nil
}
