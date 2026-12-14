// Command bypass-ctl — клиентская утилита публичного API ядра (карточка C03).
//
// Машинный результат — в stdout (JSON), пояснения — в stderr. Коды выхода
// документированы в справка (help) и различают классы отказа.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/Blazeeers/bypass-manager/go/internal/buildinfo"
	"github.com/Blazeeers/bypass-manager/go/internal/client"
	"github.com/Blazeeers/bypass-manager/go/internal/protocol"
)

const (
	exitOK         = 0 // успех
	exitArgs       = 2 // неверные аргументы
	exitDaemonDown = 1 // демон не запущен / транспортная ошибка
	exitIncompat   = 3 // несовместимость версии API
	exitIndet      = 4 // неопределённый ответ (тайм-аут / обрыв после hello)
)

const usageText = `bypass-ctl — клиент публичного API ядра bypass-manager.

Использование:
  bypass-ctl <команда> [флаги]

Команды:
  version                       локальная сборка (без сети и профиля)
  status -data-dir <каталог>    данные сервера: hello + health (JSON в stdout)
  help                          эта справка

Флаги status:
  -data-dir   каталог данных профиля (обязательно)
  -timeout    предел на чтение/запись (по умолчанию 5s)

Коды выхода:
  0  успех
  1  демон не запущен / транспортная ошибка
  2  неверные аргументы
  3  несовместимость версии API
  4  неопределённый ответ (тайм-аут или обрыв соединения после hello)
`

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, usageText)
		return exitArgs
	}
	switch args[0] {
	case "version":
		fmt.Fprintln(stdout, buildinfo.String())
		return exitOK
	case "help", "-h", "--help":
		fmt.Fprint(stdout, usageText)
		return exitOK
	case "status":
		return runStatus(args[1:], stdout, stderr)
	default:
		fmt.Fprintf(stderr, "bypass-ctl: неизвестная команда %q\n\n", args[0])
		fmt.Fprint(stderr, usageText)
		return exitArgs
	}
}

func runStatus(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("status", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dataDir := fs.String("data-dir", "", "каталог данных профиля (обязательно)")
	timeout := fs.Duration("timeout", 5*time.Second, "предел на чтение/запись")
	if err := fs.Parse(args); err != nil {
		return exitArgs
	}
	if *dataDir == "" {
		fmt.Fprintln(stderr, "bypass-ctl status: укажите -data-dir")
		return exitArgs
	}

	c, err := client.Dial(*dataDir)
	if err != nil {
		fmt.Fprintf(stderr, "bypass-ctl: демон недоступен: %v\n", err)
		return exitDaemonDown
	}
	defer c.Close()
	if err := c.SetDeadline(time.Now().Add(*timeout)); err != nil {
		fmt.Fprintf(stderr, "bypass-ctl: предел соединения: %v\n", err)
		return exitDaemonDown
	}

	hello, perr := c.Hello("bypass-ctl", buildinfo.Version(), protocol.ChannelCommands, c.Token(*dataDir))
	if perr != nil {
		if perr.Kind == protocol.KindAPIIncompatible {
			fmt.Fprintf(stderr, "bypass-ctl: несовместимая версия API: %s\n", perr.Message)
			return exitIncompat
		}
		fmt.Fprintf(stderr, "bypass-ctl: рукопожатие не выполнено: %s\n", perr.Message)
		return exitDaemonDown
	}

	health, perr := c.Call("core.health", nil)
	if perr != nil {
		// hello прошёл, но итог получен не полностью — неопределённый ответ.
		fmt.Fprintf(stderr, "bypass-ctl: неопределённый ответ сервера: %s\n", perr.Message)
		return exitIndet
	}

	out := map[string]any{"hello": hello, "health": health}
	enc := json.NewEncoder(stdout)
	enc.SetIndent("", "  ")
	if err := enc.Encode(out); err != nil {
		fmt.Fprintf(stderr, "bypass-ctl: вывод JSON: %v\n", err)
		return exitIndet
	}
	return exitOK
}
