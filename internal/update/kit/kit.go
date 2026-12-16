// Package kit — фазa H: реальная смена бинарников установленного комплекта.
// Операции файла: резерв текущих, замена кандидатом, сверка хэшей, откат при
// сбое. Демон должен быть остановлен (quiesce) до switch — координируется
// вызывающей стороной (блокировка профиля/остановка демона); здесь — файловая
// часть, тестируемая на временном каталоге без системных эффектов.
package kit

import (
	"crypto/sha256"
	"encoding/hex"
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

func copyFile(src, dst string) error {
	info, err := os.Lstat(src)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return os.ErrInvalid
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_EXCL, info.Mode().Perm())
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
