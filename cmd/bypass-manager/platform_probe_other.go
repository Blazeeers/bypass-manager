//go:build !linux && !windows

package main

import "github.com/Blazeeers/bypass-manager/internal/daemon"

// platformProbe для ОС без подключённого продакшн-адаптера: health честно
// сообщает platform.available=false и причину (DS3-02: отсутствующая
// реализация — явная недоступность, не тихий суррогат).
func platformProbe() daemon.PlatformProbe { return nil }

// systemProxyPort для ОС без продакшн-адаптера: эффект системного прокси
// не подключается (оркестратор честно не применяет).
func systemProxyPort() daemon.SystemProxyPort { return nil }

// elevatedOpExecutor для ОС без elevated-помощника: elevated-операции
// недоступны (system.elevated → FEATURE_UNAVAILABLE).
func elevatedOpExecutor() (daemon.ElevatedOpExecutor, func() error) { return nil, nil }

// trayDirPort для ОС без Tray: импорт настроек недоступен → FEATURE_UNAVAILABLE.
func trayDirPort() func() (string, error) { return nil }
