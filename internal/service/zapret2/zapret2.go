// Package zapret2 — адаптер сервиса zapret2 (P0/P3): обнаружение
// external/managed, каталог доверенных профилей, подготовка запуска,
// готовность и диагностика. Ядро знает только контракт internal/service;
// специфика поставщика (nfqws2/winws2, systemd-юнит, WinDivert) — здесь.
//
// Режимы:
//   - managed — пакет установлен через доверенный механизм ядра
//     (internal/modulestore); запуск разрешён из проверенного слота;
//   - external — обнаруженная система (только чтение): при активной
//     внешней службе второй запуск блокируется, владелец виден.
//
// Чужие unit, таймеры, хуки NetworkManager и сетевые правила не изменяются.
package zapret2

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"

	mod "github.com/Blazeeers/bypass-manager/contracts/modules/v1"
	"github.com/Blazeeers/bypass-manager/internal/modulelimits"
	"github.com/Blazeeers/bypass-manager/internal/modulestore"
	"github.com/Blazeeers/bypass-manager/internal/service"
)

// ID — канонический идентификатор сервиса.
const ID = "zapret2"

// Adapter — адаптер zapret2 для хоста.
type Adapter struct {
	store     *modulestore.Store // реестр модулей ядра (nil — managed не определяется)
	execFn    func(name string, args ...string) (string, error)
	fsRoot    string                          // песочница файловой системы (тесты); "" — реальные пути
	prereqsFn func(ctx context.Context) error // шов тестов платформенных предпосылок
}

// New — адаптер для хоста; store может быть nil (тогда managed не определяется).
func New(store *modulestore.Store) *Adapter {
	return &Adapter{store: store}
}

// SetSeams задаёт швы тестов: команда (nil — реальный exec) и корень ФС
// ("" — реальные пути).
func (a *Adapter) SetSeams(execFn func(name string, args ...string) (string, error), fsRoot string) {
	a.execFn = execFn
	a.fsRoot = fsRoot
}

// SetPrereqSeam задаёт шов тестов платформенных предпосылок (nil — штатная
// проверка: root/NFQUEUE на Linux, WinDivert/права на Windows).
func (a *Adapter) SetPrereqSeam(fn func(ctx context.Context) error) { a.prereqsFn = fn }

func (a *Adapter) run(name string, args ...string) (string, error) {
	if a.execFn != nil {
		return a.execFn(name, args...)
	}
	return runReal(name, args...)
}

func runReal(name string, args ...string) (string, error) {
	out, err := exec.Command(name, args...).Output()
	return string(out), err
}

func (a *Adapter) path(p string) string {
	if a.fsRoot == "" {
		return p
	}
	return filepath.Join(a.fsRoot, filepath.FromSlash(p))
}

// ID — канонический идентификатор.
func (a *Adapter) ID() string { return ID }

// Kind — тип модуля в манифесте.
func (a *Adapter) Kind() string { return mod.KindService }

// Detect — обнаружение сервиса. Managed приоритетнее external: установленный
// пакет — наш; внешний — только чтение. Состояние установить нельзя — unknown.
func (a *Adapter) Detect(ctx context.Context) service.Detection {
	if a.store != nil {
		if e, err := a.store.Get(ID); err == nil {
			return service.Detection{
				Mode:    service.ModeManaged,
				Owner:   "bypass-manager",
				Version: e.Manifest.Version,
				Reason:  "пакет установлен ядром",
			}
		}
	}
	switch runtime.GOOS {
	case "linux":
		return a.detectExternalLinux(ctx)
	case "windows":
		return a.detectExternalWindows(ctx)
	}
	return service.Detection{Mode: service.ModeUnknown, Reason: "платформа " + runtime.GOOS + " не поддерживается"}
}

// Profiles — каталог доверенных профилей (profiles.json в пакете/установке).
// Пустой каталог или отсутствующий файл — честный ответ «профилей нет».
func (a *Adapter) Profiles() []service.Profile {
	dir := a.profilesDir()
	if dir == "" {
		return nil
	}
	raw, err := os.ReadFile(filepath.Join(dir, "profiles.json"))
	if err != nil {
		return nil
	}
	profiles, err := ParseProfiles(raw)
	if err != nil {
		return nil
	}
	return profiles
}

// profilesDir — каталог, где лежит profiles.json: слот managed-пакета или
// каталог внешней установки (Linux: /opt/zapret2).
func (a *Adapter) profilesDir() string {
	if a.store != nil {
		if slot, err := a.store.Slot(ID); err == nil {
			if _, err := os.Lstat(filepath.Join(slot, "profiles.json")); err == nil {
				return slot
			}
		}
	}
	if runtime.GOOS == "linux" {
		dir := a.path("/opt/zapret2")
		if _, err := os.Lstat(filepath.Join(dir, "profiles.json")); err == nil {
			return dir
		}
	}
	return ""
}

// ValidateProfile — проверка профиля до эффектов: каталог + схема + ресурсы.
func (a *Adapter) ValidateProfile(ctx context.Context, id string) error {
	profiles := a.Profiles()
	if len(profiles) == 0 {
		return errors.New("каталог профилей пуст: пакет не установлен или нет profiles.json")
	}
	var found *service.Profile
	for i := range profiles {
		if profiles[i].ID == id {
			found = &profiles[i]
			break
		}
	}
	if found == nil {
		return fmt.Errorf("профиль %q не найден в каталоге", id)
	}
	if err := found.Validate(); err != nil {
		return err
	}
	dir := a.profilesDir()
	if dir == "" {
		return errors.New("каталог пакета недоступен")
	}
	for _, r := range found.Resources {
		if _, err := os.Lstat(filepath.Join(dir, filepath.FromSlash(r))); err != nil {
			return fmt.Errorf("ресурс профиля %q отсутствует в пакете: %s", id, r)
		}
	}
	return nil
}

// PrepareLaunch — подготовка запуска. External — отказ (чужая установка,
// только чтение). Managed — план из проверенного слота с параметрами
// выбранного профиля (аргументы только из каталога, не из IPC).
func (a *Adapter) PrepareLaunch(ctx context.Context, req service.LaunchRequest) (*service.LaunchPlan, error) {
	if req.Mode == service.ModeExternal {
		d := a.Detect(ctx)
		return nil, fmt.Errorf("внешняя установка: запуск запрещён (владелец: %s, состояние: %s)", d.Owner, d.Reason)
	}
	if a.store == nil {
		return nil, errors.New("реестр модулей недоступен")
	}
	entry, err := a.store.Runnable(ID)
	if err != nil {
		return nil, fmt.Errorf("проверенный слот: %w", err)
	}
	args, err := a.profileArgs(req.ProfileID)
	if err != nil {
		return nil, err
	}
	limits, err := a.profileLimits(req.ProfileID)
	if err != nil {
		return nil, err
	}
	if err := a.platformPrereqs(ctx); err != nil {
		return nil, err
	}
	return &service.LaunchPlan{
		Binary: entry,
		Args:   args,
		Dir:    req.WorkDir,
		Limits: limits,
	}, nil
}

// profileArgs — аргументы профиля из каталога (allow-list). Пустой ID —
// запуск без профильных аргументов.
func (a *Adapter) profileArgs(id string) ([]string, error) {
	if id == "" {
		return nil, nil
	}
	for _, p := range a.Profiles() {
		if p.ID == id {
			if p.EngineGen != 2 {
				return nil, fmt.Errorf("профиль %q: поколение движка %d, ожидается 2 (zapret2)", id, p.EngineGen)
			}
			return append([]string(nil), p.Args...), nil
		}
	}
	return nil, fmt.Errorf("профиль %q не найден в каталоге", id)
}

// profileLimits — ресурсные лимиты профиля (нулевые — без ограничения).
func (a *Adapter) profileLimits(id string) (modulelimits.Limits, error) {
	if id == "" {
		return modulelimits.Limits{}, nil
	}
	for _, p := range a.Profiles() {
		if p.ID == id {
			if err := p.Limits.Validate(); err != nil {
				return modulelimits.Limits{}, err
			}
			return p.Limits, nil
		}
	}
	return modulelimits.Limits{}, fmt.Errorf("профиль %q не найден в каталоге", id)
}

// platformPrereqs — платформенные предпосылки managed-запуска (отказ до
// запуска, не ложный успех).
func (a *Adapter) platformPrereqs(ctx context.Context) error {
	if a.prereqsFn != nil {
		return a.prereqsFn(ctx)
	}
	switch runtime.GOOS {
	case "linux":
		return a.linuxPrereqs(ctx)
	case "windows":
		return a.windowsPrereqs(ctx)
	}
	return fmt.Errorf("платформа %s не поддерживается", runtime.GOOS)
}

// Readiness — готовность сервиса. «Процесс жив» ≠ готовность: требуется
// подтверждение адаптера. Внешняя служба — unavailable (не наше управление).
func (a *Adapter) Readiness(ctx context.Context) service.Readiness {
	d := a.Detect(ctx)
	switch d.Mode {
	case service.ModeManaged:
		return a.managedReadiness(ctx)
	case service.ModeExternal:
		return service.Readiness{
			State:  service.ReadinessUnavailable,
			Reason: "внешняя служба: " + d.Reason,
			Action: "установите управляемый пакет zapret2, если нужно управление ядром",
		}
	case service.ModeAbsent:
		return service.Readiness{
			State:  service.ReadinessUnavailable,
			Reason: "сервис не обнаружен",
			Action: "установите пакет zapret2 через updater",
		}
	}
	return service.Readiness{State: service.ReadinessUnknown, Reason: "состояние не установлено: " + d.Reason}
}

// managedReadiness — готовность managed-экземпляра. Вызывается рантаймом
// демона при живом процессе: точка входа проверена, профиль выбран.
// Глубокое подтверждение интеграции (перехват трафика) сервисом не заявляется —
// честный degraded, не ложный ready.
func (a *Adapter) managedReadiness(ctx context.Context) service.Readiness {
	entry, err := a.store.Runnable(ID)
	if err != nil {
		return service.Readiness{State: service.ReadinessDegraded, Final: true, Reason: "проверенный слот недоступен: " + err.Error()}
	}
	if _, err := os.Lstat(entry); err != nil {
		return service.Readiness{State: service.ReadinessDegraded, Final: true, Reason: "точка входа отсутствует: " + err.Error()}
	}
	if err := a.platformPrereqs(ctx); err != nil {
		return service.Readiness{State: service.ReadinessBlocked, Final: true, Reason: err.Error()}
	}
	return service.Readiness{
		State:  service.ReadinessDegraded,
		Final:  true,
		Reason: "процесс жив и профиль проверен; подтверждение перехвата трафика сервисом не заявляется",
	}
}

// Diagnostics — диагностика без секретов.
func (a *Adapter) Diagnostics(ctx context.Context) map[string]any {
	d := a.Detect(ctx)
	out := map[string]any{
		"id":       ID,
		"mode":     d.Mode,
		"owner":    d.Owner,
		"version":  d.Version,
		"reason":   d.Reason,
		"platform": runtime.GOOS + "/" + runtime.GOARCH,
	}
	ids := []string{}
	for _, p := range a.Profiles() {
		ids = append(ids, p.ID)
	}
	out["profiles"] = ids
	return out
}

// profilesFile — формат profiles.json в пакете.
type profilesFile struct {
	Schema   int               `json:"schema"`
	Profiles []service.Profile `json:"profiles"`
}

// ParseProfiles — разбор и валидация profiles.json (схема 1).
func ParseProfiles(raw []byte) ([]service.Profile, error) {
	var p profilesFile
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, fmt.Errorf("profiles.json: %w", err)
	}
	if p.Schema != 1 {
		return nil, fmt.Errorf("profiles.json: неподдерживаемая схема %d", p.Schema)
	}
	out := make([]service.Profile, 0, len(p.Profiles))
	for _, pr := range p.Profiles {
		if err := pr.Validate(); err != nil {
			return nil, err
		}
		out = append(out, pr)
	}
	return out, nil
}

// winwsHostArch — разрядность хоста для сверки сборки winws2.
func winwsHostArch() string { return runtime.GOARCH }
