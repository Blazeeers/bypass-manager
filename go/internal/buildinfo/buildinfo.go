// Package buildinfo хранит сведения о сборке и рантайме ядра bypass-manager.
//
// Значения version/commit/apiVersion подставляются при сборке через ldflags:
//
//	go build -ldflags "-X github.com/Blazeeers/bypass-manager/go/internal/buildinfo.version=0.3.0 \
//	  -X github.com/Blazeeers/bypass-manager/go/internal/buildinfo.commit=$(git rev-parse HEAD)"
//
// Для локальной разработки используется значение по умолчанию «dev»:
// сборка из ветки Go-migration не является стабильным релизом.
package buildinfo

import "runtime"

var (
	version    = "dev"
	commit     = "unknown"
	apiVersion = "v1"
)

// Version возвращает версию проекта (по умолчанию «dev»).
func Version() string { return version }

// Commit возвращает SHA коммита сборки (по умолчанию «unknown»).
func Commit() string { return commit }

// APIVersion возвращает версию публичного API ядра.
func APIVersion() string { return apiVersion }

// GoVersion возвращает версию тулчейна Go, собранного для рантайма.
func GoVersion() string { return runtime.Version() }

// OS возвращает операционную систему сборки рантайма.
func OS() string { return runtime.GOOS }

// Arch возвращает архитектуру процессора сборки рантайма.
func Arch() string { return runtime.GOARCH }

// String возвращает однострочное представление сведений о сборке.
func String() string {
	return "bypass-manager " + Version() +
		" (" + Commit() +
		", api " + APIVersion() +
		", " + GoVersion() +
		", " + OS() + "/" + Arch() + ")"
}
