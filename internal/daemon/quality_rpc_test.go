package daemon

import (
	"encoding/json"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/domain/automation"
	"github.com/Blazeeers/bypass-manager/internal/domain/quality"
	"github.com/Blazeeers/bypass-manager/internal/protocol"
)

func findQualityNode(nodes []QualityNode, protocol, path string) *QualityNode {
	for i := range nodes {
		if nodes[i].Protocol == protocol && nodes[i].Path == path {
			return &nodes[i]
		}
	}
	return nil
}

func approx(t *testing.T, name string, got *float64, want float64) {
	t.Helper()
	if got == nil {
		t.Fatalf("%s = nil, хотим %.1f", name, want)
	}
	if math.Abs(*got-want) > 1 {
		t.Fatalf("%s = %.3f, хотим %.1f", name, *got, want)
	}
}

// TestQualityPassiveCollector — пассивный трекер принимает закрытие потока
// только при passive=true, учитывает полезные байты раздельно по TCP/UDP и
// путям, игнорирует ноль/паузу и чужой epoch.
func TestQualityPassiveCollector(t *testing.T) {
	_, a := adaptiveServer(t, automation.Defaults().ToMap(), adaptivePlanReachability(), adaptivePlanRules)
	epoch := a.Epoch()

	// Пауза/ноль и неверный epoch не создают данных.
	a.ObserveClose(epoch, "www.example.com:443", "direct", false, 0, 0)
	a.ObserveClose(epoch+5, "www.example.com:443", "direct", false, 1000, 2000)
	if got := a.QualitySnapshot(); len(got) != 0 {
		t.Fatalf("до наблюдений: %d ключей, хотим 0: %+v", len(got), got)
	}

	// TCP direct: RX — upload (клиент→цель), TX — download (цель→клиент).
	a.ObserveClose(epoch, "WWW.Example.COM:443", "direct", false, 1000, 2000)
	// Тот же target, но другой путь — отдельный ключ, не суммируется.
	a.ObserveClose(epoch, "www.example.com:443", "proxy", false, 300, 0)
	// Тот же target и путь, но UDP — отдельный ключ, не суммируется.
	a.ObserveClose(epoch, "www.example.com:443", "direct", true, 50, 70)

	snap := a.QualitySnapshot()
	if len(snap) != 3 {
		t.Fatalf("ключей = %d, хотим 3 (tcp direct/proxy + udp direct): %+v", len(snap), snap)
	}
	tcpDirect := findQualityNode(snap, "tcp", "direct")
	if tcpDirect == nil {
		t.Fatal("нет ключа tcp/direct")
	}
	if tcpDirect.Host != "*.example.com" || tcpDirect.Port != 443 || tcpDirect.Node != "direct" || tcpDirect.Source != "passive" {
		t.Fatalf("tcp/direct = %+v", *tcpDirect)
	}
	if strings.Contains(tcpDirect.Host, "www.example.com") {
		t.Fatalf("host не маскирован: %q", tcpDirect.Host)
	}
	approx(t, "tcp/direct RXBps", tcpDirect.RXBps, 1000)
	approx(t, "tcp/direct TXBps", tcpDirect.TXBps, 2000)
	if tcpDirect.Coverage == nil || *tcpDirect.Coverage <= 0 || *tcpDirect.Coverage > 1 {
		t.Fatalf("tcp/direct coverage = %v, хотим (0,1]", tcpDirect.Coverage)
	}
	if tcpDirect.LastSeenMS <= 0 {
		t.Fatalf("tcp/direct last_seen_ms = %d", tcpDirect.LastSeenMS)
	}

	tcpProxy := findQualityNode(snap, "tcp", "proxy")
	if tcpProxy == nil {
		t.Fatal("нет ключа tcp/proxy")
	}
	approx(t, "tcp/proxy RXBps", tcpProxy.RXBps, 300)
	if tcpProxy.TXBps != nil {
		t.Fatalf("tcp/proxy TXBps = %.3f без байт TX, хотим nil (нет данных)", *tcpProxy.TXBps)
	}

	udpDirect := findQualityNode(snap, "udp", "direct")
	if udpDirect == nil {
		t.Fatal("нет ключа udp/direct")
	}
	approx(t, "udp/direct RXBps", udpDirect.RXBps, 50)
	approx(t, "udp/direct TXBps", udpDirect.TXBps, 70)

	// passive=false: пассивные наблюдения игнорируются.
	forced := adaptivePlanAuto(t, map[string]any{"passive": false})
	_, b := adaptiveServer(t, forced.ToMap(), adaptivePlanReachability(), adaptivePlanRules)
	b.ObserveClose(b.Epoch(), "www.example.com:443", "direct", false, 1000, 2000)
	if got := b.QualitySnapshot(); len(got) != 0 {
		t.Fatalf("passive=false: %d ключей, хотим 0", len(got))
	}

	// Смена epoch (reset) отбрасывает закрытия старого поколения.
	a.epoch.Add(1)
	a.ObserveClose(epoch, "late.example.com:443", "direct", false, 1000, 2000)
	if got := a.QualitySnapshot(); len(got) != 3 {
		t.Fatalf("после смены epoch ключей = %d, хотим 3 (старое закрытие игнорируется)", len(got))
	}
}

// TestConnectionsListRPC — connections.list: пустой liveReach → пустой
// список без ошибки; с потоками — маскированный target, пагинация курсором,
// без payload/URL/путей программ.
func TestConnectionsListRPC(t *testing.T) {
	empty, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	out, perr := empty.dispatch("connections.list", nil)
	if perr != nil {
		t.Fatalf("connections.list без сессии: %v", perr)
	}
	list, ok := out["connections"].([]any)
	if !ok || len(list) != 0 {
		t.Fatalf("connections = %#v, хотим пустой массив", out["connections"])
	}
	if out["next_cursor"] != "" {
		t.Fatalf("next_cursor = %v, хотим пустую строку", out["next_cursor"])
	}

	s, a := adaptiveServer(t, automation.Defaults().ToMap(), adaptivePlanReachability(), adaptivePlanRules)
	started := time.Now().Add(-2 * time.Second).UnixNano()
	a.Flows = func() []ConnectionInfo {
		return []ConnectionInfo{
			{FlowID: 7, Epoch: 3, Target: "www.example.com:443", Upstream: "direct", RX: 100, TX: 200,
				RXRate: 10.5, TXRate: 20.5, FirstReplyAt: started + 1, StartedAt: started},
			{FlowID: 9, Epoch: 3, UDP: true, Target: "[2001:db8::1]:5353", Upstream: "proxy",
				RX: 30, TX: 40, UDPRX: 4, UDPTX: 5, StartedAt: started},
		}
	}
	out, perr = s.dispatch("connections.list", map[string]any{"limit": json.Number("1")})
	if perr != nil {
		t.Fatalf("connections.list: %v", perr)
	}
	list = out["connections"].([]any)
	if len(list) != 1 {
		t.Fatalf("страница 1: %d соединений, хотим 1", len(list))
	}
	first := list[0].(map[string]any)
	if first["target"] != "*.example.com:443" || first["port"] != 443 || first["protocol"] != "tcp" || first["upstream"] != "direct" {
		t.Fatalf("первый поток = %#v", first)
	}
	if first["rx_bytes"] != int64(100) || first["tx_bytes"] != int64(200) || first["rx_rate"] != 10.5 || first["tx_rate"] != 20.5 {
		t.Fatalf("счётчики первого потока = %#v", first)
	}
	if first["pinned"] != false || first["first_reply"] != true {
		t.Fatalf("флаги первого потока = %#v", first)
	}
	if age, ok := first["age_ms"].(int64); !ok || age < 1000 {
		t.Fatalf("age_ms = %v, хотим >= 1000", first["age_ms"])
	}
	if id, ok := first["flow_id"].(string); !ok || id == "" {
		t.Fatalf("flow_id = %v, хотим непустую строку", first["flow_id"])
	}
	raw, _ := json.Marshal(out)
	if strings.Contains(string(raw), "www.example.com") {
		t.Fatalf("полный адрес попал в ответ: %s", raw)
	}
	next, _ := out["next_cursor"].(string)
	if next == "" {
		t.Fatal("next_cursor пуст при наличии второй страницы")
	}

	out, perr = s.dispatch("connections.list", map[string]any{"cursor": next, "limit": json.Number("1")})
	if perr != nil {
		t.Fatalf("connections.list cursor: %v", perr)
	}
	list = out["connections"].([]any)
	if len(list) != 1 {
		t.Fatalf("страница 2: %d соединений, хотим 1", len(list))
	}
	second := list[0].(map[string]any)
	if second["protocol"] != "udp" || second["target"] != "[2001:*]:5353" || second["port"] != 5353 {
		t.Fatalf("второй поток = %#v", second)
	}
	if second["udp_rx"] != int64(4) || second["udp_tx"] != int64(5) || second["first_reply"] != false {
		t.Fatalf("udp-счётчики второго потока = %#v", second)
	}
	if out["next_cursor"] != "" {
		t.Fatalf("next_cursor последней страницы = %v", out["next_cursor"])
	}

	if _, e := s.dispatch("connections.list", map[string]any{"cursor": "!!!"}); e == nil || e.Kind != protocol.KindInvalidParams {
		t.Fatalf("битый cursor: %v, хотим INVALID_PARAMS", e)
	}
	if _, e := s.dispatch("connections.list", map[string]any{"limit": json.Number("0")}); e == nil || e.Kind != protocol.KindInvalidParams {
		t.Fatalf("limit=0: %v, хотим INVALID_PARAMS", e)
	}
	if _, e := s.dispatch("connections.list", map[string]any{"limit": json.Number("501")}); e == nil || e.Kind != protocol.KindInvalidParams {
		t.Fatalf("limit=501: %v, хотим INVALID_PARAMS", e)
	}
}

// TestQualityNodesRPC — quality.nodes: пустой liveReach → пустой массив без
// ошибки; с данными — маскированный host, goodput в байт/с, coverage,
// null при отсутствии байт направления, source=passive.
func TestQualityNodesRPC(t *testing.T) {
	empty, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	out, perr := empty.dispatch("quality.nodes", nil)
	if perr != nil {
		t.Fatalf("quality.nodes без сессии: %v", perr)
	}
	nodes, ok := out["nodes"].([]any)
	if !ok || len(nodes) != 0 {
		t.Fatalf("nodes = %#v, хотим пустой массив", out["nodes"])
	}
	if ms, ok := out["collected_at_ms"].(int64); !ok || ms <= 0 {
		t.Fatalf("collected_at_ms = %v", out["collected_at_ms"])
	}
	if gen, ok := out["generated_at"].(string); !ok || gen == "" {
		t.Fatalf("generated_at = %v", out["generated_at"])
	}

	s, a := adaptiveServer(t, automation.Defaults().ToMap(), adaptivePlanReachability(), adaptivePlanRules)
	a.ObserveClose(a.Epoch(), "www.example.com:443", "direct", false, 1200, 3400)
	// Успешное открытие без байт: ключ виден, goodput — null (не 0).
	a.ObserveAt(a.Epoch(), "open.example.org:8443", "proxy", false, true)

	out, perr = s.dispatch("quality.nodes", nil)
	if perr != nil {
		t.Fatalf("quality.nodes: %v", perr)
	}
	nodes = out["nodes"].([]any)
	if len(nodes) != 2 {
		t.Fatalf("nodes = %d, хотим 2: %#v", len(nodes), nodes)
	}
	byNode := map[string]map[string]any{}
	for _, raw := range nodes {
		n := raw.(map[string]any)
		byNode[n["node"].(string)] = n
	}
	direct := byNode["direct"]
	if direct == nil {
		t.Fatalf("нет узла direct: %#v", byNode)
	}
	if direct["host"] != "*.example.com" || direct["port"] != 443 || direct["protocol"] != "tcp" || direct["source"] != "passive" {
		t.Fatalf("узел direct = %#v", direct)
	}
	if rx, ok := direct["rx_bps"].(float64); !ok || math.Abs(rx-1200) > 1 {
		t.Fatalf("rx_bps = %v, хотим ~1200", direct["rx_bps"])
	}
	if tx, ok := direct["tx_bps"].(float64); !ok || math.Abs(tx-3400) > 1 {
		t.Fatalf("tx_bps = %v, хотим ~3400", direct["tx_bps"])
	}
	if cov, ok := direct["coverage"].(float64); !ok || cov <= 0 || cov > 1 {
		t.Fatalf("coverage = %v, хотим (0,1]", direct["coverage"])
	}
	if seen, ok := direct["last_seen_ms"].(int64); !ok || seen <= 0 {
		t.Fatalf("last_seen_ms = %v", direct["last_seen_ms"])
	}
	proxy := byNode["proxy"]
	if proxy == nil {
		t.Fatalf("нет узла proxy: %#v", byNode)
	}
	if proxy["rx_bps"] != nil || proxy["tx_bps"] != nil {
		t.Fatalf("goodput без байт = %v/%v, хотим nil", proxy["rx_bps"], proxy["tx_bps"])
	}
	if proxy["host"] != "*.example.org" || proxy["port"] != 8443 {
		t.Fatalf("узел proxy = %#v", proxy)
	}
	raw, _ := json.Marshal(out)
	if strings.Contains(string(raw), "www.example.com") || strings.Contains(string(raw), "open.example.org") {
		t.Fatalf("полный адрес попал в ответ: %s", raw)
	}
}

// TestQualityHistoryRPC — quality.history: агрегаты 10-секундной истории
// newest first, фильтр по узлу, ограничения limit, единицы байт/с.
func TestQualityHistoryRPC(t *testing.T) {
	empty, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	out, perr := empty.dispatch("quality.history", nil)
	if perr != nil {
		t.Fatalf("quality.history без сессии: %v", perr)
	}
	if samples, ok := out["samples"].([]any); !ok || len(samples) != 0 {
		t.Fatalf("samples = %#v, хотим пустой массив", out["samples"])
	}

	s, a := adaptiveServer(t, automation.Defaults().ToMap(), adaptivePlanReachability(), adaptivePlanRules)
	tr := quality.NewTracker(time.Now)
	a.tracker = tr
	base := time.Now().UTC().Truncate(10 * time.Second).Add(-30 * time.Second)
	k := quality.Key{
		NetworkID: a.networkID(), PolicyRevision: a.policyID, RuleScope: "adaptive",
		Protocol: "tcp", Family: "name", Host: "www.example.com", Port: 443,
		Path: "direct", NodeID: "direct",
	}
	tr.OnBytes(k, quality.DirUpload, 1000, base)
	tr.OnBytes(k, quality.DirDownload, 2000, base)
	tr.OnBytes(k, quality.DirUpload, 500, base.Add(10*time.Second))
	tr.OnBytes(k, quality.DirUpload, 700, base.Add(20*time.Second))

	out, perr = s.dispatch("quality.history", map[string]any{"limit": json.Number("10")})
	if perr != nil {
		t.Fatalf("quality.history: %v", perr)
	}
	samples := out["samples"].([]any)
	if len(samples) < 3 {
		t.Fatalf("samples = %d, хотим >= 3: %#v", len(samples), samples)
	}
	prevStart := int64(1 << 62)
	for i, raw := range samples {
		sm := raw.(map[string]any)
		start, _ := sm["window_start_ms"].(int64)
		if start >= prevStart {
			t.Fatalf("порядок не newest first на %d: %d >= %d", i, start, prevStart)
		}
		prevStart = start
		if sm["host"] != "*.example.com" || sm["source"] != "passive" || sm["node"] != "direct" || sm["protocol"] != "tcp" {
			t.Fatalf("sample[%d] = %#v", i, sm)
		}
	}
	newest := samples[0].(map[string]any)
	if newest["window_start_ms"] != base.Add(20*time.Second).UnixMilli() {
		t.Fatalf("новейшее окно = %v, хотим %d", newest["window_start_ms"], base.Add(20*time.Second).UnixMilli())
	}
	if rx, ok := newest["rx_bps"].(float64); !ok || math.Abs(rx-700) > 1 {
		t.Fatalf("новейший rx_bps = %v, хотим ~700", newest["rx_bps"])
	}
	if newest["rx_bytes"] != int64(700) || newest["tx_bytes"] != int64(0) {
		t.Fatalf("новейшие байты = %v/%v", newest["rx_bytes"], newest["tx_bytes"])
	}
	units, ok := out["units"].(map[string]any)
	if !ok || units["rx_bps"] != "bytes/s" || units["tx_bps"] != "bytes/s" {
		t.Fatalf("units = %#v", out["units"])
	}
	raw, _ := json.Marshal(out)
	if strings.Contains(string(raw), "www.example.com") {
		t.Fatalf("полный адрес попал в ответ: %s", raw)
	}

	// Фильтр по узлу и limit.
	out, perr = s.dispatch("quality.history", map[string]any{"node": "direct", "limit": json.Number("2")})
	if perr != nil {
		t.Fatalf("quality.history node: %v", perr)
	}
	if list := out["samples"].([]any); len(list) != 2 {
		t.Fatalf("limit=2: samples = %d, хотим 2", len(list))
	}
	out, perr = s.dispatch("quality.history", map[string]any{"node": "none"})
	if perr != nil {
		t.Fatalf("quality.history node=none: %v", perr)
	}
	if list := out["samples"].([]any); len(list) != 0 {
		t.Fatalf("node=none: samples = %d, хотим 0", len(list))
	}
	if _, e := s.dispatch("quality.history", map[string]any{"limit": json.Number("0")}); e == nil || e.Kind != protocol.KindInvalidParams {
		t.Fatalf("limit=0: %v, хотим INVALID_PARAMS", e)
	}
	if _, e := s.dispatch("quality.history", map[string]any{"limit": json.Number("501")}); e == nil || e.Kind != protocol.KindInvalidParams {
		t.Fatalf("limit=501: %v, хотим INVALID_PARAMS", e)
	}
	if _, e := s.dispatch("quality.history", map[string]any{"limit": "x"}); e == nil || e.Kind != protocol.KindInvalidParams {
		t.Fatalf("limit=x: %v, хотим INVALID_PARAMS", e)
	}
}

// TestQualityRPCRegistry — новые методы объявлены в REGISTRY контракта
// (core/routing/read/commands) и не входят в FEATURE_UNAVAILABLE.
func TestQualityRPCRegistry(t *testing.T) {
	for _, name := range []string{"connections.list", "quality.nodes", "quality.history"} {
		spec, ok := GetMethod(name)
		if !ok {
			t.Fatalf("%s отсутствует в REGISTRY", name)
		}
		if spec.Service != "core" || spec.Family != "routing" || spec.Capability != "routing" || spec.OpType != "read" {
			t.Fatalf("%s: неожиданная схема %+v", name, spec)
		}
		hasCommands := false
		for _, ch := range spec.Channels {
			if ch == "commands" {
				hasCommands = true
			}
		}
		if !hasCommands {
			t.Fatalf("%s: нет канала commands: %v", name, spec.Channels)
		}
		if IsFeatureUnavailable(name) {
			t.Fatalf("%s помечен FEATURE_UNAVAILABLE", name)
		}
	}
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, e := s.dispatch("quality.nodes", map[string]any{"bogus": true}); e == nil || e.Kind != protocol.KindInvalidParams {
		t.Fatalf("quality.nodes с лишним полем: %v, хотим INVALID_PARAMS", e)
	}
}
