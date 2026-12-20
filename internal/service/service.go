// Package service — общий контракт сервисных адаптеров модулей (P0).
// Ядро знает только этот интерфейс: обнаружение, проверка профиля,
// подготовка запуска, готовность и диагностика. Параметры конкретного
// поставщика (zapret2, tg-ws-proxy) адаптер инкапсулирует сам.
// Модули-сервисы объявляются в манифесте как KindService; адаптеры не
// подключаются к VPN-движкам и не выполняются в адресном пространстве
// демона (запуск — через internal/modulehost, отдельный процесс).
package service

import (
	"context"

	mod "github.com/Blazeeers/bypass-manager/contracts/modules/v1"
	"github.com/Blazeeers/bypass-manager/internal/modulelimits"
)

// Режимы существования сервиса.
const (
	// ModeExternal — обнаруженная системная установка (чтение без изменений).
	ModeExternal = "external"
	// ModeManaged — пакет, установленный через доверенный механизм ядра.
	ModeManaged = "managed"
	// ModeAbsent — сервис не обнаружен.
	ModeAbsent = "absent"
	// ModeUnknown — состояние установить нельзя (честный отказ, не absent).
	ModeUnknown = "unknown"
)

// Состояния готовности (Readiness.State).
const (
	ReadinessReady       = "ready"
	ReadinessDegraded    = "degraded"
	ReadinessBlocked     = "blocked"
	ReadinessUnavailable = "unavailable"
	ReadinessUnknown     = "unknown"
)

// Detection — результат обнаружения сервиса на хосте.
type Detection struct {
	Mode    string // ModeExternal | ModeManaged | ModeAbsent | ModeUnknown
	Owner   string // кто владеет (external: имя службы/система; managed: id модуля)
	Version string // обнаруженная версия (пусто — неизвестна)
	Reason  string // причина состояния (для ответа клиенту)
	Action  string // возможное действие пользователя (пусто — не требуется)
}

// Profile — запись каталога доверенных профилей сервиса. Все исполняемые
// ресурсы профиля (включая Lua) входят в проверенный состав пакета;
// Checksums — sha256 каждого ресурса относительно корня пакета.
// Args — аргументы движка (allow-list каталога; argv через IPC не принимается).
type Profile struct {
	ID          string              `json:"id"`
	Version     string              `json:"version"`
	EngineGen   int                 `json:"engine_gen"` // поколение движка (1/2)
	OS          string              `json:"os"`
	MinVersion  string              `json:"min_version"`
	MaxVersion  string              `json:"max_version"`
	Resources   []string            `json:"resources"`
	Conflicts   []string            `json:"conflicts"`
	Checksums   map[string]string   `json:"checksums"`
	Args        []string            `json:"args,omitempty"`
	Limits      modulelimits.Limits `json:"limits,omitempty"`
	Description string              `json:"description"`
}

// Validate — схема записи каталога (без обращения к файлам).
func (p Profile) Validate() error {
	if !mod.ValidName(p.ID) {
		return errInvalid("id профиля")
	}
	if !mod.ValidVersion(p.Version) {
		return errInvalid("версия профиля")
	}
	if p.EngineGen < 1 {
		return errInvalid("поколение движка")
	}
	if p.OS != "linux" && p.OS != "windows" {
		return errInvalid("ОС профиля")
	}
	if !mod.ValidVersion(p.MinVersion) || !mod.ValidVersion(p.MaxVersion) {
		return errInvalid("диапазон версий")
	}
	if mod.CompareVersions(p.MinVersion, p.MaxVersion) > 0 {
		return errInvalid("диапазон версий: min > max")
	}
	if len(p.Resources) == 0 {
		return errInvalid("пустой список ресурсов")
	}
	for _, r := range p.Resources {
		if len(p.Checksums[r]) != 64 {
			return errInvalid("ресурс без контрольной суммы: " + r)
		}
	}
	for c := range p.Checksums {
		found := false
		for _, r := range p.Resources {
			if r == c {
				found = true
				break
			}
		}
		if !found {
			return errInvalid("контрольная сумма вне списка ресурсов: " + c)
		}
	}
	return nil
}

// LaunchRequest — запрос подготовки запуска (только ID и типизированные
// параметры; произвольные пути, окружение и argv через IPC не принимаются).
type LaunchRequest struct {
	Mode      string // ModeExternal | ModeManaged
	ProfileID string
	WorkDir   string // приватный рабочий каталог (абсолютный)
}

// LaunchPlan — результат подготовки запуска: что и как запускать.
type LaunchPlan struct {
	Binary string              // точка входа (абсолютный путь)
	Args   []string            // аргументы (только из каталога профилей)
	Env    []string            // минимальное окружение (nil — изолированное)
	Dir    string              // рабочий каталог
	Limits modulelimits.Limits // ресурсные лимиты
	// SecretPipe — если адаптер передаёт секрет приватным каналом, имя
	// pipe-ресурса для передачи в modulehost (пусто — нет секрета).
	SecretPipe string
}

// Readiness — готовность сервиса (отдельно от «процесс жив»).
// Final — вердикт адаптера окончательный (ожидание подтверждения не
// поможет); false — адаптер может подтвердить готовность позже.
type Readiness struct {
	State  string // ReadinessReady | Degraded | Blocked | Unavailable | Unknown
	Reason string
	Action string
	Final  bool
}

// Adapter — контракт сервисного адаптера. Реализации: internal/service/
// zapret2 и internal/service/tgwsproxy. Без I/O в конструкторе; все
// проверки — явные и детерминированные.
type Adapter interface {
	// ID — канонический идентификатор сервиса (совпадает с ID манифеста).
	ID() string
	// Kind — тип модуля в манифесте (KindService).
	Kind() string
	// Detect — обнаружение: external/managed/absent/unknown + владелец.
	Detect(ctx context.Context) Detection
	// Profiles — каталог доверенных профилей (пусто — профилей нет).
	Profiles() []Profile
	// ValidateProfile — проверка профиля до эффектов (каталог + ресурсы).
	ValidateProfile(ctx context.Context, id string) error
	// PrepareLaunch — подготовка запуска: план или явный отказ с причиной.
	PrepareLaunch(ctx context.Context, req LaunchRequest) (*LaunchPlan, error)
	// Readiness — готовность (адаптер подтверждает сам, не по факту PID).
	Readiness(ctx context.Context) Readiness
	// Diagnostics — диагностика без секретов (для status/отладки).
	Diagnostics(ctx context.Context) map[string]any
}

// SecretProvider — адаптер, передающий секрет экземпляру приватным каналом
// (P4: tg-ws-proxy). Значение возвращается один раз и не попадает в обычные
// ответы, журнал и события.
type SecretProvider interface {
	EnsureSecret(ctx context.Context) (string, error)
}

// WorkDirSetter — адаптер, принимающий приватный рабочий каталог экземпляра
// перед проверкой готовности (сигнал готовности в этом каталоге).
type WorkDirSetter interface {
	SetWorkDir(dir string)
}

// CanonicalID — канонический ID сервиса. Явное отображение псевдонимов:
// health-ключ tgwsproxy → канонический tg-ws-proxy (единый ID модуля).
func CanonicalID(id string) string {
	if id == "tgwsproxy" {
		return "tg-ws-proxy"
	}
	return id
}

// KnownIDs — канонические ID сервисных адаптеров ядра.
var KnownIDs = []string{"zapret2", "tg-ws-proxy"}

func errInvalid(field string) error {
	return &InvalidError{Field: field}
}

// InvalidError — некорректная запись каталога/параметра (отказ до эффектов).
type InvalidError struct{ Field string }

func (e *InvalidError) Error() string { return "некорректные данные: " + e.Field }
