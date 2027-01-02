package component

import (
	"encoding/json"
	"math"
	"strconv"
)

// Endpoint возвращает address и port узла из Outbound JSON.
// xray: settings.vnext[0].address/port, либо settings.servers[0].address/port;
// sing-box: server / server_port.
// ok=false, если полей нет или port вне 1..65535. Внутренний хелпер:
// приватный адрес наружу (IPC) не отдаётся.
func (n Node) Endpoint() (host string, port int, ok bool) {
	var out map[string]any
	if json.Unmarshal(n.Outbound, &out) != nil {
		return "", 0, false
	}
	switch n.Engine {
	case "sing-box":
		host, _ = out["server"].(string)
		port = outboundPort(out["server_port"])
	default:
		settings, _ := out["settings"].(map[string]any)
		host, port = endpointFromList(settings["vnext"], "address", "port")
		if host == "" || port == 0 {
			host, port = endpointFromList(settings["servers"], "address", "port")
		}
	}
	if host == "" || port < 1 || port > 65535 {
		return "", 0, false
	}
	return host, port, true
}

// endpointFromList — адрес/порт из первого элемента списка (vnext/servers).
func endpointFromList(list any, addrKey, portKey string) (string, int) {
	arr, ok := list.([]any)
	if !ok || len(arr) == 0 {
		return "", 0
	}
	obj, ok := arr[0].(map[string]any)
	if !ok {
		return "", 0
	}
	host, _ := obj[addrKey].(string)
	return host, outboundPort(obj[portKey])
}

// outboundPort — порт из JSON-значения: число, json.Number или строка.
func outboundPort(v any) int {
	switch t := v.(type) {
	case float64:
		if t == math.Trunc(t) && t >= 1 && t <= 65535 {
			return int(t)
		}
	case json.Number:
		n, err := t.Int64()
		if err == nil && n >= 1 && n <= 65535 {
			return int(n)
		}
	case string:
		n, err := strconv.Atoi(t)
		if err == nil && n >= 1 && n <= 65535 {
			return n
		}
	}
	return 0
}
