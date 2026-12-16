// Package kit — фазa H: реальная смена бинарников установленного комплекта.
// Операции файла: резерв текущих, замена кандидатом, сверка хэшей, откат при
// сбое. Демон должен быть остановлен (quiesce) до switch — координируется
// вызывающей стороной (блокировка профиля/остановка демона); здесь — файловая
// часть, тестируемая на временном каталоге без системных эффектов.
package kit

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

// Programs — бинарники комплекта (имена без платформенного суффикса).
var Programs = []string{"bypass-manager", "bypass-ctl", "bypass-updater"}

// Suffix — платформенный суффикс имени бинарника.
func Suffix(goos string) string {
	if goos == "windows" {
		return ".exe"
	}
	return ""
}

// Hashes — sha256 каждого бинарника комплекта (для сверки после switch).
func Hashes(dir, goos string) (map[string]string, error) {
	out := map[string]string{}
	for _, name := range Programs {
		data, err := os.ReadFile(filepath.Join(dir, name+Suffix(goos)))
		if err != nil {
			return nil, err
		}
		sum := sha256.Sum256(data)
		out[name] = hex.EncodeToString(sum[:])
	}
	return out, nil
}

// Replace — установка кандидата в комплект с резервом и откатом при сбое:
// backup (резерв текущих в backupDir) → switch (замена кандидатом) →
// verify (хэши кандидата сверены с комплектом). При сбое на switch/verify —
// восстановление резерва. Возвращает хэши установленных бинарников.
func Replace(kitDir, candidateDir, backupDir string, goos string) (map[string]string, error) {
	want, err := Hashes(candidateDir, goos)
	if err != nil {
		return nil, fmt.Errorf("кандидат: %w", err)
	}
	// 1. Backup: резерв текущих бинарников комплекта.
	if err := os.MkdirAll(backupDir, 0o755); err != nil {
		return nil, err
	}
	_, haveErr := Hashes(kitDir, goos)
	if haveErr == nil {
		for _, name := range Programs {
			if err := copyFile(filepath.Join(kitDir, name+Suffix(goos)), filepath.Join(backupDir, name+Suffix(goos))); err != nil {
				return nil, fmt.Errorf("резерв %s: %w", name, err)
			}
		}
	}
	// 2. Switch: замена бинарников комплекта кандидатом.
	switchErr := func() error {
		for _, name := range Programs {
			if err := copyFile(filepath.Join(candidateDir, name+Suffix(goos)), filepath.Join(kitDir, name+Suffix(goos))); err != nil {
				return fmt.Errorf("замена %s: %w", name, err)
			}
		}
		return nil
	}()
	// 3. Verify: хэши комплекта совпадают с кандидатом.
	verifyErr := func() error {
		got, err := Hashes(kitDir, goos)
		if err != nil {
			return err
		}
		for _, name := range Programs {
			if got[name] != want[name] {
				return fmt.Errorf("хэш %s не совпал после замены", name)
			}
		}
		return nil
	}()
	if switchErr != nil || verifyErr != nil {
		// Откат: восстановление резерва (если есть).
		if haveErr == nil {
			for _, name := range Programs {
				_ = copyFile(filepath.Join(backupDir, name+Suffix(goos)), filepath.Join(kitDir, name+Suffix(goos)))
			}
		}
		if switchErr != nil {
			return nil, switchErr
		}
		return nil, verifyErr
	}
	return want, nil
}

// Rollback — возврат комплекта из резерва (обратная операция Replace).
func Rollback(kitDir, backupDir string, goos string) error {
	for _, name := range Programs {
		src := filepath.Join(backupDir, name+Suffix(goos))
		if _, err := os.Stat(src); err != nil {
			return fmt.Errorf("резерв %s отсутствует: %w", name, err)
		}
		if err := copyFile(src, filepath.Join(kitDir, name+Suffix(goos))); err != nil {
			return fmt.Errorf("возврат %s: %w", name, err)
		}
	}
	return nil
}

func copyFile(src, dst string) error {
	info, err := os.Stat(src)
	if err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, info.Mode().Perm())
	if err != nil {
		return err
	}
	// OpenFile на существующем файле не меняет права — выставляем явно
	// (возможность исполнения должна пережить резерв и возврат).
	if err := out.Chmod(info.Mode().Perm()); err != nil {
		out.Close()
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	if err := out.Sync(); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}
