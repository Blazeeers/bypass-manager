// Package routing — чистый планировщик маршрутов трафикового ядра
// (QWEN-BYPASS-PLAN P0.6): решение о том, какие сервисы обслуживаются
// через zapret, какие через VPN, и какие действия применить. Чистая
// модель: без ОС, сети и системных часов — время передаётся явно
// (Budgets.NowMS); вход не мутируется. Политика P0 — stream-fallback
// (policy_fallback.go); слои оверрайдов — P1.1; тумблер zapret,
// self-heal и эскалация — P1.3 (policy_zapret/policy_heal/
// policy_escalation, фиксированный порядок вызова в Plan).
package routing

import (
	drouting "github.com/Blazeeers/bypass-manager/internal/domain/routing"
	"github.com/Blazeeers/bypass-manager/internal/domain/servicecatalog"
)

// PathKind — путь, которым сервис обслуживается.
type PathKind string

const (
	PathDirect PathKind = "direct"
	PathZapret PathKind = "zapret"
	PathVPN    PathKind = "vpn"
	PathTgws   PathKind = "tgws"
	PathNone   PathKind = "none"
)

// HealthState — состояние пробы.
type HealthState string

const (
	HOK      HealthState = "ok"
	HWarn    HealthState = "warn"
	HBad     HealthState = "bad"
	HUnknown HealthState = "unknown"
)

// Evidence — измерение, привязанное к пути: проба через VPN не говорит
// о zapret, поэтому путь — часть данных, а не контекст чтения.
type Evidence struct {
	Item  string // "youtube" | "discord" | …
	Path  string // путь, которым мерили: "zapret" | "direct" | "vpn" | …
	State HealthState
	AtMS  int64
	Fresh bool // устаревшее измерение не считается
}

// Services — состояние механизмов на текущий момент.
type Services struct {
	VPN, Zapret, Tgws, Tun, DRoute bool
	VPNNode                        string
	ExecutorPath                   string
}

// Settings — намерения пользователя (настройки маршрутизации).
type Settings struct {
	Mode              string // routing_mode: "blocked"|"all"
	YouTubeViaVPN     bool
	DiscordVia        string // "zapret"|"vpn"
	StreamFallback    bool
	TelegramMode      string // "xray"|"tgws"
	ZapretUserOff     bool
	TunEnabled        bool
	TunSplit          bool // split captures traffic without forcing all groups through VPN
	RouteAuditMinutes int  // route_audit_minutes: период аудита (0 — дефолт 60)
	TgwsManualOff     bool // tgws_manual_off: ручной выключ tg-ws-proxy
}

// Budgets — состояние бюджета планировщика между тактами; хранит
// вызывающая сторона (демон), планировщик только читает.
type Budgets struct {
	NowMS, GraceMS, LastChangeMS, NextAllowedMS int64
	MismatchSinceMS                             int64 // начало гистерезиса (0 — нет расхождения)
	LastAppliedYouTube                          bool  // применённое решение: YouTube через VPN
	LastAppliedDiscord                          bool  // применённое решение: Discord через VPN
	LastUserYouTube                             bool  // намерение пользователя на прошлом такте
	LastUserDiscord                             bool  // намерение пользователя на прошлом такте
	// Groups — состояние групп по стабильному ID каталога; непустая
	// карта заменяет старые поля LastApplied*/LastUser*/MismatchSinceMS
	// (см. compat.go). Пустая — старые поля переводятся адаптером.
	Groups                     GroupStates
	EscalationAttempts         int
	EscalationFailed           []string
	NetworkKey, PrevNetworkKey string
	LastEscalationAtMS         int64 // время последней эскалации (бэкофф)
	LastAuditMS                int64 // время последнего аудита маршрутов
	LastZapretHealMS           int64 // время последней попытки автоподъёма zapret
	LastTgwsHealMS             int64 // время последней попытки перезапуска tgws
}

// Trial — активная проба механизма (P1.2). Во время пробы zapret-
// измерения не считаются: решение по zapret-зависимым группам по
// evidence не меняется.
type Trial struct {
	Active  bool
	UntilMS int64
}

// Input — вход планировщика. Overrides — слои решений (P1.1.1; тумблер
// и эскалация P1.3 читают их наличие); Broken — сломанные сервисы из
// отчёта здоровья (policy.BrokenServices на стороне вызывающего).
type Input struct {
	Settings  Settings
	Services  Services
	Health    []Evidence
	Overrides drouting.Layers
	Broken    []string
	Budgets   Budgets
	Trial     Trial
	// Catalog — эффективный каталог сервисов (доменные группы,
	// ordered_paths, fallback); пустой — встроенный каталог.
	Catalog servicecatalog.Catalog
}

// ActionKind — вид действия, которое демон должен применить.
type ActionKind string

const (
	ActNone            ActionKind = ""
	ActReconfigureXray ActionKind = "reconfigure_xray"
	ActServiceStart    ActionKind = "service_start"   // Target: "zapret"|"tgws"
	ActServiceStop     ActionKind = "service_stop"    // Target: "zapret"|"tgws"
	ActServiceRestart  ActionKind = "service_restart" // Target: "zapret"|"tgws"
	ActSystemProxyOn   ActionKind = "system_proxy_on"
	ActSystemProxyOff  ActionKind = "system_proxy_off"
	ActEnableOverrides ActionKind = "enable_overrides" // Target: "youtube"|"discord"
	ActRemoveOverrides ActionKind = "remove_overrides" // Source
	ActTunStart        ActionKind = "tun_start"
	ActTunStop         ActionKind = "tun_stop"
	ActAuditRoutes     ActionKind = "audit_routes" // запуск задания аудита маршрутов (P1.3)
)

// Action — действие для применения демоном. Group — ID группы
// каталога, к которой относится действие (для reconfigure по
// stream-fallback; несколько групп за такт дают несколько действий).
type Action struct {
	Kind   ActionKind
	Target string
	Source string
	Reason string
	Group  string
}

// Decision — решение планировщика. YouTubeViaVPN/DiscordViaVPN —
// желаемые effective-флаги для BuildConfig; Groups/Reasons — по группам
// ("youtube", "discord", "telegram"); MismatchSinceMS — состояние
// гистерезиса, которое вызывающая сторона сохраняет в бюджет.
type Decision struct {
	YouTubeViaVPN   bool
	DiscordViaVPN   bool
	Groups          map[string]string
	Reasons         map[string]string
	GroupStates     GroupStates
	Actions         []Action
	MismatchSinceMS int64
}

// Plan — чистое решение планировщика. Фиксированный порядок политик:
// stream-fallback → тумблер zapret → self-heal → TUN → эскалация;
// действия складываются в один список (демон применяет оверрайды до
// reconfigure).
func Plan(in Input) Decision {
	in.Catalog = catalogOf(in)
	d := policyStreamFallback(in)
	d.Actions = append(d.Actions, policyZapretToggle(in)...)
	d.Actions = append(d.Actions, policyHeal(in)...)
	d.Actions = append(d.Actions, policyTun(in)...)
	d.Actions = append(d.Actions, policyEscalation(in)...)
	return d
}

func (s Settings) forceVPN() bool { return s.Mode == "all" || s.TunEnabled && !s.TunSplit }
