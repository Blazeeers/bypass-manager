// Package platform — порты ОС и привилегии (карточка H01): таблица
// «ресурс → пользовательский владелец → требуемые права → наблюдение →
// восстановление»; операции чтения/применения/проверки/отмены/восстановления;
// повышенные действия — за отдельным интерфейсом с проверкой инициатора и
// параметров. Реализации: имитатор (контрактные тесты, офлайн) и настоящие
// адаптеры (internal/platform/{windows,linux} — карты H02/H03, приёмка на VM).
//
// Правило: демон остаётся непривилегированным; никаких передачи оболочки,
// произвольных путей или среды клиента; отказ прав — типизированный результат.
package platform

import (
	"errors"
	"fmt"
	"time"
)

// Ресурсы системы (таблица H01): системный прокси, TUN, автозапуск,
// пользовательская служба, компоненты обхода.
const (
	ResourceSystemProxy = "system_proxy"
	ResourceTUN         = "tun"
	ResourceAutostart   = "autostart"
	ResourceService     = "service"
	ResourceBypassComp  = "bypass_component"
)

// ErrPermissionDenied — типизированный отказ прав (не паника, не текст).
var ErrPermissionDenied = errors.New("отказ прав: действие требует повышения")

// ErrForeignResource — ресурс принадлежит другой программе/пользователю:
// не трогаем (правило владения).
var ErrForeignResource = errors.New("ресурс принадлежит другой программе")

// Owner — пользовательский владелец ресурса: сессия (непривилегированно)
// или служба (требует помощника).
type Owner string

const (
	OwnerSession Owner = "session"
	OwnerService Owner = "service"
)

// Privilege — требуемые права ресурса.
type Privilege string

const (
	PrivilegeNone     Privilege = "none"     // без повышения
	PrivilegeElevated Privilege = "elevated" // требует помощника/UAC
)

// Spec — строка таблицы H01: ресурс → владелец → права → наблюдение →
// восстановление.
type Spec struct {
	Resource  string
	Owner     Owner
	Privilege Privilege
	Observe   string // способ независимого наблюдения
	Recover   string // способ восстановления
}

// Table — таблица H01 (детерминированный порядок).
var Table = []Spec{
	{ResourceSystemProxy, OwnerSession, PrivilegeNone, "реестр/конфиг прокси (чтение)", "возврат прежнего значения прокси"},
	{ResourceTUN, OwnerSession, PrivilegeElevated, "список адаптеров/маршрутов", "снятие TUN-адаптера и маршрутов"},
	{ResourceAutostart, OwnerSession, PrivilegeNone, "записи автозапуска", "удаление записи автозапуска"},
	{ResourceService, OwnerService, PrivilegeElevated, "состояние службы", "остановка и снятие службы"},
	{ResourceBypassComp, OwnerSession, PrivilegeNone, "состояние компонента (zapret)", "остановка компонента"},
}

// State — состояние ресурса: вкл/выкл + данные владельца (для сверки
// принадлежности перед остановкой).
type State struct {
	Enabled  bool
	OwnerTag string // метка владельца (программа/профиль)
}

// Result — типизированный итог операции: успех, отказ прав, чужой ресурс.
type Result struct {
	OK       bool
	Denied   bool // отказ прав (ErrPermissionDenied)
	Foreign  bool // чужой ресурс (ErrForeignResource)
	Reason   string
	Previous State // состояние до применения (для восстановления)
}

// Port — порт ресурса: чтение/применение/проверка/отмена/восстановление.
// Apply и Restore — мутации: только с проверкой инициатора (привилегии)
// и принадлежности ресурса.
type Port interface {
	Resource() string
	Read() (State, error)
	Apply(desired State, initiator Initiator) (Result, error)
	Verify() (State, error)
	Cancel(initiator Initiator) (Result, error)
	Restore(previous State, initiator Initiator) (Result, error)
}

// Initiator — инициатор операции: пользовательская сессия или служба.
// Проверка инициатора — часть повышенного интерфейса (H01, шаг 2).
type Initiator struct {
	Owner Owner
	Name  string
}

// CanPerform — может ли инициатор выполнить привилегированное действие:
// только служба (помощник); сессия — нет (типизированный отказ).
func (i Initiator) CanPerform(priv Privilege) error {
	if priv == PrivilegeNone {
		return nil
	}
	if i.Owner == OwnerService {
		return nil
	}
	return ErrPermissionDenied
}

// CheckParams — фиксированные типы параметров: путь/аргумент — только из
// доверенного списка (никакой оболочки, произвольных путей, среды клиента).
func CheckParams(allowed map[string]bool, key, value string) error {
	if !allowed[key] {
		return fmt.Errorf("параметр %q не из доверенного списка", key)
	}
	if value == "" {
		return fmt.Errorf("параметр %q пуст", key)
	}
	return nil
}

// F07: остановка процесса по PID. Время создания процесса может быть
// неизвестно, а PID — потенциально переиспользован; чужой процесс не
// останавливается, неопределённость видна оператору.

// StopDecision — решение об остановке процесса по PID (F07).
type StopDecision int

const (
	StopAllowed   StopDecision = iota // владелец совпал, личность подтверждена
	StopForeign                       // процесс принадлежит другой программе
	StopUncertain                     // личность не подтверждена (PID переиспользован / время неизвестно)
)

// ProcessRef — ссылка на процесс: PID, время создания (если известно) и
// метка владельца.
type ProcessRef struct {
	PID       int
	CreatedAt time.Time
	OwnerTag  string
}

// DecideProcessStop — сверка ожидаемого и фактического процесса перед
// остановкой по PID: чужой владелец — StopForeign; неизвестное время
// создания или несовпадение (PID переиспользован) — StopUncertain.
func DecideProcessStop(want, have ProcessRef) StopDecision {
	if want.OwnerTag == "" || have.OwnerTag == "" {
		return StopUncertain
	}
	if have.OwnerTag != want.OwnerTag {
		return StopForeign
	}
	if want.CreatedAt.IsZero() || have.CreatedAt.IsZero() {
		return StopUncertain
	}
	if !have.CreatedAt.Equal(want.CreatedAt) {
		return StopUncertain
	}
	return StopAllowed
}
