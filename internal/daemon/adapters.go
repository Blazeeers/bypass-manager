package daemon

import (
	"context"

	"github.com/Blazeeers/bypass-manager/internal/domain/routing"
)

// Adapters — набор ОС-адаптеров для ядра (P0.4.3, §3.5): передаётся из cmd
// при запуске; пустые поля — соответствующий эффект не применяется.
// Портируемые типы — без ОС-имён (реализации — cmd/платформа).
type Adapters struct {
	SystemProxy  SystemProxyPort
	HealthProber HealthProber
	DPI          DPIController
	Tgws         TgwsController
	DRoute       DRouteController
	Network      NetworkDetector
	// TrayDir — шов каталога настроек Tray (P1.6.2): cmd связывает на
	// Windows (%APPDATA%\bypass-tray); nil — импорт Tray недоступен.
	TrayDir func() (string, error)
	// ComponentsDir — каталог компонентов (-components): приватный набор
	// узлов (nodes.json) для connection.import.*; пусто — <dataDir>/core-components.
	ComponentsDir string
	// NodeProber — выполнение проверок узлов (connection.node_test, §3.4);
	// nil — метод отвечает FEATURE_UNAVAILABLE.
	NodeProber NodeProber
}

// ---- порты механизмов (§3.5; реализации — P0.5/P1.2/P1.5) ----

// HealthEnv — окружение проб: адрес локального прокси и эффективные
// флаги маршрутизации потоковых сервисов.
type HealthEnv struct {
	ProxyAddr        string
	YouTubeViaProxy  bool
	DiscordViaProxy  bool
	TelegramViaProxy bool
	// ViaProxyByGroup — путь пробы каждой stream-группы каталога:
	// true — измерение идёт через локальный прокси (VPN-путь группы).
	ViaProxyByGroup map[string]bool
	// ProbeDirectAllowed/ProbeProxyAllowed — эффективные разрешения путей
	// для каждой встроенной/каталожной пробы по реальным целевым хостам.
	ProbeDirectAllowed map[string]bool
	ProbeProxyAllowed  map[string]bool
	// HostAllowed authorizes follow-up/redirect/media hosts for probe path.
	HostAllowed func(host string, viaProxy bool) bool
	// AddressAllowed authorizes resolved numeric addresses in hostname context.
	AddressAllowed func(host, addr string, viaProxy bool) bool
}

// HealthProbeResult — результат одной пробы.
type HealthProbeResult struct {
	ID     string
	Path   string
	State  string
	Detail string
	MS     int
	AtMS   int64
}

// HealthProber — пробы доступности (internal/probe, P0.5).
type HealthProber interface {
	Run(ctx context.Context, env HealthEnv, items []string) []HealthProbeResult
}

// DPIState — состояние DPI-обхода (zapret).
type DPIState struct {
	Observed string
	Core     string
	Strategy string
	UserOff  bool
}

// DPIController — управление DPI-обходом (P1.2).
type DPIController interface {
	Status(ctx context.Context) DPIState
	Start(ctx context.Context) error
	Stop(ctx context.Context) error
	Restart(ctx context.Context) error
	Strategies(ctx context.Context) ([]string, error)
	SetStrategy(ctx context.Context, name string) error
	LaunchTrial(ctx context.Context, name string) (stop func(), err error)
}

// TgwsState — состояние tg-ws-proxy.
type TgwsState struct {
	Observed string
	Endpoint string
}

// TgwsController — управление tg-ws-proxy (P1.5).
type TgwsController interface {
	Status(ctx context.Context) TgwsState
	Start(ctx context.Context) error
	Stop(ctx context.Context) error
	Restart(ctx context.Context) error
}

// DRouteState — состояние droute.
type DRouteState struct {
	Observed string
}

// DRouteController — управление droute.
type DRouteController interface {
	Status(ctx context.Context) DRouteState
	Install(ctx context.Context) error
	Uninstall(ctx context.Context) error
}

// NetworkDetector — текущая сеть (SSID, шлюз, MAC шлюза); nil — сеть
// неизвестна (P1.2.2; реализации — cmd/платформа).
type NetworkDetector interface {
	Current(ctx context.Context) (ssid, gateway, mac string)
}

// NetworkSnapshotDetector — расширенный детектор сети (P1 §5): снимок
// исходной сети — маршруты по умолчанию (v4/v6) с индексом интерфейса,
// адреса и DNS, без собственного TUN (bypass-tun-*). Реализуется
// платформенными детекторами cmd; простой NetworkDetector остаётся
// совместимым (ключ по SSID/шлюзу/MAC).
type NetworkSnapshotDetector interface {
	Snapshot(ctx context.Context) routing.NetworkSnapshot
}

// NetworkEventSource — источник событий ОС о смене маршрутов/адресов
// (P1 §5). Watch возвращает канал уведомлений (закрывается при отмене ctx);
// nil — события недоступны, остаётся резервный опрос.
type NetworkEventSource interface {
	Watch(ctx context.Context) <-chan struct{}
}
