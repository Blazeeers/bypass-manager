//go:build windows

package main

import (
	"fmt"
	"io"
	"os"

	"github.com/Blazeeers/bypass-manager/internal/helper"
	"github.com/Blazeeers/bypass-manager/internal/platform/windows"
)

// runHelper — повышенная роль хэлпера (W2): запускается демоном через UAC
// "runas" (доверенный бинарник, фиксированная роль). Читает кадры-запросы из
// stdin (LF-JSON), выполняет фиксированные операции (TUN/служба), пишет
// результаты в stdout. Процесс уже повышен; TUN (wintun) — честная заглушка.
func runHelper(args []string, stdout, stderr io.Writer) int {
	b := windows.NewHelperBackend()
	if _, err := helper.Serve(b, os.Stdin, stdout); err != nil {
		fmt.Fprintln(stderr, "bypass-manager helper:", err)
		return 1
	}
	return 0
}
