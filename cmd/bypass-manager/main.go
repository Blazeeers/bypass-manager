// Command bypass-manager запускает локальный демон и дочерний worker.
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/Blazeeers/bypass-manager/internal/buildinfo"
	"github.com/Blazeeers/bypass-manager/internal/daemon"
	"github.com/Blazeeers/bypass-manager/internal/observability"
	"github.com/Blazeeers/bypass-manager/internal/probe"
	"github.com/Blazeeers/bypass-manager/internal/worker"
)

const usageText = `bypass-manager — ядро на Go (сборка разработки).

Использование:
  bypass-manager <команда>

Команды:
  version                     версия и сведения о сборке
  help                        эта справка
  serve -data-dir <каталог> [-components <каталог>] [-managed-engines] [-linux-guard] [-no-path-monitor]   запустить демон (JSON-RPC API v1)
  worker                      внутренняя роль: дочерний процесс диагностики
                              (запускается демоном, не для ручного вызова)
  engine                      внутренняя роль: исполнитель сеанса
                              (запускается демоном, не для ручного вызова)
  helper                      внутренняя роль: повышенный хэлпер W2
                              (запускается демоном через UAC, не для ручного вызова)

Коды выхода:
  0  успех
  2  неверные аргументы
`

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// runServe запускает демон до сигнала остановки.
func runServe(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	fs.SetOutput(stderr)
	components := fs.String("components", "", "каталог внешних движков и nodes.json")
	engineStats := fs.Bool("engine-stats", false, "учитывать байты HTTP-тел встроенного исполнителя")
	requireGuard := fs.Bool("require-namespace-guard", false, "требовать подтверждённую защиту namespace перед запуском")
	guardEnabled := fs.Bool("linux-guard", false, "подключить bypass-net в текущем пространстве сети")
	noMonitor := fs.Bool("no-path-monitor", false, "отключить периодические пробы после запуска")
	allow := fs.String("recommend-nodes", "", "разрешённые ID для пассивных рекомендаций через запятую")
	managed := fs.Bool("managed-engines", false, "только установленные модули движков")
	dataDir := fs.String("data-dir", "", "каталог данных профиля (обязательно)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *dataDir == "" {
		fmt.Fprintln(stderr, "bypass-manager serve: укажите -data-dir")
		return 2
	}
	log := observability.New(stderr)
	// QR07/QR08: исполнитель сеанса и возврат owned-ресурса после аварии
	// подключаются из комплекта (доверенный бинарник, фиксированная роль).
	// R06: reaper сверяется с живым дочерним процессом исполнителя.
	// W2: elevated-исполнитель (делегирование помощнику через UAC) — только
	// Windows; на других ОС nil → system.elevated возвращает FEATURE_UNAVAILABLE.
	exec := newProcessExecutor()
	exec.registry = filepath.Join(*dataDir, "modules")
	if *requireGuard && !*guardEnabled {
		return 2
	}
	exec.guardEnabled = *guardEnabled
	exec.statsEnabled = *engineStats
	exec.requireGuard = *requireGuard
	exec.noMonitor = *noMonitor
	if *allow != "" {
		ids := strings.Split(*allow, ",")
		if len(ids) > 500 || *noMonitor {
			return 2
		}
		exec.advisor.allow = map[string]bool{}
		for _, id := range ids {
			if len(id) == 0 || len(id) > 256 {
				return 2
			}
			exec.advisor.allow[id] = true
		}
	}
	exec.managed = *managed
	if *components != "" {
		dir, err := filepath.Abs(*components)
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 2
		}
		exec.components = dir
	}
	elevated, release := elevatedOpExecutor()
	// Порты эффектов ядра (P0.4.4/P1.2.1): системный прокси — из
	// платформенного адаптера; DPI-обход — адаптер zapret2 (жизненный
	// цикл — modules.runtime.*); остальные порты — P1.x.
	adapters := daemon.Adapters{HealthProber: networkHealthProber{}, SystemProxy: systemProxyPort(), DPI: newZapretWire(*dataDir), Network: netInfoPort(), TrayDir: trayDirPort()}
	// Приватный набор узлов (connection.import.*): каталог -components;
	// флаг не задан — exec.components пуст, демон берёт <dataDir>/core-components.
	adapters.ComponentsDir = exec.components
	// Проверка узлов (connection.node_test, §3.4): тот же каталог движков,
	// что у processExecutor (exec.components, exec.registry, exec.managed).
	adapters.NodeProber = &nodeProber{legacy: exec.components, registry: exec.registry, managed: exec.managed}
	if err := daemon.RunWithAdapters(*dataDir, log, platformProbe(), exec, executorReaper(*dataDir, exec.liveChild), elevated, release, adapters); err != nil {
		fmt.Fprintln(stderr, "bypass-manager serve:", err)
		return 1
	}
	return 0
}

type networkHealthProber struct{}

func (networkHealthProber) Run(ctx context.Context, env daemon.HealthEnv, items []string) []daemon.HealthProbeResult {
	if env.ProxyAddr == "" {
		var skipped []daemon.HealthProbeResult
		for _, id := range items {
			skipped = append(skipped, daemon.HealthProbeResult{ID: id, Path: "none", State: "warn", Detail: "нет подтверждённого сеанса"})
		}
		return skipped
	}
	cfg := probe.Config{
		ProxyAddr:        env.ProxyAddr,
		YouTubeViaProxy:  env.YouTubeViaProxy,
		DiscordViaProxy:  env.DiscordViaProxy,
		TelegramViaProxy: env.TelegramViaProxy,
		DirectAllowed:    env.ProbeDirectAllowed,
		ProxyAllowed:     env.ProbeProxyAllowed,
		HostAllowed:      env.HostAllowed,
		AddressAllowed:   env.AddressAllowed,
	}
	results := probe.Run(ctx, cfg, items)
	out := make([]daemon.HealthProbeResult, 0, len(results))
	for _, result := range results {
		out = append(out, daemon.HealthProbeResult(result))
	}
	return out
}

// run исполняет команду и возвращает код выхода; потоки передаются
// параметрами, чтобы поведение тестировалось без перехвата os.Stdout.
func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, usageText)
		return 2
	}
	switch args[0] {
	case "version":
		fmt.Fprintln(stdout, buildinfo.String())
		return 0
	case "help", "-h", "--help":
		fmt.Fprint(stdout, usageText)
		return 0
	case "serve":
		return runServe(args[1:], stdout, stderr)
	case "worker":
		return runWorker(stdout)
	case "engine":
		return runEngine(args[1:], stdout, stderr)
	case "helper":
		return runHelper(args[1:], stdout, stderr)
	default:
		fmt.Fprintf(stderr, "bypass-manager: неизвестная команда %q\n\n", args[0])
		fmt.Fprint(stderr, usageText)
		return 2
	}
}

// runWorker — worker-роль (карточка C05): типизированная диагностика
// (Q4-R02) over stdin/stdout.
func runWorker(stdout io.Writer) int {
	if err := worker.ServeWorker(os.Stdin, stdout, 1, diagHandler); err != nil {
		fmt.Fprintln(os.Stderr, "bypass-manager worker:", err)
		return 1
	}
	return 0
}
