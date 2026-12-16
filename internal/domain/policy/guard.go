package policy

import (
	"sort"
	"strings"
)

const (
	// VPNMaxServers — максимум серверов, перебираемых эскалацией.
	VPNMaxServers = 5
	// VPNHealDelay — сообщение об отложенном переключении.
	VPNHealDelay = "VPN не отвечает — переключение сервера отложено"
)

// vpnBackoffs — бэкоффы переключения: 15/30/60 минут.
var vpnBackoffs = [3]int{15 * 60, 30 * 60, 60 * 60}

// VpnBackoff — пауза перед следующей попыткой по числу уже перепробованных
// серверов: индекс min(max(attempts-1, 0), len-1); после последнего
// бэкоффа — он же.
func VpnBackoff(attempts int) int {
	index := attempts - 1
	if index < 0 {
		index = 0
	}
	if index > len(vpnBackoffs)-1 {
		index = len(vpnBackoffs) - 1
	}
	return vpnBackoffs[index]
}

// Overdue — пора ли повторять проверку: метки нет (0) или она старше
// minutes. Шов Clock: now передаётся параметром, не читается из системы.
func Overdue(lastTS float64, minutes int, now float64) bool {
	if lastTS == 0 {
		return true
	}
	if minutes < 0 {
		minutes = 0
	}
	return now-lastTS >= float64(minutes)*60
}

// ServerIDs — опознание сервера для исключения: и host, и name (фильтр
// только по host не ловил список имён).
func ServerIDs(row map[string]any) map[string]bool {
	ids := map[string]bool{}
	for _, key := range []string{"host", "name"} {
		if s := strAny(row[key]); strings.TrimSpace(s) != "" {
			ids[strings.TrimSpace(s)] = true
		}
	}
	return ids
}

// BrokenServices — сломанные сервисы из отчёта: их и уводим через VPN
// после эскалации.
func BrokenServices(health map[string]any) []string {
	states := map[string]string{}
	if items, ok := health["items"].([]any); ok {
		for _, raw := range items {
			if item, ok := raw.(map[string]any); ok {
				states[strAny(item["id"])] = strAny(item["state"])
			}
		}
	}
	var broken []string
	for _, name := range []string{"youtube", "discord", "telegram"} {
		if states[name] == "bad" {
			broken = append(broken, name)
		}
	}
	return broken
}

// EscalationSnapshot — срез эскалации для панели и тестов: чистый от
// состояния (приложение передаёт своё состояние эскалации, не глобалы).
func EscalationSnapshot(attempts int, failed []string, network string,
	overridden map[string]bool, switchAt float64) map[string]any {
	backoff := VpnBackoff(attempts)
	overriddenList := make([]string, 0, len(overridden))
	for name := range overridden {
		overriddenList = append(overriddenList, name)
	}
	sort.Strings(overriddenList)
	failedList := failed
	if failedList == nil {
		failedList = []string{}
	}
	return map[string]any{
		"attempts":   attempts,
		"max":        VPNMaxServers,
		"backoff":    backoff,
		"next_at":    switchAt + float64(backoff),
		"failed":     failedList,
		"network":    network,
		"overridden": overriddenList,
	}
}

func strAny(v any) string {
	switch t := v.(type) {
	case string:
		return t
	case nil:
		return ""
	default:
		return ""
	}
}
