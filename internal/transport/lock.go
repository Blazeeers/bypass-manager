package transport

import (
	"errors"
	"path/filepath"
)

// ErrProfileBusy — другой экземпляр демона уже работает с этим профилем.
var ErrProfileBusy = errors.New("другой экземпляр демона уже работает с этим профилем")

// ProfileLock — межпроцессная блокировка каталога профиля (
// flock на POSIX, LockFileEx
// на Windows). Блокировка освобождается ядром при смерти процесса, поэтому
// «вечных» блокировок после аварии не остаётся.
type ProfileLock struct {
	path string
	file fileHandle
}

// NewProfileLock создаёт блокировку в каталоге данных профиля.
func NewProfileLock(dataDir string) *ProfileLock {
	return &ProfileLock{path: filepath.Join(dataDir, "daemon.lock")}
}

// Path — путь файла блокировки.
func (l *ProfileLock) Path() string { return l.path }

// Acquired — блокировка захвачена этим экземпляром.
func (l *ProfileLock) Acquired() bool { return l.file != nil }
