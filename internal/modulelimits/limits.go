// Package modulelimits — ресурсные лимиты процессов модулей (M05):
// Windows Job Objects (постоянная блокировка, единственный владелец,
// дочерние процессы в задании, без breakaway), Linux cgroups v2 (unified
// hierarchy). Платформа без поддержки — явный отказ ErrUnsupported или
// явная диагностика «не применено», не ложный успех. Лимиты отделяют
// ресурсы модулей от демона и worker'а диагностики: применяются только
// к процессу модуля и его потомкам.
package modulelimits

import (
	"errors"
	"os/exec"
)

// Limits — ресурсные лимиты процесса модуля. Ноль — без ограничения.
type Limits struct {
	// MaxMemoryBytes — предел памяти (задание на Linux / Job на Windows).
	MaxMemoryBytes int64 `json:"max_memory_bytes,omitempty"`
	// MaxCPUPercent — квота процессорного времени, процент одного ядра.
	// Linux: cpu.max (unified). Windows: JOBOBJECT_CPU_RATE_CONTROL
	// требует точного формата, не подтверждённого для этой реализации, —
	// процент не применяется, возвращается явная диагностика (Applied).
	MaxCPUPercent int `json:"max_cpu_percent,omitempty"`
	// MaxProcesses — предел числа процессов (включая потомков).
	MaxProcesses int `json:"max_processes,omitempty"`
}

// Ошибки лимитов (диагностируемые отказы).
var (
	// ErrUnsupported — платформа не поддерживает лимиты процессов.
	ErrUnsupported = errors.New("ресурсные лимиты не поддерживаются платформой")
	// ErrInvalidLimits — недопустимые значения лимитов (отказ до эффекта).
	ErrInvalidLimits = errors.New("недопустимые значения лимитов")
)

// Validate — проверка значений до запуска процесса (отказ до эффекта):
// отрицательные лимиты недопустимы; пустой набор допустим.
func (l Limits) Validate() error {
	if l.MaxMemoryBytes < 0 || l.MaxCPUPercent < 0 || l.MaxProcesses < 0 {
		return ErrInvalidLimits
	}
	if l.MaxCPUPercent > 100 {
		return ErrInvalidLimits
	}
	return nil
}

// Empty — все лимиты нулевые (применять нечего).
func (l Limits) Empty() bool {
	return l.MaxMemoryBytes == 0 && l.MaxCPUPercent == 0 && l.MaxProcesses == 0
}

// Applied — какие измерения лимита действительно применены платформой.
type Applied struct {
	Memory    bool
	CPU       bool
	Processes bool
}

// StartLimited запускает процесс с применёнными лимитами. Возвращает
// функцию освобождения (после Wait), отчёт о применённых измерениях и
// диагностику. Платформа без поддержки — ErrUnsupported до запуска.
func StartLimited(cmd *exec.Cmd, lim Limits) (func(), Applied, *Diagnostics, error) {
	if err := lim.Validate(); err != nil {
		return nil, Applied{}, nil, err
	}
	if lim.Empty() {
		return func() {}, Applied{}, nil, nil
	}
	return startLimited(cmd, lim)
}

// Diagnostics — диагностика достижения лимита (заполняется после выхода).
type Diagnostics struct {
	// MemoryLimitHit — память задания достигла предела.
	MemoryLimitHit bool
	// PeakMemoryBytes — пиковая память задания (0 — неизвестно).
	PeakMemoryBytes int64
	// Notes — явные пояснения (например, «cpu: не применено»).
	Notes []string
}
