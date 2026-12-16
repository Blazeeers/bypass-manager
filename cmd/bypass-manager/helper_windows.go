//go:build windows

package main

import (
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/Blazeeers/bypass-manager/internal/helper"
	"github.com/Blazeeers/bypass-manager/internal/platform/windows"
)

// runHelper — повышенная роль хэлпера (W2): запускается демоном через UAC
// "runas" (доверенный бинарник, фиксированная роль). Канал связи — сокет
// демона (-socket/-token): хэлпер подключается, аутентифицируется токеном и
// обслуживает операции (запрос демона → результат). Fallback — stdin/stdout
// (запуск дочерним процессом с каналами, например в тестах). Процесс уже
// повышен; TUN — wintun-бэкенд (создание адаптера реально; удаление — честный
// отказ: в API wintun нет удаления одного адаптера).
// newHelperBackend — DI-шов тестов (R07.2): безопасная операция фиктивного
// Backend через тестовую оболочку без UAC, драйверов и служб. Продакшн —
// реальный Windows-бэкенд (SCM/wintun).
var newHelperBackend func() helper.Backend = func() helper.Backend { return windows.NewHelperBackend() }

func runHelper(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("helper", flag.ContinueOnError)
	fs.SetOutput(stderr)
	socket := fs.String("socket", "", "адрес сокета канала демона (UAC-запуск)")
	token := fs.String("token", "", "токен канала")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	b := newHelperBackend()
	if c, ok := b.(interface{ Close() }); ok {
		defer c.Close()
	}
	if *socket != "" {
		if err := helper.ChannelClient(*socket, *token, b); err != nil {
			fmt.Fprintln(stderr, "bypass-manager helper:", err)
			return 1
		}
		return 0
	}
	if _, err := helper.Serve(b, os.Stdin, stdout); err != nil {
		fmt.Fprintln(stderr, "bypass-manager helper:", err)
		return 1
	}
	return 0
}
