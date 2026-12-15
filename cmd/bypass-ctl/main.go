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
	"strings"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/buildinfo"
	"github.com/Blazeeers/bypass-manager/internal/client"
	"github.com/Blazeeers/bypass-manager/internal/protocol"
)

const (
	exitOK         = 0 // успех
	exitArgs       = 2 // неверные аргументы
	exitDaemonDown = 1 // демон не запущен / транспортная ошибка
	exitIncompat   = 3 // несовместимость версии API
	exitIndet      = 4 // неопределённый ответ (тайм-аут / обрыв после hello)
	exitRefused    = 5 // сервер отклонил метод (BUSY, конфликт, параметры)
)

const usageText = `bypass-ctl — клиент публичного API ядра bypass-manager.

Использование:
  bypass-ctl <команда> [флаги]

Команды:
  version                          локальная сборка (без сети и профиля)
  status -data-dir <каталог>       данные сервера: hello + health (JSON в stdout)
  check -data-dir <каталог>        запуск проверок: checks.run
    -operation-id <id>             ключ операции (обязательно)
    -targets <url1,url2,...>       цели http/https (обязательно)
    -timeout <предел>              предел соединения (по умолчанию 35s)
  jobs -data-dir <каталог>         список заданий: jobs.list
    -state <состояние>             фильтр состояния
    -limit <n>                     предел (1–500, по умолчанию 50)
  job -data-dir <каталог>          чтение задания: jobs.get
    -job-id <id>                   идентификатор задания (обязательно)
  cancel -data-dir <каталог>       отмена задания: jobs.cancel
    -job-id <id>                   идентификатор задания (обязательно)
    -operation-id <id>             ключ операции (обязательно)
  operation -data-dir <каталог>    результат операции: operations.get
    -operation-id <id>             ключ операции (обязательно)
  help                             эта справка

Флаги status:
  -data-dir   каталог данных профиля (обязательно)
  -timeout    предел на чтение/запись (по умолчанию 5s)

Результат команд — JSON в stdout; ошибки — в stderr.

Коды выхода:
  0  успех
  1  демон не запущен / транспортная ошибка
  2  неверные аргументы
  3  несовместимость версии API
  4  неопределённый ответ (тайм-аут соединения или обрыв после hello)
  5  сервер отклонил метод (BUSY, OPERATION_CONFLICT, INVALID_PARAMS и т.п.)

Тайм-аут отличим от отказа: истечение предела — код 4, отказ сервера — код 5.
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
	case "check":
		return runCheck(args[1:], stdout, stderr)
	case "jobs":
		return runJobs(args[1:], stdout, stderr)
	case "job":
		return runJob(args[1:], stdout, stderr)
	case "cancel":
		return runCancel(args[1:], stdout, stderr)
	case "operation":
		return runOperation(args[1:], stdout, stderr)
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
		// Тайм-аут — неопределённый ответ; отказ сервера — отдельный код.
		if client.IsTimeout(perr) {
			fmt.Fprintf(stderr, "bypass-ctl: тайм-аут соединения: %s\n", perr.Message)
			return exitIndet
		}
		fmt.Fprintf(stderr, "bypass-ctl: сервер отклонил core.health: %s\n", perr.Message)
		return exitRefused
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

// callMethod подключается к демону, выполняет рукопожатие, вызывает метод
// и печатает результат JSON в stdout. Ошибки сервера — exitRefused.
func callMethod(dataDir string, timeout time.Duration, method string, params map[string]any, stdout, stderr io.Writer) int {
	c, err := client.Dial(dataDir)
	if err != nil {
		fmt.Fprintf(stderr, "bypass-ctl: демон недоступен: %v\n", err)
		return exitDaemonDown
	}
	defer c.Close()
	if err := c.SetDeadline(time.Now().Add(timeout)); err != nil {
		fmt.Fprintf(stderr, "bypass-ctl: предел соединения: %v\n", err)
		return exitDaemonDown
	}
	if _, perr := c.Hello("bypass-ctl", buildinfo.Version(), protocol.ChannelCommands, c.Token(dataDir)); perr != nil {
		if perr.Kind == protocol.KindAPIIncompatible {
			fmt.Fprintf(stderr, "bypass-ctl: несовместимая версия API: %s\n", perr.Message)
			return exitIncompat
		}
		fmt.Fprintf(stderr, "bypass-ctl: рукопожатие не выполнено: %s\n", perr.Message)
		return exitDaemonDown
	}
	res, perr := c.Call(method, params)
	if perr != nil {
		// Тайм-аут — неопределённый ответ; отказ сервера — отдельный код.
		if client.IsTimeout(perr) {
			fmt.Fprintf(stderr, "bypass-ctl: %s: тайм-аут соединения: %s\n", method, perr.Message)
			return exitIndet
		}
		fmt.Fprintf(stderr, "bypass-ctl: %s: %s\n", method, perr.Message)
		return exitRefused
	}
	enc := json.NewEncoder(stdout)
	enc.SetIndent("", "  ")
	if err := enc.Encode(res); err != nil {
		fmt.Fprintf(stderr, "bypass-ctl: вывод JSON: %v\n", err)
		return exitIndet
	}
	return exitOK
}

func runCheck(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("check", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dataDir := fs.String("data-dir", "", "каталог данных профиля (обязательно)")
	timeout := fs.Duration("timeout", 35*time.Second, "предел на чтение/запись")
	opID := fs.String("operation-id", "", "ключ операции (обязательно)")
	targets := fs.String("targets", "", "цели http/https через запятую (обязательно)")
	if err := fs.Parse(args); err != nil {
		return exitArgs
	}
	if *dataDir == "" || *opID == "" || *targets == "" {
		fmt.Fprintln(stderr, "bypass-ctl check: укажите -data-dir, -operation-id и -targets")
		return exitArgs
	}
	list := []any{}
	for _, t := range strings.Split(*targets, ",") {
		if t = strings.TrimSpace(t); t != "" {
			list = append(list, t)
		}
	}
	if len(list) == 0 {
		fmt.Fprintln(stderr, "bypass-ctl check: пустой список целей")
		return exitArgs
	}
	return callMethod(*dataDir, *timeout, "checks.run",
		map[string]any{"operation_id": *opID, "targets": list}, stdout, stderr)
}

func runJobs(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("jobs", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dataDir := fs.String("data-dir", "", "каталог данных профиля (обязательно)")
	state := fs.String("state", "", "фильтр состояния")
	limit := fs.Int("limit", 50, "предел списка (1–500)")
	if err := fs.Parse(args); err != nil {
		return exitArgs
	}
	if *dataDir == "" {
		fmt.Fprintln(stderr, "bypass-ctl jobs: укажите -data-dir")
		return exitArgs
	}
	params := map[string]any{"limit": *limit}
	if *state != "" {
		params["state"] = *state
	}
	return callMethod(*dataDir, 5*time.Second, "jobs.list", params, stdout, stderr)
}

func runJob(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("job", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dataDir := fs.String("data-dir", "", "каталог данных профиля (обязательно)")
	jobID := fs.String("job-id", "", "идентификатор задания (обязательно)")
	if err := fs.Parse(args); err != nil {
		return exitArgs
	}
	if *dataDir == "" || *jobID == "" {
		fmt.Fprintln(stderr, "bypass-ctl job: укажите -data-dir и -job-id")
		return exitArgs
	}
	return callMethod(*dataDir, 5*time.Second, "jobs.get",
		map[string]any{"job_id": *jobID}, stdout, stderr)
}

func runCancel(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("cancel", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dataDir := fs.String("data-dir", "", "каталог данных профиля (обязательно)")
	jobID := fs.String("job-id", "", "идентификатор задания (обязательно)")
	opID := fs.String("operation-id", "", "ключ операции (обязательно)")
	if err := fs.Parse(args); err != nil {
		return exitArgs
	}
	if *dataDir == "" || *jobID == "" || *opID == "" {
		fmt.Fprintln(stderr, "bypass-ctl cancel: укажите -data-dir, -job-id и -operation-id")
		return exitArgs
	}
	return callMethod(*dataDir, 5*time.Second, "jobs.cancel",
		map[string]any{"job_id": *jobID, "operation_id": *opID}, stdout, stderr)
}

func runOperation(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("operation", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dataDir := fs.String("data-dir", "", "каталог данных профиля (обязательно)")
	opID := fs.String("operation-id", "", "ключ операции (обязательно)")
	if err := fs.Parse(args); err != nil {
		return exitArgs
	}
	if *dataDir == "" || *opID == "" {
		fmt.Fprintln(stderr, "bypass-ctl operation: укажите -data-dir и -operation-id")
		return exitArgs
	}
	return callMethod(*dataDir, 5*time.Second, "operations.get",
		map[string]any{"operation_id": *opID}, stdout, stderr)
}
