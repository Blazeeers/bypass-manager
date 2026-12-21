// Command bypass-ctl — клиентская утилита публичного API ядра (карточка C03).
//
// Машинный результат — в stdout (JSON), пояснения — в stderr. Коды выхода
// документированы в справка (help) и различают классы отказа.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"strings"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/buildinfo"
	"github.com/Blazeeers/bypass-manager/internal/client"
	"github.com/Blazeeers/bypass-manager/internal/modulehost"
	"github.com/Blazeeers/bypass-manager/internal/modulelimits"
	"github.com/Blazeeers/bypass-manager/internal/modulestore"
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
  help                             эта справка (также -h, --help)

Состояние и диагностика:
  version                          локальная сборка (без сети и профиля)
  status -data-dir <каталог>       данные сервера: hello + health (JSON в stdout)
  doctor -data-dir <каталог>       read-only проверка готовности: core.health + state.get
    -timeout <предел>              по умолчанию 5s
  state -data-dir <каталог>        состояние профиля: state.get
  routing -data-dir <каталог>      снимок маршрутизации: routing.state
  routing respond -data-dir <каталог>  подтверждение routing.action_required: routing.respond
    -operation-id <id>             ключ операции (обязательно)
    -action <действие>             allow_once|change_profile|ignore (обязательно)
    -token <токен>                 одноразовый токен (для allow_once и ignore)
    -patch-file <путь>             JSON-объект патча (для change_profile)
    -expected-rev <n>              ожидаемая ревизия конфигурации (для change_profile)
  reachability status -data-dir <каталог>   сводка адаптивной маршрутизации
  reachability explain -data-dir <каталог>  объяснение решения для назначения
    -host <хост> -port <n> -transport tcp|udp [-process <имя>] [-game-port <n>]
  reachability reset -data-dir <каталог>    очистка кеша reachability
    -operation-id <id> [-scope network|all]
  connections list -data-dir <каталог>      активные потоки relay: connections.list
    -limit <n>                     предел (1–500, по умолчанию 100)
  quality nodes -data-dir <каталог>         пассивная сводка качества: quality.nodes
  quality history -data-dir <каталог>       история 10-секундных агрегатов: quality.history
    -node <путь>                   фильтр по узлу/пути (необязательно)
    -limit <n>                     предел (1–500, по умолчанию 100)
  quality test -data-dir <каталог>          диагностическая загрузка: quality.test
    -operation-id <id>             ключ операции (обязательно)
    -action start|status|cancel    действие (по умолчанию start)
    -mode small|extended|full      режим (full — вручную, только с -bytes)
    -target <url>                  ресурс из quality_test_targets (по умолчанию первый)
    -bytes <n>                     объём тела, байт
  health -data-dir <каталог>       отчёт проб: health.get
    -items <k1,k2,...>             только перечисленные пункты
  health run -data-dir <каталог>   запуск цикла проб: health.run
    -operation-id <id>             ключ операции (обязательно)
    -items <k1,k2,...>             пункты через запятую (необязательно)
  nodes -data-dir <каталог>        каталог узлов: connection.nodes
    -catalog-rev <n>               ожидаемая ревизия каталога (необязательно)
  events -data-dir <каталог>       поток событий (канал events)
    -after-seq <n>                 номер события для возобновления (0 — всё)
    -timeout <предел>              время потока (по умолчанию 10s)
    -count <n>                     остановиться после n событий (0 — до тайм-аута)
  check -data-dir <каталог>        запуск проверок: checks.run
    -operation-id <id>             ключ операции (обязательно)
    -targets <url1,url2,...>       цели http/https (обязательно)
    -timeout <предел>              предел соединения (по умолчанию 35s)

Задания и операции:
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
  explain -data-dir <каталог>      объяснение операции по журналу (read-only)
    -operation-id <id>             ключ операции (обязательно)
    -timeout <предел>              по умолчанию 5s

Настройки и профили:
  settings -data-dir <каталог>     настройки: settings.get
    -keys <k1,k2,...>              только перечисленные ключи
  set -data-dir <каталог>          изменение настроек: settings.patch
    -patch-file <путь>             JSON-объект патча из файла (секреты не
                                   передавать аргументами командной строки)
    -expected-rev <n>              ожидаемая ревизия конфигурации (обязательно)
    -operation-id <id>             ключ операции (обязательно)
  profiles -data-dir <каталог>     список профилей: profiles.list
  apply -data-dir <каталог>        применить профиль: profiles.apply
    -profile-id <id>               идентификатор профиля (обязательно)
    -expected-rev <n>              ожидаемая ревизия конфигурации (обязательно)
    -operation-id <id>             ключ операции (обязательно)

Сеанс и каталог:
  select -data-dir <каталог>       выбор узла: connection.select
    -node-id <id>                  узел каталога (обязательно)
    -expected-rev <n>              ожидаемая ревизия конфигурации (обязательно)
    -catalog-rev <n>               ревизия каталога (обязательно)
    -operation-id <id>             ключ операции (обязательно)
    -mode manual|auto              режим (необязательно)
  start -data-dir <каталог>        запуск сеанса: connection.start
    -expected-rev <n>              ожидаемая ревизия конфигурации (обязательно)
    -operation-id <id>             ключ операции (обязательно)
    -timeout <предел>              по умолчанию 120s (ожидание worker'а)
  stop -data-dir <каталог>         остановка сеанса: connection.stop
    -expected-rev <n>              ожидаемая ревизия конфигурации (обязательно)
    -operation-id <id>             ключ операции (обязательно)
    -timeout <предел>              по умолчанию 120s
  restart -data-dir <каталог>      перезапуск сеанса: connection.restart
    -expected-rev <n>              ожидаемая ревизия конфигурации (обязательно)
    -operation-id <id>             ключ операции (обязательно)
    -timeout <предел>              по умолчанию 120s (ожидание worker'а)
  panic -data-dir <каталог>        аварийная остановка: panic.disable_all
    -operation-id <id>             ключ операции (обязательно)
    -timeout <предел>              по умолчанию 45s
  resume -data-dir <каталог>       возобновление после panic: panic.resume
    -operation-id <id>             ключ операции (обязательно)
    -timeout <предел>              по умолчанию 15s
  elevated -data-dir <каталог>     elevated-операция: system.elevated
    -operation <op>                tun_create|tun_remove|service_start|service_stop (обязательно)
    -name <имя>                    имя TUN-адаптера или службы (обязательно)
    -timeout <предел>              по умолчанию 120s (включая UAC-prompt)
  catalog -data-dir <каталог>      обновление каталога: catalog.update
    -source <путь>                 локальный JSON-файл {rev, nodes} (обязательно)
    -expected-rev <n>              ожидаемая ревизия конфигурации (обязательно)
    -operation-id <id>             ключ операции (обязательно)
    -timeout <предел>              по умолчанию 20s (фоновое задание)
  catalog import -data-dir <каталог>  доверенный импорт пакета каталога сервисов: service_catalog.import
    -file <путь>                   локальный JSON-файл подписанного пакета (обязательно)
    -operation-id <id>             ключ операции (обязательно)
    -expected-rev <n>              ожидаемая ревизия конфигурации (необязательно)
    -timeout <предел>              по умолчанию 10s
  catalog rollback -data-dir <каталог>  откат к предыдущему снимку каталога: service_catalog.import
    -operation-id <id>             ключ операции (обязательно)
    -timeout <предел>              по умолчанию 10s

Защита IPv4 или сетевого пространства Linux (bypass-net):
  guard-arm [-scope namespace] -data-dir DIR -instance ID -operation-id OP

Модули (каталог дополнений, M06; сервисные модули — P2):
  modules                          каталог модулей-дополнений демона
    RPC-режим (-data-dir):         list | get <id> | plan [id] | enable <id> | disable <id>
    жизненный цикл (-data-dir):    runtime-status [id] | runtime-start <id> [профиль] |
                                   runtime-stop <id> | runtime-restart <id> [профиль]
    профили (-data-dir):           profiles-list <id> | profiles-validate <id> <профиль> |
                                   profiles-select <id> <профиль>
    настройки (-data-dir):         settings-get <id> | settings-update <id> <json-патч>
    параметры tg-ws-proxy:         credentials <id> (защищённая выдача владельцу)
    обновлятор (-data-dir):        apply <id> <пакет> <operation_id> | rollback <id> <transaction_id> <operation_id>
    локальный (-modules-dir):      install <пакет> | list | enable <id> | disable <id> |
                                   remove <id> | run <id> | reinstall <id> <пакет> |
                                   cancel <id> | stop <id>
    -background                    для run: запустить в фоне (отдельный владелец), не ждать
    -timeout <предел>              для run: предел времени жизни процесса

Перенос профиля:
  transfer-analyze -data-dir <каталог>  разбор файла без записи: transfer.analyze
    -path <путь>                   файл переноса (обязательно)
    -timeout <предел>              по умолчанию 10s
  transfer-export -data-dir <каталог>   экспорт: transfer.export
    -path <путь>                   файл назначения (обязательно)
    -expected-rev <n>              ожидаемая ревизия конфигурации (обязательно)
    -operation-id <id>             ключ операции (обязательно)
    -include-secrets               явный выбор владельца (секреты в экспорт)
    -timeout <предел>              по умолчанию 10s
  transfer-import -data-dir <каталог>   импорт: transfer.import
    -path <путь>                   файл переноса (обязательно)
    -expected-rev <n>              ожидаемая ревизия конфигурации (обязательно)
    -operation-id <id>             ключ операции (обязательно)
    -sha256 <отпечаток>            отпечаток из анализа (необязательно;
                                   несовпадение — отказ до записи)
    -timeout <предел>              по умолчанию 10s
  transfer-restore -data-dir <каталог>  восстановление: transfer.restore
    -import-id <id>                идентификатор импорта (обязательно)
    -expected-rev <n>              ожидаемая ревизия конфигурации (обязательно)
    -operation-id <id>             ключ операции (обязательно)
    -timeout <предел>              по умолчанию 10s

Обновление (отдельная служба, свой каталог данных):
  updater-status -data-dir <каталог>    состояние: updater.status
    -timeout <предел>              по умолчанию 5s
  updater-check -data-dir <каталог>     проверка доступности: updater.check
    -operation-id <id>             ключ операции (необязательно)
    -timeout <предел>              по умолчанию 15s
  updater-policy -data-dir <каталог>    политика: updater.policy.get
    -set                           записать политику: updater.policy.set
    -policy-file <путь>            JSON-объект политики из файла
    -timeout <предел>              по умолчанию 5s

Флаги большинства команд:
  -data-dir   каталог данных профиля (обязательно)
  -timeout    предел на чтение/запись (по умолчанию 5s)

Результат команд — JSON в stdout; ошибки — в stderr. Секреты не принимаются
в аргументах командной строки: патч настроек и политика обновления — только
через файлы (-patch-file, -policy-file).

Примеры (PowerShell):
  bypass-ctl status -data-dir C:\labs\profile
  bypass-ctl select -data-dir C:\labs\profile -node-id node-a -expected-rev 1 -catalog-rev 1 -operation-id sel-1
  bypass-ctl start -data-dir C:\labs\profile -expected-rev 2 -operation-id start-1
  bypass-ctl events -data-dir C:\labs\profile -timeout 5s -count 3

Примеры (cmd.exe):
  bypass-ctl status -data-dir C:\labs\profile
  bypass-ctl stop -data-dir C:\labs\profile -expected-rev 3 -operation-id stop-1

Коды выхода:
  0  успех
  1  демон не запущен / транспортная ошибка
  2  неверные аргументы
  3  несовместимость версии API
  4  неопределённый ответ (тайм-аут соединения или обрыв после hello)
  5  сервер отклонил метод (BUSY, OPERATION_CONFLICT, INVALID_PARAMS и т.п.)

Тайм-аут отличим от отказа: истечение предела — код 4, отказ сервера — код 5.
Команда events завершается кодом 0 по истечении -timeout; обрыв соединения —
код 1.
`

func main() {
	if len(os.Args) == 6 && os.Args[1] == "module-owner" {
		var lim modulelimits.Limits
		if json.Unmarshal([]byte(os.Args[5]), &lim) != nil || lim.Validate() != nil {
			os.Exit(exitArgs)
		}
		os.Exit(ownModule(os.Args[2], os.Args[3], os.Args[4], os.Stdout, lim))
	}
	if len(os.Args) == 5 && os.Args[1] == "module-owner" {
		os.Exit(ownModule(os.Args[2], os.Args[3], os.Args[4], os.Stdout))
	}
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
	case "guard-arm":
		fs := flag.NewFlagSet("guard-arm", flag.ContinueOnError)
		fs.SetOutput(stderr)
		dir := fs.String("data-dir", "", "profile")
		op := fs.String("operation-id", "", "operation")
		instance := fs.String("instance", "", "guard instance from status")
		scope := fs.String("scope", "", "explicit scope from guard status")
		if fs.Parse(args[1:]) != nil || fs.NArg() != 0 || *dir == "" || *op == "" || *instance == "" {
			return exitArgs
		}
		params := map[string]any{"operation_id": *op, "instance_id": *instance}
		if *scope != "" {
			params["scope"] = *scope
		}
		return callMethod(*dir, 15*time.Second, "guard.arm", params, stdout, stderr)
	case "status":
		return runStatus(args[1:], stdout, stderr)
	case "doctor":
		return runDoctor(args[1:], stdout, stderr)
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
	case "explain":
		return runExplain(args[1:], stdout, stderr)
	case "state":
		return runState(args[1:], stdout, stderr)
	case "routing":
		return runRouting(args[1:], stdout, stderr)
	case "reachability":
		return runReachability(args[1:], stdout, stderr)
	case "connections":
		return runConnections(args[1:], stdout, stderr)
	case "quality":
		return runQuality(args[1:], stdout, stderr)
	case "health":
		return runHealth(args[1:], stdout, stderr)
	case "settings":
		return runSettings(args[1:], stdout, stderr)
	case "set":
		return runSet(args[1:], stdout, stderr)
	case "profiles":
		return runProfiles(args[1:], stdout, stderr)
	case "apply":
		return runApply(args[1:], stdout, stderr)
	case "nodes":
		return runNodes(args[1:], stdout, stderr)
	case "select":
		return runSelect(args[1:], stdout, stderr)
	case "start":
		return runConnectionControl(args[1:], "connection.start", "start", stdout, stderr)
	case "stop":
		return runConnectionControl(args[1:], "connection.stop", "stop", stdout, stderr)
	case "restart":
		return runConnectionControl(args[1:], "connection.restart", "restart", stdout, stderr)
	case "panic":
		return runPanic(args[1:], stdout, stderr)
	case "resume":
		return runResume(args[1:], stdout, stderr)
	case "elevated":
		return runElevated(args[1:], stdout, stderr)
	case "events":
		return runEvents(args[1:], stdout, stderr)
	case "catalog":
		return runCatalogCmd(args[1:], stdout, stderr)
	case "transfer-analyze":
		return runTransferAnalyze(args[1:], stdout, stderr)
	case "transfer-export":
		return runTransferExport(args[1:], stdout, stderr)
	case "transfer-import":
		return runTransferImport(args[1:], stdout, stderr)
	case "transfer-restore":
		return runTransferRestore(args[1:], stdout, stderr)
	case "updater-status":
		return runUpdaterMethod(args[1:], "updater.status", "updater-status", nil, stdout, stderr)
	case "updater-check":
		return runUpdaterCheck(args[1:], stdout, stderr)
	case "updater-policy":
		return runUpdaterPolicy(args[1:], stdout, stderr)
	case "modules":
		return runModules(args[1:], stdout, stderr)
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
func callMethodResult(dataDir string, timeout time.Duration, method string, params map[string]any, stderr io.Writer) (map[string]any, int) {
	c, err := client.Dial(dataDir)
	if err != nil {
		fmt.Fprintf(stderr, "bypass-ctl: демон недоступен: %v\n", err)
		return nil, exitDaemonDown
	}
	defer c.Close()
	if err := c.SetDeadline(time.Now().Add(timeout)); err != nil {
		fmt.Fprintf(stderr, "bypass-ctl: предел соединения: %v\n", err)
		return nil, exitDaemonDown
	}
	if _, perr := c.Hello("bypass-ctl", buildinfo.Version(), protocol.ChannelCommands, c.Token(dataDir)); perr != nil {
		if perr.Kind == protocol.KindAPIIncompatible {
			fmt.Fprintf(stderr, "bypass-ctl: несовместимая версия API: %s\n", perr.Message)
			return nil, exitIncompat
		}
		fmt.Fprintf(stderr, "bypass-ctl: рукопожатие не выполнено: %s\n", perr.Message)
		return nil, exitDaemonDown
	}
	res, perr := c.Call(method, params)
	if perr != nil {
		// Тайм-аут — неопределённый ответ; отказ сервера — отдельный код.
		if client.IsTimeout(perr) {
			fmt.Fprintf(stderr, "bypass-ctl: %s: тайм-аут соединения: %s\n", method, perr.Message)
			return nil, exitIndet
		}
		fmt.Fprintf(stderr, "bypass-ctl: %s: %s\n", method, perr.Message)
		return nil, exitRefused
	}
	return res, exitOK
}

func callMethod(dataDir string, timeout time.Duration, method string, params map[string]any, stdout, stderr io.Writer) int {
	res, code := callMethodResult(dataDir, timeout, method, params, stderr)
	if code != exitOK {
		return code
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

func safeRecString(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	s, _ := m[key].(string)
	return s
}

// publicResultFields — список публичных полей result для метода (A4/INV-005):
// публичный result формируется по списку; системные строки (raw_error) и
// вложенные произвольные объекты не копируются.
var publicResultFields = map[string][]string{
	"connection.start":   {"operation_id", "status", "config_rev", "generation", "observation", "reason_code", "reason", "already"},
	"connection.restart": {"operation_id", "status", "config_rev", "generation", "observation", "reason_code", "reason", "already"},
	"connection.stop":    {"operation_id", "status", "config_rev", "generation", "observation", "reason_code", "reason", "already"},
	"connection.select":  {"operation_id", "node_id", "config_rev", "catalog_rev", "deferred", "previous_node", "applied_node", "pending_node"},
	"profiles.apply":     {"operation_id", "profile_id", "config_rev", "deferred", "previous_profile", "applied_profile", "pending_profile"},
	"settings.patch":     {"operation_id", "config_rev"},
	"panic.disable_all":  {"operation_id", "supervisor", "session", "panic_disabled", "config_rev", "completed", "skipped", "uncertain", "failed"},
	"panic.resume":       {"operation_id", "panic_disabled", "resumed", "already", "supervisor", "config_rev"},
	"checks.run":         {"operation_id", "job_id", "state"},
	"catalog.update":     {"operation_id", "job_id", "state"},
	"jobs.cancel":        {"job_id", "cancel_requested"},
}

// safeReasonMessages — локальный словарь безопасных текстов причин по кодам
// (совпадает с sessionFailureMessage демона). Текст объяснения формируется
// из словаря: произвольная строка reason недоверенной/старой записи в вывод
// не попадает (INV-005).
var safeReasonMessages = map[string]string{
	"WORKER_RESTART_FAILED":    "не удалось перезапустить worker",
	"WORKER_READY_TIMEOUT":     "worker не подтвердил готовность за отведённое время",
	"WORKER_EXIT_BEFORE_READY": "worker вышел до готовности",
	"WORKER_START_CANCELLED":   "запуск отменён остановкой демона",
	"EXECUTOR_START_FAILED":    "исполнитель не подтвердил запуск",
	"EXECUTOR_STOP_FAILED":     "исполнитель не подтвердил остановку",
}

// safeReasonForCode — безопасный текст причины: из словаря по коду; строка
// записи сохраняется только если совпадает со словарём.
func safeReasonForCode(code, reason string) string {
	if reason == "" {
		return ""
	}
	if safeReasonMessages[code] == reason {
		return reason
	}
	return ""
}

// safePublicValue — скаляр или список скаляров; вложенные произвольные
// объекты не копируются.
func safePublicValue(v any) (any, bool) {
	switch t := v.(type) {
	case string, bool, float64, int, int64:
		return t, true
	case []string:
		return t, true
	case []any:
		out := make([]any, 0, len(t))
		for _, item := range t {
			sv, ok := safePublicValue(item)
			if !ok {
				return nil, false
			}
			out = append(out, sv)
		}
		return out, true
	}
	return nil, false
}

// publicResult — публичный result по списку полей метода; для неизвестного
// метода result не копируется (ID, итог и безопасное пояснение). Поле
// reason ограничено словарём кодов: произвольная строка записи не копируется
// (INV-005).
func publicResult(method string, result map[string]any) map[string]any {
	fields, ok := publicResultFields[method]
	if !ok || result == nil {
		return nil
	}
	code := safeRecString(result, "reason_code")
	out := make(map[string]any, len(fields))
	for _, f := range fields {
		if v, exists := result[f]; exists {
			if f == "reason" {
				if s, isStr := v.(string); isStr {
					if safe := safeReasonForCode(code, s); safe != "" {
						out[f] = safe
					}
				}
				continue
			}
			if sv, ok := safePublicValue(v); ok {
				out[f] = sv
			}
		}
	}
	return out
}

// explainOperation — чистое объяснение записи operations.get: что известно,
// что неизвестно и какое безопасное действие предлагать (auto_retry всегда
// false). Публичный result формируется по списку полей метода; в тексты
// попадают только безопасные поля журнала, без сырых ошибок.
func explainOperation(rec map[string]any) map[string]any {
	opID := safeRecString(rec, "operation_id")
	method := safeRecString(rec, "method")
	status := safeRecString(rec, "status")
	result, _ := rec["result"].(map[string]any)
	out := map[string]any{
		"operation_id": opID,
		"status":       status,
		"auto_retry":   false,
	}
	if pub := publicResult(method, result); pub != nil {
		out["result"] = pub
	}
	if method != "" {
		out["method"] = method
	}
	var explanation, next string
	switch status {
	case "", "unknown":
		explanation = "запись операции не найдена (операция могла быть отклонена до журнала)"
		next = "проверьте operation_id, состояние (state.get) и готовность (core.health); автоматический повтор не предлагается"
	case "pending":
		explanation = "итог операции неизвестен: намерение записано, результат не зафиксирован (причина UNKNOWN)"
		next = "сверьте состояние и журнал (operations.get/state.get/core.health); не повторяйте операцию вслепую, автоматический повтор не выполняется"
	case "completed":
		explanation = "операция завершена"
		resultStatus := safeRecString(result, "status")
		switch {
		case method == "connection.start" && resultStatus == "running":
			next = "сеанс запущен; проверьте core.health/readiness.session"
		case method == "connection.stop" && resultStatus == "stopped":
			next = "сеанс остановлен; проверьте state.get"
		case method == "modules.enable" || method == "modules.disable":
			next = "состояние модуля изменено; каталог — modules.list/modules.get, события module.changed/module.failed"
		case method == "updater.modules.apply":
			next = "модуль установлен из пакета; каталог — modules.list/modules.get, события module.changed/module.failed"
		case method == "updater.modules.rollback":
			next = "модуль восстановлен из пакета; каталог — modules.list/modules.get"
		default:
			next = "результат доступен в поле result; при необходимости проверьте state.get/core.health"
		}
	case "failed":
		code := safeRecString(result, "reason_code")
		reason := safeReasonForCode(code, safeRecString(result, "reason"))
		// journal_error/state_error — безопасные категории: сырые строки
		// записи (недоверенные/старые) в вывод не попадают (INV-005).
		journalErr, stateErr := "", ""
		if safeRecString(result, "journal_error") != "" {
			journalErr = "отказ записи журнала"
		}
		if safeRecString(result, "state_error") != "" {
			stateErr = "отказ записи состояния"
		}
		switch code {
		case "WORKER_RESTART_FAILED":
			explanation = "отказ: worker не удалось перезапустить (WORKER_RESTART_FAILED)"
			next = "проверьте worker и core.health; после устранения причины повторите с новым operation_id"
		case "WORKER_READY_TIMEOUT":
			explanation = "отказ: worker не подтвердил Ready за отведённое время (WORKER_READY_TIMEOUT)"
			next = "проверьте worker, core.health и ресурсы; после устранения причины повторите с новым operation_id"
		case "WORKER_EXIT_BEFORE_READY":
			explanation = "отказ: worker вышел до подтверждения готовности (WORKER_EXIT_BEFORE_READY)"
			next = "проверьте worker и core.health; после устранения причины повторите с новым operation_id"
		case "WORKER_START_CANCELLED":
			explanation = "запуск отменён (stop, panic или остановка демона; WORKER_START_CANCELLED)"
			next = "если сеанс нужен, повторите connection.start с новым operation_id"
		case "EXECUTOR_START_FAILED":
			explanation = "исполнитель не подтвердил запуск (EXECUTOR_START_FAILED)"
			next = "проверьте компоненты исполнителя, путь/порт и core.health; затем повторите с новым operation_id"
		case "EXECUTOR_STOP_FAILED":
			explanation = "исполнитель не подтвердил остановку (EXECUTOR_STOP_FAILED)"
			next = "сверьте процесс исполнителя и маркер владельца; не повторяйте connection.stop вслепую"
		case "PANIC_DISABLED":
			explanation = "аварийная остановка активна (PANIC_DISABLED)"
			next = "выполните panic.resume, затем при необходимости повторите команду с новым operation_id"
		case "MODULE_OP_FAILED", "MODULE_INSTALL_FAILED", "MODULE_ROLLBACK_FAILED", "MODULE_ROLLBACK_INVALID_PACKAGE", "MODULE_ID_MISMATCH":
			explanation = "операция с модулем не выполнена (" + code + ")"
			next = "сверьте каталог модулей (modules.list/modules.get) и пакет; после устранения причины повторите с новым operation_id"
		default:
			explanation = "операция завершилась неуспешно; причина неизвестна (reason_code отсутствует)"
			next = "данных недостаточно для безопасного вывода; сверьте state.get/core.health и не повторяйте операцию вслепую"
		}
		if code != "" && reason != "" {
			explanation += ": " + reason
		}
		var details []string
		if journalErr != "" {
			details = append(details, "journal_error: "+journalErr)
		}
		if stateErr != "" {
			details = append(details, "state_error: "+stateErr)
		}
		if len(details) > 0 {
			d := strings.Join(details, "; ")
			if code == "" {
				explanation = "двойной сбой фиксации результата; причина неизвестна (" + d + ")"
			} else {
				explanation = "двойной сбой фиксации результата: " + explanation + " (" + d + ")"
			}
			next = "двойной сбой (" + d + "): сверьте состояние и журнал; повтор с тем же operation_id вернёт OUTCOME_UNKNOWN, новый operation_id — только после сверки"
		}
	default:
		explanation = "неизвестный статус записи операции"
		next = "сверьте состояние и журнал (operations.get/state.get); автоматический повтор не предлагается"
	}
	out["explanation"] = explanation
	out["next_action"] = next
	return out
}

func recBool(m map[string]any, key string) bool {
	if m == nil {
		return false
	}
	v, _ := m[key].(bool)
	return v
}

func recStringSlice(m map[string]any, key string) []string {
	if m == nil {
		return nil
	}
	switch v := m[key].(type) {
	case []string:
		return v
	case []any:
		out := make([]string, 0, len(v))
		for _, item := range v {
			if s, ok := item.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

func recText(v any) string {
	switch t := v.(type) {
	case nil:
		return ""
	case string:
		return t
	default:
		return fmt.Sprint(t)
	}
}

// doctorReport — чистая read-only сводка по core.health и state.get. В отчёт
// попадают только явно перечисленные безопасные поля; data/token/endpoint и
// произвольные поля не копируются.
func doctorReport(health, state map[string]any) map[string]any {
	checks := make([]any, 0, 8)
	add := func(name, status, detail string) {
		checks = append(checks, map[string]any{"name": name, "status": status, "detail": detail})
	}
	healthStatus := safeRecString(health, "status")
	readiness, _ := health["readiness"].(map[string]any)
	session, _ := health["session"].(map[string]any)
	executor, _ := health["executor"].(map[string]any)
	stateData, _ := state["data"].(map[string]any)

	daemonOK := health != nil
	if daemonOK {
		add("daemon", "ok", "core.health получен; health.status="+recText(healthStatus))
	} else {
		add("daemon", "bad", "core.health не получен")
	}

	storageOK := recBool(readiness, "storage")
	if storageOK {
		add("storage", "ok", "readiness.storage=true")
	} else {
		add("storage", "bad", "readiness.storage=false")
	}

	workerOK := recBool(readiness, "worker") || recBool(readiness, "diagnostics_worker")
	if workerOK {
		add("worker", "ok", "readiness.worker=true")
	} else {
		add("worker", "bad", "worker недоступен (readiness.worker=false, diagnostics_worker=false)")
	}

	configOK := recBool(readiness, "config")
	missing := recStringSlice(health, "config_missing")
	if configOK && len(missing) == 0 {
		add("config", "ok", "readiness.config=true")
	} else {
		detail := "readiness.config=" + fmt.Sprint(configOK)
		if len(missing) > 0 {
			detail += "; missing: " + strings.Join(missing, ", ")
		}
		add("config", "bad", detail)
	}

	sessionState := safeRecString(session, "state")
	if sessionState == "" {
		sessionState = "unknown"
	}
	gen := recText(session["generation"])
	if gen == "" {
		gen = "0"
	}
	obs := safeRecString(session, "observation")
	sessionReadiness := recBool(readiness, "session")
	sessionOK := false
	sessionDetail := "session=" + sessionState + " generation=" + gen
	if obs != "" {
		sessionDetail += " observation=" + obs
	}
	if reason := safeRecString(session, "reason"); reason != "" {
		sessionDetail += " reason=" + reason
	}
	switch sessionState {
	case "running":
		sessionOK = sessionReadiness
	case "stopped":
		sessionOK = true
	}
	if !sessionOK {
		sessionDetail += "; readiness.session=" + fmt.Sprint(sessionReadiness)
		add("session", "bad", sessionDetail)
	} else {
		add("session", "ok", sessionDetail)
	}

	execReady := recBool(executor, "ready")
	execPath := safeRecString(executor, "path")
	if execPath == "" {
		execPath = "unknown"
	}
	// M01: suspect/unknown — не безусловный успех: исполнитель готов только
	// при подтверждённом пути (verified). Верхняя семантика health.status
	// (диагностический worker) не изменяется; оценка пути — отдельная.
	execOK := execReady && execPath == "verified"
	execDetail := "executor.ready=" + fmt.Sprint(execReady) + " path=" + execPath
	if reason := safeRecString(executor, "reason"); reason != "" {
		execDetail += " reason=" + reason
	}
	if readiness != nil {
		if hp, ok := readiness["http_path"].(bool); ok {
			execDetail += " readiness.http_path=" + fmt.Sprint(hp)
		}
	}
	if execOK {
		add("executor", "ok", execDetail)
	} else {
		add("executor", "bad", execDetail)
	}

	// M01: отдельная оценка сетевого качества: состояние пути, объяснение
	// и действие для клиента. networkVerdict — вердикт для next_action.
	networkStale := recBool(executor, "path_stale")
	networkVerdict := "na"
	switch {
	case !execReady:
		networkVerdict = "na"
		add("network", "ok", "сетевое качество: исполнитель не готов (сеанс не запущен)")
	case networkStale:
		networkVerdict = "stale"
		add("network", "bad", "сетевое качество: измерение пути устарело — путь не подтверждён до нового результата (сон/смена сети)")
	case execPath == "verified":
		networkVerdict = "verified"
		add("network", "ok", "сетевое качество: путь подтверждён (цели отвечают, критерий данных подтверждён)")
	case execPath == "suspect":
		networkVerdict = "suspect"
		add("network", "bad", "сетевое качество: путь под вопросом — цель недоступна или данные не подтверждены")
	case execPath == "unavailable":
		networkVerdict = "unavailable"
		add("network", "bad", "сетевое качество: путь недоступен — отказ подтверждён")
	default:
		networkVerdict = "unknown"
		add("network", "bad", "сетевое качество: путь не подтверждён ("+execPath+")")
	}

	panicDisabled := recBool(stateData, "panic_disabled")
	if panicDisabled {
		add("panic_disabled", "bad", "panic_disabled=true: аварийная остановка активна")
	} else {
		add("panic_disabled", "ok", "panic_disabled=false")
	}

	// Сверка instance_id и ревизии при наличии: снимки разных экземпляров
	// несогласованны — готовность не определена.
	hid, sid := safeRecString(health, "instance_id"), safeRecString(state, "instance_id")
	instanceMismatch := hid != "" && sid != "" && hid != sid
	if instanceMismatch {
		add("instance", "bad", "instance_id снимков не совпал (health="+hid+", state="+sid+
			"; revision="+recText(state["revision"])+"); готовность не определена, повторите doctor")
	}

	status := "ok"
	switch {
	case !daemonOK:
		status = "degraded"
	case panicDisabled || !storageOK:
		status = "blocked"
	case !workerOK || !configOK || !sessionOK || !execOK || healthStatus != "ok" || instanceMismatch:
		status = "degraded"
	}

	var next string
	switch {
	case panicDisabled:
		next = "выполните bypass-ctl resume с новым operation_id; автоматический повтор не выполняется"
	case instanceMismatch:
		next = "снимки получены от разных экземпляров демона; повторите doctor"
	case !storageOK:
		next = "проверьте хранилище и каталог профиля (права/целостность), затем повторите doctor"
	case !configOK:
		next = "настройте профиль (settings/profiles) и повторите doctor"
	case !workerOK:
		next = "проверьте демон и worker (core.health, процесс/логи), затем повторите doctor"
	case networkVerdict == "stale":
		next = "измерение пути устарело: дождитесь нового измерения наблюдателя или перезапустите сеанс; отказ не подтверждён"
	case networkVerdict == "suspect":
		next = "путь под вопросом: проверьте цели и узел (connection.nodes/connection.select), затем повторите doctor"
	case networkVerdict == "unavailable":
		next = "путь недоступен: отказ подтверждён — проверьте узел и движок, перезапустите сеанс"
	case networkVerdict == "unknown":
		next = "путь не подтверждён: проверьте наблюдателя и цели, затем повторите doctor"
	case !execOK:
		next = "проверьте компоненты исполнителя (Xray/sing-box), путь и сессию, затем повторите doctor"
	case !sessionOK:
		next = "проверьте состояние сеанса (state.get; connection.start/stop) и повторите doctor"
	case status != "ok":
		next = "проверьте детали (core.health/state.get); health.status=" + recText(healthStatus)
	default:
		next = "готовность в порядке; действий не требуется"
	}

	return map[string]any{
		"status":      status,
		"checks":      checks,
		"next_action": next,
		"read_only":   true,
	}
}

// runDoctor — read-only команда: core.health + state.get, без мутаций.
func runDoctor(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("doctor", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dataDir := fs.String("data-dir", "", "каталог данных профиля (обязательно)")
	timeout := fs.Duration("timeout", 5*time.Second, "предел на чтение/запись")
	if err := fs.Parse(args); err != nil {
		return exitArgs
	}
	if *dataDir == "" {
		fmt.Fprintln(stderr, "bypass-ctl doctor: укажите -data-dir")
		return exitArgs
	}
	health, code := callMethodResult(*dataDir, *timeout, "core.health", nil, stderr)
	if code != exitOK {
		return code
	}
	state, code := callMethodResult(*dataDir, *timeout, "state.get", nil, stderr)
	if code != exitOK {
		return code
	}
	// Сверка instance_id: снимки разных экземпляров несогласованны; при
	// смене экземпляра повторить чтение один раз, иначе — неопределённость.
	hid, sid := safeRecString(health, "instance_id"), safeRecString(state, "instance_id")
	if hid != "" && sid != "" && hid != sid {
		health, code = callMethodResult(*dataDir, *timeout, "core.health", nil, stderr)
		if code != exitOK {
			return code
		}
		state, code = callMethodResult(*dataDir, *timeout, "state.get", nil, stderr)
		if code != exitOK {
			return code
		}
	}
	// Каталог модулей — best-effort справочно: недоступность capability не
	// делает doctor несостоятельным и не влияет на статус.
	report := doctorReport(health, state)
	if mods, mcode := callMethodResult(*dataDir, *timeout, "modules.list", nil, io.Discard); mcode == exitOK {
		checks, _ := report["checks"].([]any)
		checks = append(checks, map[string]any{"name": "modules", "status": "ok",
			"detail": "каталог модулей: " + recText(mods["count"]) + " модуль(ей)"})
		report["checks"] = checks
	}

	enc := json.NewEncoder(stdout)
	enc.SetIndent("", "  ")
	if err := enc.Encode(report); err != nil {
		fmt.Fprintf(stderr, "bypass-ctl: вывод JSON: %v\n", err)
		return exitIndet
	}
	return exitOK
}

// runExplain — read-only объяснение операции по operation_id (operations.get).
func runExplain(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("explain", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dataDir := fs.String("data-dir", "", "каталог данных профиля (обязательно)")
	opID := fs.String("operation-id", "", "ключ операции (обязательно)")
	timeout := fs.Duration("timeout", 5*time.Second, "предел на чтение/запись")
	if err := fs.Parse(args); err != nil {
		return exitArgs
	}
	if *dataDir == "" || *opID == "" {
		fmt.Fprintln(stderr, "bypass-ctl explain: укажите -data-dir и -operation-id")
		return exitArgs
	}
	rec, code := callMethodResult(*dataDir, *timeout, "operations.get",
		map[string]any{"operation_id": *opID}, stderr)
	if code != exitOK {
		return code
	}
	enc := json.NewEncoder(stdout)
	enc.SetIndent("", "  ")
	if err := enc.Encode(explainOperation(rec)); err != nil {
		fmt.Fprintf(stderr, "bypass-ctl: вывод JSON: %v\n", err)
		return exitIndet
	}
	return exitOK
}

// QR04: публичное управление до CLI. Команды ниже используют существующие
// методы реестра; мутации требуют ключа операции, секреты не принимаются в
// аргументах (патч и политика — только через файлы).

func runState(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("state", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dataDir := fs.String("data-dir", "", "каталог данных профиля (обязательно)")
	timeout := fs.Duration("timeout", 5*time.Second, "предел на чтение/запись")
	if err := fs.Parse(args); err != nil {
		return exitArgs
	}
	if *dataDir == "" {
		fmt.Fprintln(stderr, "bypass-ctl state: укажите -data-dir")
		return exitArgs
	}
	return callMethod(*dataDir, *timeout, "state.get", nil, stdout, stderr)
}

// runRouting — снимок маршрутизации: routing.state (P0.5.4).
func runRouting(args []string, stdout, stderr io.Writer) int {
	if len(args) > 0 && args[0] == "respond" {
		return runRoutingRespond(args[1:], stdout, stderr)
	}
	fs := flag.NewFlagSet("routing", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dataDir := fs.String("data-dir", "", "каталог данных профиля (обязательно)")
	timeout := fs.Duration("timeout", 5*time.Second, "предел на чтение/запись")
	if err := fs.Parse(args); err != nil || fs.NArg() != 0 {
		return exitArgs
	}
	if *dataDir == "" {
		fmt.Fprintln(stderr, "bypass-ctl routing: укажите -data-dir")
		return exitArgs
	}
	return callMethod(*dataDir, *timeout, "routing.state", nil, stdout, stderr)
}

// parseRoutingRespondArgs разбирает `routing respond` в параметры
// routing.respond; возвращает exitArgs при неверных аргументах до dial.
func parseRoutingRespondArgs(args []string, stderr io.Writer) (string, time.Duration, map[string]any, int) {
	fs := flag.NewFlagSet("routing respond", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dataDir := fs.String("data-dir", "", "каталог данных профиля (обязательно)")
	timeout := fs.Duration("timeout", 5*time.Second, "предел на чтение/запись")
	opID := fs.String("operation-id", "", "ключ операции (обязательно)")
	token := fs.String("token", "", "одноразовый токен из routing.action_required")
	action := fs.String("action", "", "allow_once|change_profile|ignore (обязательно)")
	patchFile := fs.String("patch-file", "", "JSON-объект патча (только change_profile)")
	expectedRev := fs.Int("expected-rev", -1, "ожидаемая ревизия конфигурации (только change_profile)")
	if err := fs.Parse(args); err != nil || fs.NArg() != 0 || *dataDir == "" || *opID == "" || *action == "" {
		fmt.Fprintln(stderr, "bypass-ctl routing respond: укажите -data-dir, -operation-id и -action")
		return "", 0, nil, exitArgs
	}
	switch *action {
	case "allow_once", "ignore":
		if *token == "" || *patchFile != "" || *expectedRev >= 0 {
			fmt.Fprintln(stderr, "bypass-ctl routing respond: для allow_once|ignore нужен -token")
			return "", 0, nil, exitArgs
		}
	case "change_profile":
		if *patchFile == "" || *expectedRev < 0 {
			fmt.Fprintln(stderr, "bypass-ctl routing respond: для change_profile нужны -patch-file и -expected-rev")
			return "", 0, nil, exitArgs
		}
	default:
		fmt.Fprintln(stderr, "bypass-ctl routing respond: -action allow_once|change_profile|ignore")
		return "", 0, nil, exitArgs
	}
	params := map[string]any{"operation_id": *opID, "action": *action}
	if *token != "" {
		params["token"] = *token
	}
	if *action == "change_profile" {
		patch, perr := readJSONObjectFile(*patchFile)
		if perr != "" {
			fmt.Fprintf(stderr, "bypass-ctl routing respond: %s\n", perr)
			return "", 0, nil, exitArgs
		}
		params["patch"] = patch
		params["expected_config_rev"] = json.Number(fmt.Sprint(*expectedRev))
	}
	return *dataDir, *timeout, params, exitOK
}

func runRoutingRespond(args []string, stdout, stderr io.Writer) int {
	dataDir, timeout, params, code := parseRoutingRespondArgs(args, stderr)
	if code != exitOK {
		return code
	}
	return callMethod(dataDir, timeout, "routing.respond", params, stdout, stderr)
}

// runReachability — адаптивная маршрутизация: status | explain | reset.
// Входные адреса в аудит открытым текстом не пишутся (план §7).
func runReachability(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, "bypass-ctl reachability: укажите подкоманду status|explain|reset")
		return exitArgs
	}
	switch args[0] {
	case "status":
		fs := flag.NewFlagSet("reachability status", flag.ContinueOnError)
		fs.SetOutput(stderr)
		dataDir := fs.String("data-dir", "", "каталог данных профиля (обязательно)")
		timeout := fs.Duration("timeout", 5*time.Second, "предел на чтение/запись")
		if err := fs.Parse(args[1:]); err != nil || *dataDir == "" {
			return exitArgs
		}
		return callMethod(*dataDir, *timeout, "reachability.status", nil, stdout, stderr)
	case "explain":
		fs := flag.NewFlagSet("reachability explain", flag.ContinueOnError)
		fs.SetOutput(stderr)
		dataDir := fs.String("data-dir", "", "каталог данных профиля (обязательно)")
		timeout := fs.Duration("timeout", 5*time.Second, "предел на чтение/запись")
		host := fs.String("host", "", "хост назначения (обязательно)")
		port := fs.Int("port", 0, "порт назначения (обязательно)")
		transport := fs.String("transport", "tcp", "транспорт tcp|udp (обязательно)")
		process := fs.String("process", "", "имя процесса (необязательно)")
		gamePort := fs.Int("game-port", 0, "игровой порт (необязательно)")
		if err := fs.Parse(args[1:]); err != nil || *dataDir == "" || *host == "" || *port == 0 {
			fmt.Fprintln(stderr, "bypass-ctl reachability explain: укажите -data-dir, -host и -port")
			return exitArgs
		}
		params := map[string]any{"host": *host, "port": *port, "transport": *transport}
		if *process != "" {
			params["process"] = *process
		}
		if *gamePort != 0 {
			params["game_port"] = *gamePort
		}
		return callMethod(*dataDir, *timeout, "reachability.explain", params, stdout, stderr)
	case "reset":
		fs := flag.NewFlagSet("reachability reset", flag.ContinueOnError)
		fs.SetOutput(stderr)
		dataDir := fs.String("data-dir", "", "каталог данных профиля (обязательно)")
		timeout := fs.Duration("timeout", 5*time.Second, "предел на чтение/запись")
		opID := fs.String("operation-id", "", "ключ операции (обязательно)")
		scope := fs.String("scope", "network", "очистка network|all")
		if err := fs.Parse(args[1:]); err != nil || *dataDir == "" || *opID == "" {
			fmt.Fprintln(stderr, "bypass-ctl reachability reset: укажите -data-dir и -operation-id")
			return exitArgs
		}
		params := map[string]any{"operation_id": *opID, "scope": *scope}
		return callMethod(*dataDir, *timeout, "reachability.reset", params, stdout, stderr)
	}
	fmt.Fprintf(stderr, "bypass-ctl reachability: неизвестная подкоманда %q\n", args[0])
	return exitArgs
}

// runConnections — активные потоки relay: `connections list` (connections.list).
// target маскируется демоном; payload и пути программ не возвращаются.
func runConnections(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 || args[0] != "list" {
		fmt.Fprintln(stderr, "bypass-ctl connections: укажите подкоманду list")
		return exitArgs
	}
	fs := flag.NewFlagSet("connections list", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dataDir := fs.String("data-dir", "", "каталог данных профиля (обязательно)")
	timeout := fs.Duration("timeout", 5*time.Second, "предел на чтение/запись")
	limit := fs.Int("limit", 0, "предел 1..500 (по умолчанию 100)")
	if err := fs.Parse(args[1:]); err != nil || *dataDir == "" || fs.NArg() != 0 {
		fmt.Fprintln(stderr, "bypass-ctl connections list: укажите -data-dir")
		return exitArgs
	}
	limitSet := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "limit" {
			limitSet = true
		}
	})
	var params map[string]any
	if limitSet {
		if *limit < 1 || *limit > 500 {
			fmt.Fprintln(stderr, "bypass-ctl connections list: -limit должен быть 1..500")
			return exitArgs
		}
		params = map[string]any{"limit": *limit}
	}
	return callMethod(*dataDir, *timeout, "connections.list", params, stdout, stderr)
}

// runQuality — пассивная аналитика качества: nodes | history.
func runQuality(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, "bypass-ctl quality: укажите подкоманду nodes|history")
		return exitArgs
	}
	switch args[0] {
	case "nodes":
		fs := flag.NewFlagSet("quality nodes", flag.ContinueOnError)
		fs.SetOutput(stderr)
		dataDir := fs.String("data-dir", "", "каталог данных профиля (обязательно)")
		timeout := fs.Duration("timeout", 5*time.Second, "предел на чтение/запись")
		if err := fs.Parse(args[1:]); err != nil || *dataDir == "" || fs.NArg() != 0 {
			fmt.Fprintln(stderr, "bypass-ctl quality nodes: укажите -data-dir")
			return exitArgs
		}
		return callMethod(*dataDir, *timeout, "quality.nodes", nil, stdout, stderr)
	case "history":
		fs := flag.NewFlagSet("quality history", flag.ContinueOnError)
		fs.SetOutput(stderr)
		dataDir := fs.String("data-dir", "", "каталог данных профиля (обязательно)")
		timeout := fs.Duration("timeout", 5*time.Second, "предел на чтение/запись")
		node := fs.String("node", "", "фильтр по узлу/пути (необязательно)")
		limit := fs.Int("limit", 100, "предел 1..500 (по умолчанию 100)")
		if err := fs.Parse(args[1:]); err != nil || *dataDir == "" || fs.NArg() != 0 {
			fmt.Fprintln(stderr, "bypass-ctl quality history: укажите -data-dir")
			return exitArgs
		}
		if *limit < 1 || *limit > 500 {
			fmt.Fprintln(stderr, "bypass-ctl quality history: -limit должен быть 1..500")
			return exitArgs
		}
		params := map[string]any{"limit": *limit}
		if *node != "" {
			params["node"] = *node
		}
		return callMethod(*dataDir, *timeout, "quality.history", params, stdout, stderr)
	case "test":
		fs := flag.NewFlagSet("quality test", flag.ContinueOnError)
		fs.SetOutput(stderr)
		dataDir := fs.String("data-dir", "", "каталог данных профиля (обязательно)")
		timeout := fs.Duration("timeout", 10*time.Second, "предел на чтение/запись")
		opID := fs.String("operation-id", "", "ключ операции (обязательно)")
		action := fs.String("action", "start", "start|status|cancel")
		mode := fs.String("mode", "", "small|extended|full")
		target := fs.String("target", "", "доверенный тестовый ресурс из quality_test_targets")
		bytesFlag := fs.Int64("bytes", 0, "объём тела, байт")
		if err := fs.Parse(args[1:]); err != nil || *dataDir == "" || *opID == "" || fs.NArg() != 0 {
			fmt.Fprintln(stderr, "bypass-ctl quality test: укажите -data-dir, -operation-id и -action start|status|cancel")
			return exitArgs
		}
		if *action != "start" && *action != "status" && *action != "cancel" {
			fmt.Fprintln(stderr, "bypass-ctl quality test: -action должен быть start|status|cancel")
			return exitArgs
		}
		params := map[string]any{"operation_id": *opID, "action": *action}
		set := map[string]bool{}
		fs.Visit(func(f *flag.Flag) { set[f.Name] = true })
		if set["mode"] {
			if *mode != "small" && *mode != "extended" && *mode != "full" {
				fmt.Fprintln(stderr, "bypass-ctl quality test: -mode должен быть small|extended|full")
				return exitArgs
			}
			params["mode"] = *mode
		}
		if set["target"] {
			params["target"] = *target
		}
		if set["bytes"] {
			if *bytesFlag <= 0 {
				fmt.Fprintln(stderr, "bypass-ctl quality test: -bytes должен быть положительным")
				return exitArgs
			}
			params["bytes"] = *bytesFlag
		}
		return callMethod(*dataDir, *timeout, "quality.test", params, stdout, stderr)
	}
	fmt.Fprintf(stderr, "bypass-ctl quality: неизвестная подкоманда %q\n", args[0])
	return exitArgs
}

// runHealth — отчёт проб: health.get; `health run` — запуск цикла: health.run.
func runHealth(args []string, stdout, stderr io.Writer) int {
	if len(args) > 0 && args[0] == "run" {
		fs := flag.NewFlagSet("health run", flag.ContinueOnError)
		fs.SetOutput(stderr)
		dataDir := fs.String("data-dir", "", "каталог данных профиля (обязательно)")
		timeout := fs.Duration("timeout", 35*time.Second, "предел на чтение/запись")
		opID := fs.String("operation-id", "", "ключ операции (обязательно)")
		items := fs.String("items", "", "пункты через запятую (необязательно)")
		if err := fs.Parse(args[1:]); err != nil {
			return exitArgs
		}
		if *dataDir == "" || *opID == "" {
			fmt.Fprintln(stderr, "bypass-ctl health run: укажите -data-dir и -operation-id")
			return exitArgs
		}
		params := map[string]any{"operation_id": *opID}
		if list := splitList(*items); len(list) > 0 {
			params["items"] = list
		}
		return callMethod(*dataDir, *timeout, "health.run", params, stdout, stderr)
	}
	fs := flag.NewFlagSet("health", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dataDir := fs.String("data-dir", "", "каталог данных профиля (обязательно)")
	timeout := fs.Duration("timeout", 5*time.Second, "предел на чтение/запись")
	items := fs.String("items", "", "только перечисленные пункты через запятую")
	if err := fs.Parse(args); err != nil {
		return exitArgs
	}
	if *dataDir == "" {
		fmt.Fprintln(stderr, "bypass-ctl health: укажите -data-dir")
		return exitArgs
	}
	var params map[string]any
	if list := splitList(*items); len(list) > 0 {
		params = map[string]any{"items": list}
	}
	return callMethod(*dataDir, *timeout, "health.get", params, stdout, stderr)
}

func splitList(csv string) []any {
	out := []any{}
	for _, item := range strings.Split(csv, ",") {
		if item = strings.TrimSpace(item); item != "" {
			out = append(out, item)
		}
	}
	return out
}

func runSettings(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("settings", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dataDir := fs.String("data-dir", "", "каталог данных профиля (обязательно)")
	keys := fs.String("keys", "", "только перечисленные ключи через запятую")
	timeout := fs.Duration("timeout", 5*time.Second, "предел на чтение/запись")
	if err := fs.Parse(args); err != nil {
		return exitArgs
	}
	if *dataDir == "" {
		fmt.Fprintln(stderr, "bypass-ctl settings: укажите -data-dir")
		return exitArgs
	}
	var params map[string]any
	if *keys != "" {
		list := []any{}
		for _, k := range strings.Split(*keys, ",") {
			if k = strings.TrimSpace(k); k != "" {
				list = append(list, k)
			}
		}
		if len(list) == 0 {
			fmt.Fprintln(stderr, "bypass-ctl settings: пустой список ключей")
			return exitArgs
		}
		params = map[string]any{"keys": list}
	}
	return callMethod(*dataDir, *timeout, "settings.get", params, stdout, stderr)
}

func runSet(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("set", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dataDir := fs.String("data-dir", "", "каталог данных профиля (обязательно)")
	patchFile := fs.String("patch-file", "", "JSON-объект патча из файла (обязательно)")
	expectedRev := fs.Int("expected-rev", -1, "ожидаемая ревизия конфигурации (обязательно)")
	opID := fs.String("operation-id", "", "ключ операции (обязательно)")
	timeout := fs.Duration("timeout", 5*time.Second, "предел на чтение/запись")
	if err := fs.Parse(args); err != nil {
		return exitArgs
	}
	if *dataDir == "" || *patchFile == "" || *opID == "" {
		fmt.Fprintln(stderr, "bypass-ctl set: укажите -data-dir, -patch-file и -operation-id")
		return exitArgs
	}
	if fs.NArg() > 0 || *expectedRev < 0 {
		fmt.Fprintln(stderr, "bypass-ctl set: укажите -expected-rev")
		return exitArgs
	}
	patch, perr := readJSONObjectFile(*patchFile)
	if perr != "" {
		fmt.Fprintf(stderr, "bypass-ctl set: %s\n", perr)
		return exitArgs
	}
	return callMethod(*dataDir, *timeout, "settings.patch", map[string]any{
		"operation_id":        *opID,
		"patch":               patch,
		"expected_config_rev": json.Number(fmt.Sprint(*expectedRev)),
	}, stdout, stderr)
}

func runProfiles(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("profiles", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dataDir := fs.String("data-dir", "", "каталог данных профиля (обязательно)")
	timeout := fs.Duration("timeout", 5*time.Second, "предел на чтение/запись")
	if err := fs.Parse(args); err != nil {
		return exitArgs
	}
	if *dataDir == "" {
		fmt.Fprintln(stderr, "bypass-ctl profiles: укажите -data-dir")
		return exitArgs
	}
	return callMethod(*dataDir, *timeout, "profiles.list", nil, stdout, stderr)
}

func runApply(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("apply", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dataDir := fs.String("data-dir", "", "каталог данных профиля (обязательно)")
	profileID := fs.String("profile-id", "", "идентификатор профиля (обязательно)")
	expectedRev := fs.Int("expected-rev", -1, "ожидаемая ревизия конфигурации (обязательно)")
	opID := fs.String("operation-id", "", "ключ операции (обязательно)")
	timeout := fs.Duration("timeout", 5*time.Second, "предел на чтение/запись")
	if err := fs.Parse(args); err != nil {
		return exitArgs
	}
	if *dataDir == "" || *profileID == "" || *opID == "" {
		fmt.Fprintln(stderr, "bypass-ctl apply: укажите -data-dir, -profile-id и -operation-id")
		return exitArgs
	}
	if *expectedRev < 0 {
		fmt.Fprintln(stderr, "bypass-ctl apply: укажите -expected-rev")
		return exitArgs
	}
	return callMethod(*dataDir, *timeout, "profiles.apply", map[string]any{
		"operation_id":        *opID,
		"profile_id":          *profileID,
		"expected_config_rev": json.Number(fmt.Sprint(*expectedRev)),
	}, stdout, stderr)
}

func runNodes(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("nodes", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dataDir := fs.String("data-dir", "", "каталог данных профиля (обязательно)")
	catalogRev := fs.Int("catalog-rev", -1, "ожидаемая ревизия каталога (необязательно)")
	timeout := fs.Duration("timeout", 5*time.Second, "предел на чтение/запись")
	if err := fs.Parse(args); err != nil {
		return exitArgs
	}
	if *dataDir == "" {
		fmt.Fprintln(stderr, "bypass-ctl nodes: укажите -data-dir")
		return exitArgs
	}
	var params map[string]any
	if *catalogRev >= 0 {
		params = map[string]any{"catalog_rev": json.Number(fmt.Sprint(*catalogRev))}
	}
	return callMethod(*dataDir, *timeout, "connection.nodes", params, stdout, stderr)
}

func runSelect(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("select", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dataDir := fs.String("data-dir", "", "каталог данных профиля (обязательно)")
	nodeID := fs.String("node-id", "", "узел каталога (обязательно)")
	expectedRev := fs.Int("expected-rev", -1, "ожидаемая ревизия конфигурации (обязательно)")
	catalogRev := fs.Int("catalog-rev", -1, "ревизия каталога (обязательно)")
	opID := fs.String("operation-id", "", "ключ операции (обязательно)")
	mode := fs.String("mode", "", "режим manual|auto (необязательно)")
	timeout := fs.Duration("timeout", 5*time.Second, "предел на чтение/запись")
	if err := fs.Parse(args); err != nil {
		return exitArgs
	}
	if *dataDir == "" || *nodeID == "" || *opID == "" || *catalogRev < 0 {
		fmt.Fprintln(stderr, "bypass-ctl select: укажите -data-dir, -node-id, -catalog-rev и -operation-id")
		return exitArgs
	}
	if *expectedRev < 0 {
		fmt.Fprintln(stderr, "bypass-ctl select: укажите -expected-rev")
		return exitArgs
	}
	if *mode != "" && *mode != "manual" && *mode != "auto" {
		fmt.Fprintln(stderr, "bypass-ctl select: -mode принимает manual или auto")
		return exitArgs
	}
	params := map[string]any{
		"operation_id":        *opID,
		"expected_config_rev": json.Number(fmt.Sprint(*expectedRev)),
		"catalog_rev":         json.Number(fmt.Sprint(*catalogRev)),
		"node_id":             *nodeID,
	}
	if *mode != "" {
		params["mode"] = *mode
	}
	return callMethod(*dataDir, *timeout, "connection.select", params, stdout, stderr)
}

// runConnectionControl — start/stop/restart сеанса. Предел по умолчанию
// больше 5s: подтверждение запуска ждёт готовности worker'а (до 5s).
func runConnectionControl(args []string, method, name string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	dataDir := fs.String("data-dir", "", "каталог данных профиля (обязательно)")
	expectedRev := fs.Int("expected-rev", -1, "ожидаемая ревизия конфигурации (обязательно)")
	opID := fs.String("operation-id", "", "ключ операции (обязательно)")
	timeout := fs.Duration("timeout", 120*time.Second, "предел на чтение/запись")
	if err := fs.Parse(args); err != nil {
		return exitArgs
	}
	if *dataDir == "" || *opID == "" {
		fmt.Fprintf(stderr, "bypass-ctl %s: укажите -data-dir и -operation-id\n", name)
		return exitArgs
	}
	if *expectedRev < 0 {
		fmt.Fprintf(stderr, "bypass-ctl %s: укажите -expected-rev\n", name)
		return exitArgs
	}
	return callMethod(*dataDir, *timeout, method, map[string]any{
		"operation_id":        *opID,
		"expected_config_rev": json.Number(fmt.Sprint(*expectedRev)),
	}, stdout, stderr)
}

func runPanic(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("panic", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dataDir := fs.String("data-dir", "", "каталог данных профиля (обязательно)")
	opID := fs.String("operation-id", "", "ключ операции (обязательно)")
	timeout := fs.Duration("timeout", 45*time.Second, "предел на чтение/запись")
	if err := fs.Parse(args); err != nil {
		return exitArgs
	}
	if *dataDir == "" || *opID == "" {
		fmt.Fprintln(stderr, "bypass-ctl panic: укажите -data-dir и -operation-id")
		return exitArgs
	}
	return callMethod(*dataDir, *timeout, "panic.disable_all",
		map[string]any{"operation_id": *opID}, stdout, stderr)
}

// runResume — возобновление после аварийной остановки: panic.resume.
func runResume(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("resume", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dataDir := fs.String("data-dir", "", "каталог данных профиля (обязательно)")
	opID := fs.String("operation-id", "", "ключ операции (обязательно)")
	timeout := fs.Duration("timeout", 15*time.Second, "предел на чтение/запись")
	if err := fs.Parse(args); err != nil {
		return exitArgs
	}
	if *dataDir == "" || *opID == "" {
		fmt.Fprintln(stderr, "bypass-ctl resume: укажите -data-dir и -operation-id")
		return exitArgs
	}
	return callMethod(*dataDir, *timeout, "panic.resume",
		map[string]any{"operation_id": *opID}, stdout, stderr)
}

// runElevated — вызов system.elevated (W2): фиксированная elevated-операция
// через помощника (делегирование демоном, UAC-prompt при запуске хэлпера).
// Тайм-аут щедрый: включает согласие владельца в UAC и запуск хэлпера.
func runElevated(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("elevated", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dataDir := fs.String("data-dir", "", "каталог данных профиля (обязательно)")
	operation := fs.String("operation", "", "фиксированная операция (tun_create/tun_remove/service_start/service_stop)")
	name := fs.String("name", "", "имя TUN-адаптера или службы")
	timeout := fs.Duration("timeout", 120*time.Second, "предел на выполнение (включая UAC-prompt)")
	if err := fs.Parse(args); err != nil {
		return exitArgs
	}
	if *dataDir == "" || *operation == "" || *name == "" {
		fmt.Fprintln(stderr, "bypass-ctl elevated: укажите -data-dir, -operation и -name")
		return exitArgs
	}
	return callMethod(*dataDir, *timeout, "system.elevated",
		map[string]any{"operation": *operation, "name": *name}, stdout, stderr)
}

// runEvents — поток событий отдельным соединением (канал events).
// По истечении -timeout код 0; обрыв соединения — код 1.
func runEvents(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("events", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dataDir := fs.String("data-dir", "", "каталог данных профиля (обязательно)")
	stats := fs.Bool("stats", false, "отдельный поток измерений интерфейса")
	afterSeq := fs.Int64("after-seq", 0, "номер события для возобновления (0 — всё из буфера)")
	streamTimeout := fs.Duration("timeout", 10*time.Second, "время потока событий")
	count := fs.Int("count", 0, "остановиться после n событий (0 — до тайм-аута)")
	if err := fs.Parse(args); err != nil {
		return exitArgs
	}
	if *dataDir == "" {
		fmt.Fprintln(stderr, "bypass-ctl events: укажите -data-dir")
		return exitArgs
	}
	subscribe := client.ResumeEvents
	if *stats {
		subscribe = client.ResumeStats
	}
	es, err := subscribe(*dataDir, "", *afterSeq)
	if err != nil {
		fmt.Fprintf(stderr, "bypass-ctl events: %v\n", err)
		return exitDaemonDown
	}
	defer es.Close()
	enc := json.NewEncoder(stdout)
	received := 0
	deadline := time.After(*streamTimeout)
	for {
		select {
		case ev, ok := <-es.Events():
			if !ok {
				if received == 0 {
					fmt.Fprintln(stderr, "bypass-ctl events: соединение событий закрыто")
					return exitDaemonDown
				}
				return exitOK
			}
			if eerr := enc.Encode(ev); eerr != nil {
				fmt.Fprintln(stderr, "bypass-ctl events: вывод JSON")
				return exitIndet
			}
			received++
			if *count > 0 && received >= *count {
				return exitOK
			}
		case <-deadline:
			return exitOK
		}
	}
}

func runCatalog(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("catalog", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dataDir := fs.String("data-dir", "", "каталог данных профиля (обязательно)")
	source := fs.String("source", "", "локальный JSON-файл {rev, nodes} (обязательно)")
	expectedRev := fs.Int("expected-rev", -1, "ожидаемая ревизия конфигурации (обязательно)")
	opID := fs.String("operation-id", "", "ключ операции (обязательно)")
	timeout := fs.Duration("timeout", 20*time.Second, "предел на чтение/запись")
	if err := fs.Parse(args); err != nil {
		return exitArgs
	}
	if *dataDir == "" || *source == "" || *opID == "" {
		fmt.Fprintln(stderr, "bypass-ctl catalog: укажите -data-dir, -source и -operation-id")
		return exitArgs
	}
	if *expectedRev < 0 {
		fmt.Fprintln(stderr, "bypass-ctl catalog: укажите -expected-rev")
		return exitArgs
	}
	return callMethod(*dataDir, *timeout, "catalog.update", map[string]any{
		"operation_id":        *opID,
		"expected_config_rev": json.Number(fmt.Sprint(*expectedRev)),
		"source":              *source,
	}, stdout, stderr)
}

func runTransferAnalyze(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("transfer-analyze", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dataDir := fs.String("data-dir", "", "каталог данных профиля (обязательно)")
	path := fs.String("path", "", "файл переноса (обязательно)")
	timeout := fs.Duration("timeout", 10*time.Second, "предел на чтение/запись")
	if err := fs.Parse(args); err != nil {
		return exitArgs
	}
	if *dataDir == "" || *path == "" {
		fmt.Fprintln(stderr, "bypass-ctl transfer-analyze: укажите -data-dir и -path")
		return exitArgs
	}
	return callMethod(*dataDir, *timeout, "transfer.analyze",
		map[string]any{"path": *path}, stdout, stderr)
}

func runTransferExport(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("transfer-export", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dataDir := fs.String("data-dir", "", "каталог данных профиля (обязательно)")
	path := fs.String("path", "", "файл назначения (обязательно)")
	expectedRev := fs.Int("expected-rev", -1, "ожидаемая ревизия конфигурации (обязательно)")
	opID := fs.String("operation-id", "", "ключ операции (обязательно)")
	includeSecrets := fs.Bool("include-secrets", false, "включить секреты (явный выбор владельца)")
	timeout := fs.Duration("timeout", 10*time.Second, "предел на чтение/запись")
	if err := fs.Parse(args); err != nil {
		return exitArgs
	}
	if *dataDir == "" || *path == "" || *opID == "" {
		fmt.Fprintln(stderr, "bypass-ctl transfer-export: укажите -data-dir, -path и -operation-id")
		return exitArgs
	}
	if *expectedRev < 0 {
		fmt.Fprintln(stderr, "bypass-ctl transfer-export: укажите -expected-rev")
		return exitArgs
	}
	params := map[string]any{
		"operation_id":        *opID,
		"expected_config_rev": json.Number(fmt.Sprint(*expectedRev)),
		"path":                *path,
	}
	if *includeSecrets {
		params["include_secrets"] = true
	}
	return callMethod(*dataDir, *timeout, "transfer.export", params, stdout, stderr)
}

func runTransferImport(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("transfer-import", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dataDir := fs.String("data-dir", "", "каталог данных профиля (обязательно)")
	path := fs.String("path", "", "файл переноса (обязательно)")
	expectedRev := fs.Int("expected-rev", -1, "ожидаемая ревизия конфигурации (обязательно)")
	opID := fs.String("operation-id", "", "ключ операции (обязательно)")
	sha256 := fs.String("sha256", "", "отпечаток файла из анализа (необязательно)")
	timeout := fs.Duration("timeout", 10*time.Second, "предел на чтение/запись")
	if err := fs.Parse(args); err != nil {
		return exitArgs
	}
	if *dataDir == "" || *path == "" || *opID == "" {
		fmt.Fprintln(stderr, "bypass-ctl transfer-import: укажите -data-dir, -path и -operation-id")
		return exitArgs
	}
	if *expectedRev < 0 {
		fmt.Fprintln(stderr, "bypass-ctl transfer-import: укажите -expected-rev")
		return exitArgs
	}
	params := map[string]any{
		"operation_id":        *opID,
		"expected_config_rev": json.Number(fmt.Sprint(*expectedRev)),
		"path":                *path,
	}
	if *sha256 != "" {
		params["sha256"] = *sha256
	}
	return callMethod(*dataDir, *timeout, "transfer.import", params, stdout, stderr)
}

func runTransferRestore(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("transfer-restore", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dataDir := fs.String("data-dir", "", "каталог данных профиля (обязательно)")
	importID := fs.String("import-id", "", "идентификатор импорта (обязательно)")
	expectedRev := fs.Int("expected-rev", -1, "ожидаемая ревизия конфигурации (обязательно)")
	opID := fs.String("operation-id", "", "ключ операции (обязательно)")
	timeout := fs.Duration("timeout", 10*time.Second, "предел на чтение/запись")
	if err := fs.Parse(args); err != nil {
		return exitArgs
	}
	if *dataDir == "" || *importID == "" || *opID == "" {
		fmt.Fprintln(stderr, "bypass-ctl transfer-restore: укажите -data-dir, -import-id и -operation-id")
		return exitArgs
	}
	if *expectedRev < 0 {
		fmt.Fprintln(stderr, "bypass-ctl transfer-restore: укажите -expected-rev")
		return exitArgs
	}
	return callMethod(*dataDir, *timeout, "transfer.restore", map[string]any{
		"operation_id":        *opID,
		"expected_config_rev": json.Number(fmt.Sprint(*expectedRev)),
		"import_id":           *importID,
	}, stdout, stderr)
}

// callUpdaterMethod — метод службы обновления: рукопожатие updater.hello
// (у службы собственный эндпоинт в каталоге данных updater'а).
func callUpdaterMethod(dataDir string, timeout time.Duration, method string, params map[string]any, stdout, stderr io.Writer) int {
	c, err := client.Dial(dataDir)
	if err != nil {
		fmt.Fprintf(stderr, "bypass-ctl: служба обновления недоступна: %v\n", err)
		return exitDaemonDown
	}
	defer c.Close()
	if err := c.SetDeadline(time.Now().Add(timeout)); err != nil {
		fmt.Fprintf(stderr, "bypass-ctl: предел соединения: %v\n", err)
		return exitDaemonDown
	}
	helloParams := map[string]any{
		"client":         "bypass-ctl",
		"client_version": buildinfo.Version(),
		"api_versions":   []any{json.Number(fmt.Sprint(protocol.APIVersion))},
		"required":       []any{},
		"channel":        protocol.ChannelCommands,
	}
	if token := c.Token(dataDir); token != "" {
		helloParams["token"] = token
	}
	if _, perr := c.Call("updater.hello", helloParams); perr != nil {
		if perr.Kind == protocol.KindAPIIncompatible {
			fmt.Fprintf(stderr, "bypass-ctl: несовместимая версия API: %s\n", perr.Message)
			return exitIncompat
		}
		fmt.Fprintf(stderr, "bypass-ctl: рукопожатие службы обновления не выполнено: %s\n", perr.Message)
		return exitDaemonDown
	}
	res, perr := c.Call(method, params)
	if perr != nil {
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

func runUpdaterMethod(args []string, method, name string, params map[string]any, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	dataDir := fs.String("data-dir", "", "каталог данных службы обновления (обязательно)")
	timeout := fs.Duration("timeout", 5*time.Second, "предел на чтение/запись")
	if err := fs.Parse(args); err != nil {
		return exitArgs
	}
	if *dataDir == "" {
		fmt.Fprintf(stderr, "bypass-ctl %s: укажите -data-dir\n", name)
		return exitArgs
	}
	return callUpdaterMethod(*dataDir, *timeout, method, params, stdout, stderr)
}

func runUpdaterCheck(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("updater-check", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dataDir := fs.String("data-dir", "", "каталог данных службы обновления (обязательно)")
	opID := fs.String("operation-id", "", "ключ операции (необязательно)")
	timeout := fs.Duration("timeout", 15*time.Second, "предел на чтение/запись")
	if err := fs.Parse(args); err != nil {
		return exitArgs
	}
	if *dataDir == "" {
		fmt.Fprintln(stderr, "bypass-ctl updater-check: укажите -data-dir")
		return exitArgs
	}
	var params map[string]any
	if *opID != "" {
		params = map[string]any{"operation_id": *opID}
	}
	return callUpdaterMethod(*dataDir, *timeout, "updater.check", params, stdout, stderr)
}

func runUpdaterPolicy(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("updater-policy", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dataDir := fs.String("data-dir", "", "каталог данных службы обновления (обязательно)")
	set := fs.Bool("set", false, "записать политику из файла")
	policyFile := fs.String("policy-file", "", "JSON-объект политики из файла")
	timeout := fs.Duration("timeout", 5*time.Second, "предел на чтение/запись")
	if err := fs.Parse(args); err != nil {
		return exitArgs
	}
	if *dataDir == "" {
		fmt.Fprintln(stderr, "bypass-ctl updater-policy: укажите -data-dir")
		return exitArgs
	}
	if !*set {
		return callUpdaterMethod(*dataDir, *timeout, "updater.policy.get", nil, stdout, stderr)
	}
	if *policyFile == "" {
		fmt.Fprintln(stderr, "bypass-ctl updater-policy -set: укажите -policy-file")
		return exitArgs
	}
	policy, perr := readJSONObjectFile(*policyFile)
	if perr != "" {
		fmt.Fprintf(stderr, "bypass-ctl updater-policy: %s\n", perr)
		return exitArgs
	}
	return callUpdaterMethod(*dataDir, *timeout, "updater.policy.set",
		map[string]any{"policy": policy}, stdout, stderr)
}

// readJSONObjectFile читает JSON-объект из файла. Текст файла не попадает в
// вывод и в аргументы: только объект или ошибка.
func readJSONObjectFile(path string) (map[string]any, string) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, "файл недоступен: " + err.Error()
	}
	var obj map[string]any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&obj); err != nil {
		return nil, "файл не содержит JSON-объект: " + err.Error()
	}
	if obj == nil {
		return nil, "файл не содержит JSON-объект"
	}
	return obj, ""
}

// runModules — локальный реестр модулей (M04.6): install/list/enable/
// disable/remove. Работает с файловым реестром (-modules-dir), без RPC
// демона; установка проверяет манифест и digest файлов (modulestore).
func runModules(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, "bypass-ctl modules: нужна подкоманда (локально -modules-dir: install|list|enable|disable|remove|run|reinstall|cancel|stop; RPC -data-dir: list|get|plan|enable|disable|apply|rollback|runtime-status|runtime-start|runtime-stop|runtime-restart|profiles-list|profiles-validate|profiles-select|settings-get|settings-update|credentials)")
		return exitArgs
	}
	sub := args[0]
	fs := flag.NewFlagSet("modules "+sub, flag.ContinueOnError)
	fs.SetOutput(stderr)
	dir := fs.String("modules-dir", "", "каталог реестра модулей (локальный режим)")
	dataDir := fs.String("data-dir", "", "каталог профиля демона: каталог модулей по RPC демона (list|get|plan|enable|disable|apply|rollback)")
	var limits modulelimits.Limits
	fs.Int64Var(&limits.MaxMemoryBytes, "memory-bytes", 0, "лимит памяти дерева процессов")
	fs.IntVar(&limits.MaxCPUPercent, "cpu-percent", 0, "лимит процессорного времени, 1–100")
	fs.IntVar(&limits.MaxProcesses, "max-processes", 0, "лимит числа процессов")
	bg := fs.Bool("background", false, "для run: запустить в фоне (отдельный владелец), не ждать завершения")
	timeout := fs.Duration("timeout", 0, "для run: предел времени жизни процесса; по превышению процесс останавливается (0 = без предела)")
	if err := fs.Parse(args[1:]); err != nil {
		return exitArgs
	}
	if limits.Validate() != nil || *timeout < 0 || (!limits.Empty() && (sub != "run" || *dataDir != "")) {
		return exitArgs
	}
	if *dataDir != "" {
		return runModulesRPC(*dataDir, sub, fs, stdout, stderr)
	}
	if *dir == "" {
		fmt.Fprintln(stderr, "bypass-ctl modules: обязателен -modules-dir (локально) или -data-dir (RPC демона)")
		return exitArgs
	}
	store := modulestore.New(*dir)
	switch sub {
	case "install":
		if fs.NArg() != 1 {
			fmt.Fprintln(stderr, "bypass-ctl modules install: нужен каталог пакета")
			return exitArgs
		}
		e, err := store.Install(fs.Arg(0))
		if err != nil {
			fmt.Fprintf(stderr, "bypass-ctl modules install: %v\n", err)
			return exitRefused
		}
		fmt.Fprintf(stdout, "установлен %s %s (%s)\n", e.Manifest.ID, e.Manifest.Version, e.State)
		return exitOK
	case "list":
		entries, err := store.List()
		if err != nil {
			fmt.Fprintf(stderr, "bypass-ctl modules list: %v\n", err)
			return exitDaemonDown
		}
		out := make([]map[string]any, 0, len(entries))
		for _, e := range entries {
			out = append(out, map[string]any{"id": e.Manifest.ID, "version": e.Manifest.Version, "state": e.State})
		}
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(out); err != nil {
			fmt.Fprintf(stderr, "bypass-ctl modules list: %v\n", err)
			return exitDaemonDown
		}
		return exitOK
	case "enable", "disable", "remove":
		if fs.NArg() != 1 {
			fmt.Fprintf(stderr, "bypass-ctl modules %s: нужен ID модуля\n", sub)
			return exitArgs
		}
		id := fs.Arg(0)
		var err error
		switch sub {
		case "enable":
			err = store.Enable(id)
		case "disable":
			err = store.Disable(id)
		case "remove":
			err = store.Remove(id)
		}
		if err != nil {
			fmt.Fprintf(stderr, "bypass-ctl modules %s: %v\n", sub, err)
			return exitRefused
		}
		fmt.Fprintf(stdout, "%s %s: ok\n", sub, id)
		return exitOK
	case "run":
		if fs.NArg() != 1 {
			fmt.Fprintln(stderr, "bypass-ctl modules run: нужен ID модуля")
			return exitArgs
		}
		id := fs.Arg(0)
		if *bg {
			return background(store.Dir(), id, *timeout, stdout, stderr, limits)
		}
		release, err := store.Lease(id)
		if err != nil {
			fmt.Fprintln(stderr, "модуль занят или недоступен")
			return exitRefused
		}
		defer release()
		entry, err := store.Runnable(id)
		if err != nil {
			fmt.Fprintln(stderr, err)
			return exitRefused
		}
		entry, err = filepath.Abs(entry)
		if err != nil {
			return exitRefused
		}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		p, err := modulehost.Launch(ctx, modulehost.Spec{Limits: limits, Binary: entry, Dir: filepath.Dir(entry)})
		if err != nil {
			fmt.Fprintf(stderr, "bypass-ctl modules run: %v\n", err)
			return exitDaemonDown
		}
		// M05.1: предел времени жизни процесса — зависание не блокирует;
		// по превышению предела процесс останавливается.
		if *timeout > 0 {
			timer := time.NewTimer(*timeout)
			select {
			case <-p.Done():
				timer.Stop()
			case <-timer.C:
				_ = p.Stop()
				fmt.Fprintf(stderr, "bypass-ctl modules run: %s превысил предел %s, остановлен\n", id, *timeout)
				return exitRefused
			}
		} else {
			<-p.Done()
		}
		if p.Wait() != nil {
			fmt.Fprintln(stderr, "модуль завершился с ошибкой")
			return exitRefused
		}
		fmt.Fprintf(stdout, "run %s: завершено\n", id)
		return exitOK
	case "cancel", "stop":
		if fs.NArg() != 1 {
			fmt.Fprintf(stderr, "bypass-ctl modules %s: нужен ID модуля\n", sub)
			return exitArgs
		}
		id := fs.Arg(0)
		return stopOwned(store.Dir(), id, stdout, stderr)
	case "reinstall":
		if fs.NArg() != 2 {
			fmt.Fprintln(stderr, "bypass-ctl modules reinstall: нужны ID модуля и каталог пакета")
			return exitArgs
		}
		id, pkg := fs.Arg(0), fs.Arg(1)
		e, err := store.Put(pkg, id, true, "")
		if err != nil {
			fmt.Fprintf(stderr, "bypass-ctl modules reinstall: %v\n", err)
			return exitRefused
		}
		fmt.Fprintf(stdout, "переустановлен %s %s (%s)\n", e.Manifest.ID, e.Manifest.Version, e.State)
		return exitOK
	default:
		fmt.Fprintf(stderr, "bypass-ctl modules: неизвестная подкоманда %q\n", sub)
		return exitArgs
	}
}

// runModulesRPC — каталог модулей демона по RPC (-data-dir): list/get/plan/
// enable/disable через публичные modules.* (M06). Локальные операции
// (install/remove/run/reinstall/cancel/stop) требуют -modules-dir.
func runModulesRPC(dataDir, sub string, fs *flag.FlagSet, stdout, stderr io.Writer) int {
	var method string
	var params map[string]any
	switch sub {
	case "apply", "rollback":
		if fs.NArg() != 3 || fs.Arg(0) == "" || fs.Arg(1) == "" || fs.Arg(2) == "" {
			fmt.Fprintln(stderr, "modules apply|rollback -data-dir DIR MODULE_ID KIT_DIR|TRANSACTION_ID OPERATION_ID")
			return exitArgs
		}
		params = map[string]any{"module_id": fs.Arg(0), "operation_id": fs.Arg(2)}
		if sub == "apply" {
			path, err := filepath.Abs(fs.Arg(1))
			if err != nil {
				fmt.Fprintln(stderr, "invalid kit path")
				return exitArgs
			}
			params["kit_dir"] = path
		} else {
			params["transaction_id"] = fs.Arg(1)
		}
		return callUpdaterMethod(dataDir, 30*time.Second, "updater.modules."+sub, params, stdout, stderr)
	case "list":
		method, params = "modules.list", nil
	case "get":
		if fs.NArg() != 1 {
			fmt.Fprintln(stderr, "bypass-ctl modules get: нужен ID модуля")
			return exitArgs
		}
		method, params = "modules.get", map[string]any{"module_id": fs.Arg(0)}
	case "plan":
		method, params = "modules.plan", map[string]any{}
		if fs.NArg() == 1 {
			params["module_id"] = fs.Arg(0)
		}
	case "enable", "disable":
		if fs.NArg() != 1 {
			fmt.Fprintf(stderr, "bypass-ctl modules %s: нужен ID модуля\n", sub)
			return exitArgs
		}
		method = "modules." + sub
		params = map[string]any{
			"operation_id": fmt.Sprintf("ctl-%s-%s-%d", sub, fs.Arg(0), time.Now().UnixNano()),
			"module_id":    fs.Arg(0),
		}
	case "runtime-status":
		method, params = "modules.runtime.status", map[string]any{}
		if fs.NArg() == 1 {
			params["module_id"] = fs.Arg(0)
		}
	case "runtime-start", "runtime-stop", "runtime-restart":
		if fs.NArg() < 1 {
			fmt.Fprintf(stderr, "bypass-ctl modules %s: нужен ID модуля\n", sub)
			return exitArgs
		}
		method = "modules.runtime." + strings.TrimPrefix(sub, "runtime-")
		params = map[string]any{
			"operation_id": fmt.Sprintf("ctl-%s-%s-%d", sub, fs.Arg(0), time.Now().UnixNano()),
			"module_id":    fs.Arg(0),
		}
		if sub == "runtime-start" || sub == "runtime-restart" {
			if fs.NArg() >= 2 && fs.Arg(1) != "" {
				params["profile_id"] = fs.Arg(1)
			}
		}
	case "profiles-list":
		if fs.NArg() != 1 {
			fmt.Fprintln(stderr, "bypass-ctl modules profiles-list: нужен ID модуля")
			return exitArgs
		}
		method, params = "modules.profiles.list", map[string]any{"module_id": fs.Arg(0)}
	case "profiles-validate":
		if fs.NArg() != 2 {
			fmt.Fprintln(stderr, "bypass-ctl modules profiles-validate: нужны ID модуля и ID профиля")
			return exitArgs
		}
		method, params = "modules.profiles.validate", map[string]any{"module_id": fs.Arg(0), "profile_id": fs.Arg(1)}
	case "profiles-select":
		if fs.NArg() != 2 {
			fmt.Fprintln(stderr, "bypass-ctl modules profiles-select: нужны ID модуля и ID профиля")
			return exitArgs
		}
		method, params = "modules.profiles.select", map[string]any{
			"operation_id": fmt.Sprintf("ctl-profiles-select-%s-%d", fs.Arg(0), time.Now().UnixNano()),
			"module_id":    fs.Arg(0),
			"profile_id":   fs.Arg(1),
		}
	case "settings-get":
		if fs.NArg() != 1 {
			fmt.Fprintln(stderr, "bypass-ctl modules settings-get: нужен ID модуля")
			return exitArgs
		}
		method, params = "modules.settings.get", map[string]any{"module_id": fs.Arg(0)}
	case "settings-update":
		if fs.NArg() != 2 {
			fmt.Fprintln(stderr, "bypass-ctl modules settings-update: нужны ID модуля и JSON-патч полей")
			return exitArgs
		}
		var patch map[string]any
		if err := json.Unmarshal([]byte(fs.Arg(1)), &patch); err != nil {
			fmt.Fprintln(stderr, "bypass-ctl modules settings-update: патч — JSON-объект")
			return exitArgs
		}
		method, params = "modules.settings.update", map[string]any{
			"operation_id": fmt.Sprintf("ctl-settings-update-%s-%d", fs.Arg(0), time.Now().UnixNano()),
			"module_id":    fs.Arg(0),
			"patch":        patch,
		}
	case "credentials":
		if fs.NArg() != 1 {
			fmt.Fprintln(stderr, "bypass-ctl modules credentials: нужен ID модуля")
			return exitArgs
		}
		method, params = "modules.credentials.get", map[string]any{"module_id": fs.Arg(0)}
	default:
		fmt.Fprintf(stderr, "bypass-ctl modules: RPC-каталог поддерживает list|get|plan|enable|disable|apply|rollback|runtime-status|runtime-start|runtime-stop|runtime-restart|profiles-list|profiles-validate|profiles-select|settings-get|settings-update|credentials (подкоманда %q — локальный режим, нужен -modules-dir)\n", sub)
		return exitArgs
	}
	res, code := callMethodResult(dataDir, 30*time.Second, method, params, stderr)
	if code != exitOK {
		return code
	}
	enc := json.NewEncoder(stdout)
	enc.SetIndent("", "  ")
	if err := enc.Encode(res); err != nil {
		fmt.Fprintf(stderr, "bypass-ctl modules %s: вывод JSON: %v\n", sub, err)
		return exitIndet
	}
	return exitOK
}
