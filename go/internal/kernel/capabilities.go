// Capabilities и согласование hello (карточка G02): статические возможности
// сборки от рантайм-готовности модуля; неизвестная и недоступная возможности
// различимы; устаревший клиент получает объяснимый отказ.
package kernel

import (
	"github.com/Blazeeers/bypass-manager/go/internal/protocol"
)

// HelloParams — параметры рукопожатия клиента (core.hello).
type HelloParams struct {
	Client        string
	ClientVersion string
	APIVersions   []int
	Required      []string
	Channel       string
	Token         string
}

// HelloResult — результат рукопожатия: согласованная версия, возможности,
// отсутствие обязательных; при отказе — причина (объяснимая).
type HelloResult struct {
	APIVersion   int
	CoreVersion  string
	Capabilities []string
	Missing      []string
	Mode         string // "ready" при успехе
	Rejected     bool
	Reason       string
	Kind         protocol.ErrorKind
}

// NegotiateHello согласует клиента с демоном: список совместимых версий API,
// канал, токен и обязательный набор возможностей. Отсутствие обязательной
// возможности фиксируется в результате (Missing) и ведёт к объяснимому
// отказу (API_INCOMPATIBLE). Статические возможности сборки (availableCaps)
// от рантайм-готовности модуля различимы: availableCaps — то, что объявляет
// реестр сборки; готовность конкретного модуля — за оркестратором.
func NegotiateHello(p HelloParams, availableCaps []string, supportedAPI int, coreVersion, serverToken string) HelloResult {
	// Канал.
	channelOK := false
	for _, c := range protocol.Channels {
		if c == p.Channel {
			channelOK = true
			break
		}
	}
	if !channelOK {
		return HelloResult{Rejected: true, Kind: protocol.KindInvalidParams,
			Reason: "неизвестный канал: " + p.Channel}
	}
	// Токен локального сеанса (если задан у сервера).
	if serverToken != "" && p.Token != serverToken {
		return HelloResult{Rejected: true, Kind: protocol.KindPermissionDenied,
			Reason: "неверный токен локального сеанса"}
	}
	// Совместимость версий API: пересечение клиентских и [1..supportedAPI].
	apiVersion := 0
	for _, v := range p.APIVersions {
		if v >= 1 && v <= supportedAPI && (apiVersion == 0 || v > apiVersion) {
			apiVersion = v
		}
	}
	if apiVersion == 0 {
		return HelloResult{Rejected: true, Kind: protocol.KindAPIIncompatible,
			Reason: "нет общей версии протокола API"}
	}
	// Обязательный набор возможностей.
	avail := map[string]bool{}
	for _, c := range availableCaps {
		avail[c] = true
	}
	var missing []string
	for _, req := range p.Required {
		if !avail[req] {
			missing = append(missing, req)
		}
	}
	if len(missing) > 0 {
		return HelloResult{
			APIVersion: apiVersion, CoreVersion: coreVersion,
			Capabilities: availableCaps, Missing: missing,
			Rejected: true, Kind: protocol.KindAPIIncompatible,
			Reason: "недостающие возможности: " + join(missing),
		}
	}
	return HelloResult{
		APIVersion: apiVersion, CoreVersion: coreVersion,
		Capabilities: availableCaps, Mode: "ready",
	}
}

func join(items []string) string {
	out := ""
	for i, s := range items {
		if i > 0 {
			out += ", "
		}
		out += s
	}
	return out
}
