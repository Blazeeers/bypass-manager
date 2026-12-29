package daemon

import (
	"encoding/base64"
	"fmt"
	"net"
	"net/netip"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/protocol"
)

// ConnectionInfo — нейтральный снимок активного потока relay для
// connections.list. daemon не зависит от flowproxy: cmd заполняет Flows()
// преобразованием flowproxy.FlowInfo. Времена — unixnano (0 — не было).
type ConnectionInfo struct {
	FlowID       uint64
	Epoch        uint64
	UDP          bool
	Target       string
	Upstream     string
	RX, TX       int64
	UDPRX, UDPTX int64
	FirstReplyAt int64
	LastActivity int64
	StartedAt    int64
	RXRate       float64
	TXRate       float64
}

// maskHost — маскирование назначения: домен — только суффикс с '*',
// IP — частично (первые октеты IPv4 / первая группа IPv6). Полный адрес
// наружу не отдаётся.
func maskHost(host string) string {
	h := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	if addr, err := netip.ParseAddr(h); err == nil {
		addr = addr.Unmap()
		if addr.Is4() {
			b := addr.As4()
			return fmt.Sprintf("%d.%d.*.*", b[0], b[1])
		}
		if s := addr.String(); strings.Contains(s, ":") {
			if i := strings.IndexByte(s, ':'); i > 0 {
				return s[:i] + ":*"
			}
		}
		return "*"
	}
	if h == "" {
		return "*"
	}
	labels := strings.Split(h, ".")
	if len(labels) >= 3 {
		return "*." + strings.Join(labels[len(labels)-2:], ".")
	}
	if len(labels) == 2 {
		return "*." + labels[1]
	}
	return "*"
}

// maskTarget маскирует host:port и возвращает порт отдельно.
func maskTarget(target string) (string, int) {
	host, portStr, err := net.SplitHostPort(target)
	if err != nil {
		return "*", 0
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port < 1 || port > 65535 {
		return "*", 0
	}
	return net.JoinHostPort(maskHost(host), strconv.Itoa(port)), port
}

func opaqueFlowID(epoch, id uint64) string {
	return base64.RawURLEncoding.EncodeToString([]byte(fmt.Sprintf("%d:%d", epoch, id)))
}

func encodeConnCursor(flowID uint64) string {
	return base64.RawURLEncoding.EncodeToString([]byte(strconv.FormatUint(flowID, 10)))
}

func decodeConnCursor(s string) (uint64, error) {
	raw, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		return 0, err
	}
	return strconv.ParseUint(string(raw), 10, 64)
}

func connectionView(f ConnectionInfo, nowMs int64) map[string]any {
	masked, port := maskTarget(f.Target)
	proto := "tcp"
	if f.UDP {
		proto = "udp"
	}
	var age int64
	if f.StartedAt > 0 {
		if d := nowMs - f.StartedAt/1e6; d > 0 {
			age = d
		}
	}
	return map[string]any{
		"flow_id":     opaqueFlowID(f.Epoch, f.FlowID),
		"target":      masked,
		"port":        port,
		"protocol":    proto,
		"upstream":    f.Upstream,
		"rx_bytes":    f.RX,
		"tx_bytes":    f.TX,
		"rx_rate":     f.RXRate,
		"tx_rate":     f.TXRate,
		"pinned":      false,
		"age_ms":      age,
		"udp_rx":      f.UDPRX,
		"udp_tx":      f.UDPTX,
		"first_reply": f.FirstReplyAt > 0,
	}
}

// handleConnectionsList — активные потоки relay (connections.list): только
// маскированное назначение и счётчики, без payload/URL/путей программ.
// Нет активной адаптивной сессии — пустой список без ошибки.
func (s *Server) handleConnectionsList(params map[string]any) (map[string]any, *protocol.Error) {
	cursor := ""
	if v, ok := params["cursor"]; ok {
		str, ok := v.(string)
		if !ok {
			return nil, protocol.InvalidParams("cursor: требуется строка")
		}
		cursor = str
	}
	limit := 100
	if _, present := params["limit"]; present {
		n, ok := intParam(params, "limit")
		if !ok || n < 1 || n > 500 {
			return nil, protocol.InvalidParams("limit: целое 1..500")
		}
		limit = int(n)
	}
	var after uint64
	if cursor != "" {
		v, err := decodeConnCursor(cursor)
		if err != nil {
			return nil, protocol.InvalidParams("cursor: неверный курсор")
		}
		after = v
	}
	connections := make([]any, 0)
	next := ""
	a := s.liveReach.Load()
	if a == nil || a.Flows == nil {
		return map[string]any{"tracking_available": false, "tracking_reason": "relay_inactive", "connections": connections, "next_cursor": next}, nil
	}
	infos := a.Flows()
	sort.Slice(infos, func(i, j int) bool { return infos[i].FlowID < infos[j].FlowID })
	nowMs := time.Now().UnixMilli()
	for _, f := range infos {
		if f.FlowID <= after {
			continue
		}
		if len(connections) >= limit {
			next = encodeConnCursor(after)
			break
		}
		after = f.FlowID
		connections = append(connections, connectionView(f, nowMs))
	}
	return map[string]any{"tracking_available": true, "tracking_scope": "relay", "connections": connections, "next_cursor": next}, nil
}

// handleQualityNodes — пассивная сводка качества по ключам (quality.nodes):
// goodput за 30-секундное окно в байт/с, coverage — доля покрытых секунд
// окна, null при отсутствии данных; host маскируется; источник passive.
func (s *Server) handleQualityNodes(params map[string]any) (map[string]any, *protocol.Error) {
	now := time.Now()
	nodes := make([]any, 0)
	if a := s.liveReach.Load(); a != nil {
		for _, n := range a.QualitySnapshot() {
			node := map[string]any{
				"node":         n.Node,
				"host":         n.Host,
				"port":         n.Port,
				"protocol":     n.Protocol,
				"last_seen_ms": n.LastSeenMS,
				"source":       "passive",
			}
			if n.State != "" {
				node["state"] = n.State
			}
			if n.RXBps != nil {
				node["rx_bps"] = *n.RXBps
			} else {
				node["rx_bps"] = nil
			}
			if n.TXBps != nil {
				node["tx_bps"] = *n.TXBps
			} else {
				node["tx_bps"] = nil
			}
			if n.Coverage != nil {
				node["coverage"] = *n.Coverage
			} else {
				node["coverage"] = nil
			}
			nodes = append(nodes, node)
		}
	}
	return map[string]any{
		"nodes":           nodes,
		"collected_at_ms": now.UnixMilli(),
		"generated_at":    now.UTC().Format(time.RFC3339),
		"units": map[string]any{
			"rx_bps": "bytes/s", "tx_bps": "bytes/s", "coverage": "fraction",
		},
	}, nil
}

// handleQualityHistory — история 10-секундных агрегатов трекера
// (quality.history): newest first, rates — байт/с, окна — unix ms.
func (s *Server) handleQualityHistory(params map[string]any) (map[string]any, *protocol.Error) {
	node := ""
	if v, ok := params["node"]; ok {
		str, ok := v.(string)
		if !ok {
			return nil, protocol.InvalidParams("node: требуется строка")
		}
		node = str
	}
	limit := 100
	if _, present := params["limit"]; present {
		n, ok := intParam(params, "limit")
		if !ok || n < 1 || n > 500 {
			return nil, protocol.InvalidParams("limit: целое 1..500")
		}
		limit = int(n)
	}
	samples := make([]any, 0)
	if a := s.liveReach.Load(); a != nil {
		for _, sm := range a.QualityHistory(node, limit) {
			samples = append(samples, map[string]any{
				"node":            sm.Node,
				"host":            sm.Host,
				"port":            sm.Port,
				"protocol":        sm.Protocol,
				"path":            sm.Path,
				"window_start_ms": sm.WindowStartMS,
				"window_end_ms":   sm.WindowEndMS,
				"rx_bytes":        sm.RXBytes,
				"tx_bytes":        sm.TXBytes,
				"rx_bps":          sm.RXBps,
				"tx_bps":          sm.TXBps,
				"coverage":        sm.Coverage,
				"source":          sm.Source,
			})
		}
	}
	return map[string]any{
		"samples": samples,
		"units": map[string]any{
			"rx_bps": "bytes/s", "tx_bps": "bytes/s",
			"window_start_ms": "unix_ms", "window_end_ms": "unix_ms",
			"coverage": "fraction",
		},
	}, nil
}
