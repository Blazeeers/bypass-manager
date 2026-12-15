// Package maintenance — обслуживание после установки (карточка I06):
// очистка остатков отдельно от результата установки, защищённые поколения,
// очистка только собственными каталогами, повтор с пределом при блокировке
// файла. Сбой уборки НЕ отменяет успешную установку (результат уборки —
// отдельный отчёт).
package maintenance

import (
	"os"
	"path/filepath"
	"strings"
)

// Состояния остатка.
const (
	StateCleaned         = "cleaned"
	StateCleanupPending  = "cleanup_pending" // блокировка: повтор позже
	StateProtected       = "protected"       // защищённое поколение
	StateRetryExhausted = "retry_exhausted" // предел повторов исчерпан
)

// Result — итог по одному остатку.
type Result struct {
	Path     string
	State    string
	Attempts int
}

// Cleaner — очистка остатков установки.
type Cleaner struct {
	dirs       []string     // собственные каталоги (вне них — не трогаем)
	protected  []string     // защищённые поколения: активная версия, незавершённая операция, резерв
	maxRetries int
	remove     func(path string) error // инъекция: файловая блокировка — ошибка
}

// NewCleaner — очистка: dirs — собственные каталоги; protected — защищённые
// пути (префиксы поколений); remove — удаление (по умолчанию os.Remove).
func NewCleaner(dirs, protected []string, maxRetries int) *Cleaner {
	if maxRetries <= 0 {
		maxRetries = 3
	}
	return &Cleaner{dirs: dirs, protected: protected, maxRetries: maxRetries, remove: os.Remove}
}

// SetRemove — инъекция удаления (тесты: блокировка файла).
func (c *Cleaner) SetRemove(fn func(path string) error) { c.remove = fn }

// IsProtected — путь принадлежит защищённому поколению.
func (c *Cleaner) IsProtected(path string) bool {
	for _, prefix := range c.protected {
		if path == prefix || strings.HasPrefix(path, prefix+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

// inOwnDirs — путь внутри собственного каталога.
func (c *Cleaner) inOwnDirs(path string) bool {
	abs, err := filepath.Abs(path)
	if err != nil {
		return false
	}
	for _, dir := range c.dirs {
		absDir, err := filepath.Abs(dir)
		if err != nil {
			continue
		}
		if abs == absDir || strings.HasPrefix(abs, absDir+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

// Cleanup — обход собственных каталогов: защищённые поколения помечаются,
// остатки удаляются с повтором в пределах предела; блокировка —
// cleanup_pending (повтор позже), исчерпание предела — retry_exhausted.
// Чужие каталоги и файлы вне dirs игнорируются.
func (c *Cleaner) Cleanup() []Result {
	var results []Result
	for _, dir := range c.dirs {
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue // каталога нет — нечего убирать
		}
		for _, entry := range entries {
			path := filepath.Join(dir, entry.Name())
			if c.IsProtected(path) {
				results = append(results, Result{Path: path, State: StateProtected})
				continue
			}
			if !c.inOwnDirs(path) {
				continue // вне собственных каталогов — не наше
			}
			var lastErr error
			for attempt := 1; attempt <= c.maxRetries; attempt++ {
				lastErr = c.remove(path)
				if lastErr == nil {
					results = append(results, Result{Path: path, State: StateCleaned, Attempts: attempt})
					break
				}
				if attempt == c.maxRetries {
					state := StateRetryExhausted
					results = append(results, Result{Path: path, State: state, Attempts: attempt})
					_ = lastErr
				}
			}
		}
	}
	return results
}

// HasPending — остались ли незавершённые уборки (cleanup_pending/retry_exhausted):
// результат уборки отдельно от результата установки.
func HasPending(results []Result) bool {
	for _, r := range results {
		if r.State == StateCleanupPending || r.State == StateRetryExhausted {
			return true
		}
	}
	return false
}