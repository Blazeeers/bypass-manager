// Package automation — единый источник режимов автоматики (manual/profile/
// automatic), явных переключателей, эффективных значений и миграции старых
// настроек (план автоматизации, раздел 4). Чистая доменная логика: только
// стандартная библиотека, без ОС, сети и диска.
package automation

import (
	"errors"
	"fmt"
)

// Version — единственная поддерживаемая версия объекта automation.
const Version = 1

// Пределы пула готовых узлов (раздел 7 плана: по умолчанию 2, максимум 4).
const (
	DefaultPoolMaxReady = 2
	MaxPoolMaxReady     = 4
)

// Preset — базовый режим автоматики.
type Preset string

const (
	PresetManual    Preset = "manual"
	PresetProfile   Preset = "profile"
	PresetAutomatic Preset = "automatic"
)

// Path — путь по умолчанию для неизвестных назначений.
type Path string

const (
	PathDirect Path = "direct"
	PathProxy  Path = "proxy"
	PathBlock  Path = "block"
)

// Budget — бюджет диагностических загрузок (раздел 6 плана).
type Budget string

const (
	BudgetPassive  Budget = "passive"
	BudgetEconomy  Budget = "economy"
	BudgetBalanced Budget = "balanced"
	BudgetExtended Budget = "extended"
)

// Capture — способ перехвата трафика автоматикой. Значение декларативно:
// preset automatic сам по себе не устанавливает драйвер и не меняет
// системный прокси.
type Capture string

const (
	CaptureExisting    Capture = "existing"
	CaptureSystemProxy Capture = "system_proxy"
	CaptureTun         Capture = "tun"
)

// Source — источник итогового значения переключателя. Приоритет по
// возрастанию силы: preset < global < profile < rule < capability < safety.
type Source string

const (
	SourcePreset     Source = "preset"
	SourceGlobal     Source = "global"
	SourceProfile    Source = "profile"
	SourceRule       Source = "rule"
	SourceCapability Source = "capability"
	SourceSafety     Source = "safety"
)

// Switch — имя отдельного переключателя автоматики (имена из матрицы
// раздела 4 плана и примера settings.patch).
type Switch string

const (
	SwitchUseCatalog          Switch = "use_catalog"
	SwitchUnknownDestinations Switch = "unknown_destinations"
	SwitchSelectPath          Switch = "select_path"
	SwitchFallback            Switch = "fallback"
	SwitchSelectNode          Switch = "select_node"
	SwitchSwitchNode          Switch = "switch_node"
	SwitchAskBeforeSwitch     Switch = "ask_before_switch"
	SwitchMultiNode           Switch = "multi_node"
	SwitchSelectStrategy      Switch = "select_strategy"
	SwitchRestoreDirect       Switch = "restore_direct"
	SwitchHealModules         Switch = "heal_modules"
	SwitchPassive             Switch = "passive"
	SwitchGoodput             Switch = "goodput"
	SwitchLatency             Switch = "latency"
	SwitchLoss                Switch = "loss"
	SwitchJitter              Switch = "jitter"
	SwitchActiveChecks        Switch = "active_checks"
	SwitchSpeedConfirm        Switch = "speed_confirm"
	SwitchPreserveFlows       Switch = "preserve_flows"
	SwitchRespectMetered      Switch = "respect_metered"
	SwitchWarnUnavailable     Switch = "warn_unavailable"
	SwitchNotifySwitches      Switch = "notify_switches"
	SwitchForceReconnect      Switch = "force_reconnect"
)

// Значения перечисляемых переключателей.
const (
	UnknownDefaultPath = "default_path"
	UnknownAuto        = "auto"

	ActiveChecksOff        = "off"
	ActiveChecksConfigured = "configured"

	SpeedConfirmOff         = "off"
	SpeedConfirmOnSuspicion = "on_suspicion"
)

// ErrInvalid — структурная ошибка настроек автоматики (неизвестный ключ,
// неверный тип или значение, неподдерживаемая версия).
var ErrInvalid = errors.New("некорректные настройки автоматики")

// ErrConflict — противоречие между явными значениями (preset и override,
// reset_overrides и overrides, legacy-поля и automation.preset).
var ErrConflict = errors.New("конфликт настроек автоматики")

// invalidf — ошибка, совместимая с errors.Is(err, ErrInvalid).
func invalidf(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalid, fmt.Sprintf(format, args...))
}

// conflictf — конфликт, совместимый и с ErrConflict, и с ErrInvalid.
func conflictf(format string, args ...any) error {
	return fmt.Errorf("%w: %w: %s", ErrConflict, ErrInvalid, fmt.Sprintf(format, args...))
}

// Pool — ограниченный пул готовых узлов для автоматического выбора.
type Pool struct {
	Allow    []string `json:"allow"`
	MaxReady int      `json:"max_ready"`
}

// Switches — явные overrides пользователя: имя переключателя → значение
// (bool или строка перечисления).
type Switches map[Switch]any

// Settings — нормализованный объект automation (ключ automation в
// state.Data). reset_overrides здесь не хранится: это команда только для
// ApplyPatch.
type Settings struct {
	Version     int      `json:"version"`
	Preset      Preset   `json:"preset"`
	DefaultPath Path     `json:"default_path"`
	Overrides   Switches `json:"overrides"`
	Budget      Budget   `json:"budget"`
	Pool        Pool     `json:"pool"`
	Capture     Capture  `json:"capture"`
	Custom      bool     `json:"custom"`
}

// State — развёрнутое состояние одного переключателя.
type State struct {
	Desired   any    `json:"desired"`
	Effective any    `json:"effective"`
	Source    Source `json:"source"`
	Reason    string `json:"reason"`
}

// Constraint — значение слоя ограничений и причина (для explain).
type Constraint struct {
	Value  any
	Reason string
}

// Constraints — дополнительные слои, которые сильнее preset и global
// overrides: профиль, правило, доступность механизма и безопасность.
// Пустые/неизвестные ключи и значения неверного типа игнорируются.
type Constraints struct {
	Profile    map[Switch]Constraint
	Rule       map[Switch]Constraint
	Capability map[Switch]Constraint
	Safety     map[Switch]Constraint
}

type switchKind int

const (
	kindBool switchKind = iota
	kindEnum
)

type switchSpec struct {
	name          Switch
	kind          switchKind
	enum          []string
	manual        any
	profile       any
	automatic     any
	manualLocked  bool // preset manual не позволяет включить это глобальным override и правилами
	profileLocked bool // preset profile не позволяет поднять это глобальным override (только профиль/правило)
}

// switchSpecs — матрица раздела 4 плана (все переключатели).
var switchSpecs = []switchSpec{
	// use_catalog: manual выкл, profile выбранные группы (вкл с ограничением
	// области), automatic вкл.
	{name: SwitchUseCatalog, kind: kindBool, manual: false, profile: true, automatic: true, manualLocked: true},
	// unknown_destinations: manual/profile только default_path, automatic auto.
	{name: SwitchUnknownDestinations, kind: kindEnum, enum: []string{UnknownDefaultPath, UnknownAuto},
		manual: UnknownDefaultPath, profile: UnknownDefaultPath, automatic: UnknownAuto,
		manualLocked: true, profileLocked: true},
	// select_path, fallback: manual выкл, profile только правило, automatic вкл.
	{name: SwitchSelectPath, kind: kindBool, manual: false, profile: false, automatic: true, manualLocked: true, profileLocked: true},
	{name: SwitchFallback, kind: kindBool, manual: false, profile: false, automatic: true, manualLocked: true, profileLocked: true},
	// select_node, switch_node: manual выкл, profile только явно разрешённые
	// (слой профиля/правила), automatic вкл.
	{name: SwitchSelectNode, kind: kindBool, manual: false, profile: false, automatic: true, manualLocked: true, profileLocked: true},
	{name: SwitchSwitchNode, kind: kindBool, manual: false, profile: false, automatic: true, manualLocked: true, profileLocked: true},
	// ask_before_switch: подтверждение изменения узла; не задано матрицей —
	// безопасный дефолт true во всех режимах, пользователь может снять.
	{name: SwitchAskBeforeSwitch, kind: kindBool, manual: true, profile: true, automatic: true},
	// multi_node: manual без автоподбора, profile по профилю, automatic вкл.
	{name: SwitchMultiNode, kind: kindBool, manual: false, profile: false, automatic: true, manualLocked: true, profileLocked: true},
	// select_strategy, restore_direct: manual выкл, profile по правилу, automatic вкл.
	{name: SwitchSelectStrategy, kind: kindBool, manual: false, profile: false, automatic: true, manualLocked: true, profileLocked: true},
	{name: SwitchRestoreDirect, kind: kindBool, manual: false, profile: false, automatic: true, manualLocked: true, profileLocked: true},
	// heal_modules: manual выкл, profile по профилю, automatic только
	// разрешённые модули (вкл; область модулей задаёт профиль/каталог).
	{name: SwitchHealModules, kind: kindBool, manual: false, profile: false, automatic: true, manualLocked: true, profileLocked: true},
	// passive, goodput, latency, loss, jitter: в manual независимо (пассивные
	// измерения не дают права на автоматические действия), в profile/automatic вкл.
	{name: SwitchPassive, kind: kindBool, manual: true, profile: true, automatic: true},
	{name: SwitchGoodput, kind: kindBool, manual: true, profile: true, automatic: true},
	{name: SwitchLatency, kind: kindBool, manual: true, profile: true, automatic: true},
	{name: SwitchLoss, kind: kindBool, manual: true, profile: true, automatic: true},
	{name: SwitchJitter, kind: kindBool, manual: true, profile: true, automatic: true},
	// active_checks, speed_confirm: manual выкл, profile только явно
	// разрешённые, automatic configured / on_suspicion.
	{name: SwitchActiveChecks, kind: kindEnum, enum: []string{ActiveChecksOff, ActiveChecksConfigured},
		manual: ActiveChecksOff, profile: ActiveChecksOff, automatic: ActiveChecksConfigured,
		manualLocked: true, profileLocked: true},
	{name: SwitchSpeedConfirm, kind: kindEnum, enum: []string{SpeedConfirmOff, SpeedConfirmOnSuspicion},
		manual: SpeedConfirmOff, profile: SpeedConfirmOff, automatic: SpeedConfirmOnSuspicion,
		manualLocked: true, profileLocked: true},
	// preserve_flows, respect_metered, warn_unavailable: вкл во всех режимах.
	{name: SwitchPreserveFlows, kind: kindBool, manual: true, profile: true, automatic: true},
	{name: SwitchRespectMetered, kind: kindBool, manual: true, profile: true, automatic: true},
	{name: SwitchWarnUnavailable, kind: kindBool, manual: true, profile: true, automatic: true},
	// notify_switches, force_reconnect: выкл во всех режимах.
	{name: SwitchNotifySwitches, kind: kindBool, manual: false, profile: false, automatic: false},
	{name: SwitchForceReconnect, kind: kindBool, manual: false, profile: false, automatic: false, manualLocked: true, profileLocked: true},
}

var switchByName = func() map[Switch]*switchSpec {
	m := make(map[Switch]*switchSpec, len(switchSpecs))
	for i := range switchSpecs {
		m[switchSpecs[i].name] = &switchSpecs[i]
	}
	return m
}()

func (sp *switchSpec) valueFor(p Preset) any {
	switch p {
	case PresetManual:
		return sp.manual
	case PresetProfile:
		return sp.profile
	default:
		return sp.automatic
	}
}

// AllSwitches — все переключатели в порядке матрицы.
func AllSwitches() []Switch {
	out := make([]Switch, 0, len(switchSpecs))
	for _, sp := range switchSpecs {
		out = append(out, sp.name)
	}
	return out
}

// ValidSwitch — имя переключателя известно.
func ValidSwitch(sw Switch) bool {
	_, ok := switchByName[sw]
	return ok
}

// Defaults — конфигурация новой установки: automatic с безопасными
// дефолтами (применяется после явного первичного создания профиля).
// Для старых установок без ключа automation используется FromLegacy/Migrate.
func Defaults() Settings {
	return Settings{
		Version:     Version,
		Preset:      PresetAutomatic,
		DefaultPath: PathDirect,
		Overrides:   Switches{},
		Budget:      BudgetBalanced,
		Pool:        Pool{Allow: []string{}, MaxReady: DefaultPoolMaxReady},
		Capture:     CaptureExisting,
		Custom:      false,
	}
}

// BudgetBytes — лимит диагностических загрузок за скользящий час
// (раздел 6 плана: passive 0, economy 2 МиБ, balanced 10 МиБ, extended 50 МиБ).
func BudgetBytes(b Budget) int64 {
	switch b {
	case BudgetPassive:
		return 0
	case BudgetEconomy:
		return 2 << 20
	case BudgetBalanced:
		return 10 << 20
	case BudgetExtended:
		return 50 << 20
	}
	return 0
}

func validPreset(p Preset) bool {
	return p == PresetManual || p == PresetProfile || p == PresetAutomatic
}

func validPath(p Path) bool {
	return p == PathDirect || p == PathProxy || p == PathBlock
}

func validBudget(b Budget) bool {
	return b == BudgetPassive || b == BudgetEconomy || b == BudgetBalanced || b == BudgetExtended
}

func validCapture(c Capture) bool {
	return c == CaptureExisting || c == CaptureSystemProxy || c == CaptureTun
}

// validateSwitchValue — строгая проверка вида и значения переключателя.
func validateSwitchValue(sw Switch, v any) error {
	sp, ok := switchByName[sw]
	if !ok {
		return invalidf("overrides: неизвестный переключатель %q", sw)
	}
	switch sp.kind {
	case kindBool:
		if _, ok := v.(bool); !ok {
			return invalidf("overrides.%s: требуется bool", sw)
		}
	case kindEnum:
		s, ok := v.(string)
		if !ok {
			return invalidf("overrides.%s: требуется строка", sw)
		}
		found := false
		for _, e := range sp.enum {
			if s == e {
				found = true
				break
			}
		}
		if !found {
			return invalidf("overrides.%s: %q вне %v", sw, s, sp.enum)
		}
	}
	return nil
}

// valuesEqual — сравнение валидированных значений (bool или строка).
func valuesEqual(a, b any) bool {
	switch av := a.(type) {
	case bool:
		bv, ok := b.(bool)
		return ok && av == bv
	case string:
		bv, ok := b.(string)
		return ok && av == bv
	}
	return false
}
