package daemon

import (
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/domain/automation"
	"github.com/Blazeeers/bypass-manager/internal/domain/config"
	"github.com/Blazeeers/bypass-manager/internal/domain/quality"
	"github.com/Blazeeers/bypass-manager/internal/kernel/nodepool"
	"github.com/Blazeeers/bypass-manager/internal/storage"
)

// Вертикальный срез «пул узлов + оценка качества → выбор для новых потоков
// и следующего запуска движка» (план §7, этап 5).
//
// Границы честности. Движок в текущей архитектуре один: один процесс
// SessionExecutor обслуживает один applied_node и один SOCKS-вход proxy.
// Поэтому:
//   - NodePool отражает реальный каталог узлов (фильтры профиля/протокола/
//     UDP/движка/пакета/срока, pin/explicit) и реальные статусы: движковый
//     узел подтверждается Ready только после успешного старта/проверки пути
//     (AdaptiveSession.Ready вызывается после waitPath), сбой старта даёт
//     degraded; остальные кандидаты остаются cold/failed и не выдаются за
//     работающие.
//   - Поток получает lease на узел, который реально его обслуживает (для
//     пути proxy — подтверждённый движковый узел). Lease освобождается при
//     закрытии потока relay (FlowID), старый узел после Switch дренирует до
//     последнего lease и 60 с покоя.
//   - quality.Rank реально влияет на решение о НОВЫХ потоках: выбор выхода
//     direct/proxy в AdaptiveSession.Plan по метрикам Tracker (сравнимые
//     группы, свежесть ≤5 мин, ≥5 отсчётов, гистерезис 3 оценки, выигрыш
//     ≥20% и ≥5 пунктов, бюджет ≤2 неаварийных переключений/10 мин).
//     Ранжирование узлов пула (NodeID-ключи трекера, отдельный маппинг от
//     path-ключей) выбирает лучший готовый узел, когда их несколько готовых;
//     в бою одновременно готов только узел движка, а данные для остальных
//     узлов не собираются, поэтому ранжирование узлов консервативно
//     оставляет текущий.
//   - Автоматический перезапуск движка на другой узел по качеству здесь НЕ
//     выполняется: точка выбора узла для нового поколения — обработчики
//     connection.select/connection.restart (их вызывает recovery_loop при
//     включённом failover); для переключения нужен отдельный цикл, потому
//     что рестарт гасит текущую AdaptiveSession. См. отчёт этапа.

const (
	reasonQualityRank = "quality_rank"
	poolNodeDrainIdle = 60 * time.Second
	// intentPath/intentNode — назначения кандидатов quality.Rank: метрики
	// путей direct/proxy и метрики узлов сравниваются только внутри своего
	// класса (Intent+ProbeKind+набор метрик).
	intentPath = "adaptive.path"
	intentNode = "adaptive.node"
)

// errNodeNotSelected — кандидат рассмотрен NextStart, но движок занят
// другим узлом: узел не запускался, поэтому Ready не подтверждается.
var errNodeNotSelected = fmt.Errorf("узел не выбран для запуска движка")

// nodeMeta — статические признаки узла каталога для пула.
type nodeMeta struct {
	id        string
	protocols []string
	udp       bool
	// udpExplicit — в каталоге явно задано udp=true (без protocols=udp
	// поддержка UDP из TCP-only узла не выводится).
	udpExplicit bool
	engine      string
	packageOK   bool
	expires     time.Time
	pinned      bool
	explicit    bool
	endpoint    string
	// stale keeps a node visible for diagnostics (authorized but unavailable)
	// after a catalog remap; automatic selection and probes skip it.
	stale string
}

// nodeRouter — рантайм-связка AdaptiveSession с NodePool и quality.Rank.
type endpointRank struct {
	path string
	rank *quality.RankState
	seen time.Time
}
type nodeRouter struct {
	endpoints       map[quality.Key]*endpointRank
	mu              sync.Mutex
	owner           *Server
	now             func() time.Time
	pool            *nodepool.Pool
	metas           map[string]nodeMeta
	order           []string
	engine          string // узел, с которым запущен движок (applied_node)
	mainUDPDisabled bool   // явный udp=false текущего main-узла вне pool.allow
	active          string // подтверждённый движком узел (Ready)
	pinned          string // закреплённый пользователем узел (selection_mode != auto)
	closed          bool

	path string // выбранный ранжированием выход новых потоков ("" — не выбирался)

	nodeRank     *quality.RankState
	switchBud    *quality.SwitchBudget
	degradeSince time.Time

	flows        map[uint64]string // активные lease: flowID → leaseID
	flowNodes    map[uint64]string // flowID → узел (и диагностика после Release)
	flowUpstream map[uint64]string // flowID → фактически выбранный upstream-тег
}

func catalogMainUDPDisabled(st *storage.State, id string) bool {
	if st == nil || id == "" {
		return false
	}
	catalog, _ := st.Data["catalog"].(map[string]any)
	nodes, _ := catalog["nodes"].([]any)
	for _, item := range nodes {
		obj, ok := item.(map[string]any)
		if !ok || optString(obj["id"]) != id {
			continue
		}
		if v, ok := obj["udp"].(bool); ok {
			return !v
		}
		return false
	}
	return false
}

func newAdaptiveNodeRouter(a *AdaptiveSession, st *storage.State, in *config.Input, engineNode string) *nodeRouter {
	metas, pinned := catalogNodeMetas(st, in, a.auto)
	r := &nodeRouter{
		owner: a.owner, now: func() time.Time { return a.now() },
		engine: engineNode, mainUDPDisabled: catalogMainUDPDisabled(st, engineNode), pinned: pinned,
		nodeRank:  quality.NewRankState(),
		switchBud: quality.NewSwitchBudget(quality.DefaultClassifierConfig()),
		flows:     map[uint64]string{}, flowNodes: map[uint64]string{}, flowUpstream: map[uint64]string{},
	}
	if len(metas) == 0 {
		return r
	}
	maxReady := a.auto.Pool.MaxReady
	if !effectiveBool(a.switches(), automation.SwitchMultiNode) {
		// multi_node=false: держим только один готовый узел.
		maxReady = 1
	}
	p, err := nodepool.New(nodepool.Config{
		MaxReady: maxReady, DrainIdle: poolNodeDrainIdle, Now: r.now,
	})
	if err != nil {
		return r
	}
	r.pool = p
	r.metas = make(map[string]nodeMeta, len(metas))
	for _, m := range metas {
		r.metas[m.id] = m
		r.order = append(r.order, m.id)
	}
	return r
}

// catalogNodeMetas — кандидаты пула из реального каталога state.Data["catalog"].
// Обязательные поля узла — id/name (catalog.update); дополнительные признаки
// (protocols, udp, engine, package_ok, package_expires_at, pinned, explicit)
// читаются, если заданы. Профиль/пул: automation.pool.allow (непустой список
// ограничивает пул), явное правило профиля с server — explicit. Ручной выбор
// узла (selection_mode != "auto") — pin.
func catalogNodeMetas(st *storage.State, in *config.Input, auto automation.Settings) ([]nodeMeta, string) {
	if st == nil {
		return nil, ""
	}
	catalog, _ := st.Data["catalog"].(map[string]any)
	nodes, _ := catalog["nodes"].([]any)
	if len(nodes) == 0 {
		return nil, ""
	}
	allow := make(map[string]bool, len(auto.Pool.Allow))
	for _, id := range auto.Pool.Allow {
		allow[id] = true
	}
	allowed := func(id string) bool { return len(allow) == 0 || allow[id] }
	pinnedNode := ""
	if active, _ := st.Data["active_node"].(string); active != "" {
		if mode, _ := st.Data["selection_mode"].(string); mode != "auto" {
			pinnedNode = active
		}
	}
	explicit := map[string]bool{}
	if in != nil {
		for _, r := range in.ProfileRoutes {
			if r.Server != "" {
				explicit[r.Server] = true
			}
		}
	}
	var out []nodeMeta
	for _, item := range nodes {
		obj, ok := item.(map[string]any)
		if !ok {
			continue
		}
		id, _ := obj["id"].(string)
		if id == "" || !allowed(id) {
			continue
		}
		m := nodeMeta{
			id:        id,
			protocols: nodeProtocols(obj),
			udp:       true,
			engine:    optString(obj["engine"]),
			packageOK: true,
			expires:   nodeExpires(obj["package_expires_at"]),
			pinned:    optBool(obj["pinned"]) || id == pinnedNode,
			explicit:  optBool(obj["explicit"]) || explicit[id],
			endpoint:  optString(obj["endpoint"]),
		}
		if v, ok := obj["udp"].(bool); ok {
			m.udp = v
			m.udpExplicit = v
		}
		if v, ok := obj["package_ok"].(bool); ok {
			m.packageOK = v
		}
		out = append(out, m)
	}
	return out, pinnedNode
}

func optString(v any) string {
	s, _ := v.(string)
	return s
}

func optBool(v any) bool {
	b, _ := v.(bool)
	return b
}

func nodeProtocols(obj map[string]any) []string {
	collect := func(list []any) []string {
		out := make([]string, 0, len(list))
		for _, it := range list {
			if s, ok := it.(string); ok {
				s = strings.ToLower(strings.TrimSpace(s))
				if s != "" {
					out = append(out, s)
				}
			}
		}
		return out
	}
	switch v := obj["protocols"].(type) {
	case []any:
		if p := collect(v); len(p) > 0 {
			return p
		}
	case []string:
		out := make([]string, 0, len(v))
		for _, s := range v {
			if s = strings.ToLower(strings.TrimSpace(s)); s != "" {
				out = append(out, s)
			}
		}
		if len(out) > 0 {
			return out
		}
	}
	if s := strings.ToLower(strings.TrimSpace(optString(obj["protocol"]))); s != "" {
		return []string{s}
	}
	return []string{"tcp"}
}

func nodeExpires(v any) time.Time {
	switch t := v.(type) {
	case string:
		if t == "" {
			return time.Time{}
		}
		if ts, err := time.Parse(time.RFC3339, t); err == nil {
			return ts
		}
		if ms, err := strconv.ParseInt(t, 10, 64); err == nil && ms > 0 {
			return time.UnixMilli(ms)
		}
	case json.Number:
		if ms, err := t.Int64(); err == nil && ms > 0 {
			return time.UnixMilli(ms)
		}
	case int64:
		if t > 0 {
			return time.UnixMilli(t)
		}
	case float64:
		if t > 0 {
			return time.UnixMilli(int64(t))
		}
	}
	return time.Time{}
}

// nodeAgg — агрегат метрик трекера по узлу/пути.
type nodeAgg struct {
	metrics  quality.Metrics
	observed time.Time
	samples  int
}

// aggregateMetrics сводит ключи трекера в одну оценку: метрики усредняются по
// ключам с данными (отсутствующая метрика остаётся недействительной и
// исключается из Score), ObservedAt — самый свежий LastSeen, Samples —
// число непустых 10-секундных агрегатов (QualitySample) по ключам.
func aggregateMetrics(tr *quality.Tracker, keys []quality.Key, now time.Time) (nodeAgg, bool) {
	var agg nodeAgg
	if tr == nil || len(keys) == 0 {
		return agg, false
	}
	type acc struct {
		sum float64
		n   int
	}
	var rtt, jitter, loss, goodput, opens acc
	any := false
	for _, k := range keys {
		seen, ok := tr.LastSeen(k, now)
		if !ok {
			continue
		}
		any = true
		if seen.After(agg.observed) {
			agg.observed = seen
		}
		for _, b := range tr.Buckets(k, now) {
			if b.Covered > 0 {
				agg.samples++
			}
		}
		if v, ok := tr.RTT(k); ok {
			rtt.sum += v
			rtt.n++
		}
		if v, ok := tr.Jitter(k); ok {
			jitter.sum += v
			jitter.n++
		}
		if v, ok := tr.Loss(k); ok {
			loss.sum += v
			loss.n++
		}
		if v, ok := tr.Goodput(k, quality.DirDownload, qualityWindow, now); ok {
			goodput.sum += v
			goodput.n++
		}
		if v, ok := tr.OpenErrorRate(k, now); ok {
			opens.sum += v
			opens.n++
		}
	}
	if !any {
		return agg, false
	}
	if rtt.n > 0 {
		agg.metrics.RTTMS = quality.Measured(rtt.sum / float64(rtt.n))
	}
	if jitter.n > 0 {
		agg.metrics.JitterMS = quality.Measured(jitter.sum / float64(jitter.n))
	}
	if loss.n > 0 {
		agg.metrics.Loss = quality.Measured(loss.sum / float64(loss.n))
	}
	if goodput.n > 0 {
		agg.metrics.Goodput = quality.Measured(goodput.sum / float64(goodput.n))
	}
	if opens.n > 0 {
		agg.metrics.OpenErrors = quality.Measured(opens.sum / float64(opens.n))
	}
	return agg, true
}

// keysForNodeLocked — ключи трекера, относящиеся к узлу пула: отдельный
// маппинг по nodeID (NodeID == id) и, для подтверждённого движкового узла,
// реальный path-ключ proxy (сейчас сбор пишет NodeID = path «direct»/
// «proxy»; path-ключи direct/proxy для существующего сбора не меняются).
func (r *nodeRouter) keysForNodeLocked(tr *quality.Tracker, nodeID, networkID string) []quality.Key {
	if tr == nil || nodeID == "" {
		return nil
	}
	keys := tr.Keys()
	out := make([]quality.Key, 0, 4)
	proxyNode := nodeID == r.active
	for _, k := range keys {
		// §5: оценки прежней сети не участвуют в ранжировании новой.
		// Пустая сеть сессии (детектор не подключён, тесты) и ключи без
		// NetworkID — общий контекст, а не «другая сеть».
		if !networkKeyMatches(k.NetworkID, networkID) {
			continue
		}
		if string(k.NodeID) == nodeID {
			out = append(out, k)
			continue
		}
		if proxyNode && k.Path == "proxy" && (k.NodeID == "proxy" || k.NodeID == "") {
			out = append(out, k)
		}
	}
	return out
}

// networkKeyMatches — ключ трекера относится к текущей сети сессии.
// Реальные ключи сети имеют префикс "net-" (NetworkKey/OfflineNetworkKey):
// только пара разных реальных ключей означает «другая сеть». Пустые,
// сессионные и синтетические идентификаторы (сессия без детектора, тесты)
// считаются общим контекстом.
func networkKeyMatches(keyNetwork, sessionNetwork string) bool {
	if keyNetwork == sessionNetwork || keyNetwork == "" || sessionNetwork == "" {
		return true
	}
	if !strings.HasPrefix(keyNetwork, "net-") || !strings.HasPrefix(sessionNetwork, "net-") {
		return true
	}
	return false
}

// candidatesLocked — кандидаты пула из метаданных каталога с оценкой из
// истории трекера (Score по сравнимым метрикам узла).
func (r *nodeRouter) candidatesLocked(tr *quality.Tracker, now time.Time, networkID string) []nodepool.Candidate {
	out := make([]nodepool.Candidate, 0, len(r.order))
	aggs := make(map[string]nodeAgg, len(r.order))
	maxGP := 0.0
	for _, id := range r.order {
		m := r.metas[id]
		if m.stale != "" {
			continue
		}
		c := nodepool.Candidate{
			ID: id, Pinned: m.pinned, Explicit: m.explicit, ProfileAllowed: true,
			Protocols: append([]string(nil), m.protocols...), UDP: m.udp,
			Engine: m.engine, PackageOK: m.packageOK, PackageExpiresAt: m.expires,
		}
		if tr != nil {
			if agg, ok := aggregateMetrics(tr, r.keysForNodeLocked(tr, id, networkID), now); ok {
				aggs[id] = agg
				c.LastUsed = agg.observed
				if agg.metrics.Goodput.Valid && agg.metrics.Goodput.Value > maxGP {
					maxGP = agg.metrics.Goodput.Value
				}
			}
		}
		out = append(out, c)
	}
	if tr != nil && maxGP > 0 {
		for i := range out {
			agg, ok := aggs[out[i].ID]
			if !ok {
				continue
			}
			if sc, sok := quality.Score(agg.metrics, maxGP, true, quality.ClassGeneral); sok {
				out[i].Score, out[i].HasScore = sc, true
			}
		}
	}
	return out
}

// engineReady — движок подтверждён (старт + проверка пути). Единственный
// запускаемый кандидат проходит NextStart → MarkReady(gen, true) только для
// реально работающего узла; прочие кандидаты, рассмотренные NextStart,
// помечаются failed (не запускались) и после cooldown снова cold.
func (r *nodeRouter) engineReady(a *AdaptiveSession) {
	if a == nil || r == nil {
		return
	}
	now := r.now()
	if !r.confirmNode(a, r.engine, true, now) {
		return
	}
	prev := ""
	if r.owner != nil {
		prev = r.owner.rememberActiveNode(r.engine)
	}
	if prev != r.engine {
		r.publishNodeChanged(a, now, "node", prev, r.engine, "engine_ready")
	}
}

// engineStartFailed — старт движка не подтверждён: узел не Ready.
func (r *nodeRouter) engineStartFailed(a *AdaptiveSession) {
	if a == nil || r == nil {
		return
	}
	r.confirmNode(a, r.engine, false, r.now())
}

// confirmNode проводит кандидата через NextStart до node и подтверждает
// готовность (transferConfirmed=true — реальный успешный старт/передача).
func (r *nodeRouter) confirmNode(a *AdaptiveSession, node string, transferConfirmed bool, now time.Time) bool {
	if a == nil {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed || r.pool == nil {
		return false
	}
	if m, ok := r.metas[node]; !ok || m.stale != "" {
		return false
	}
	p := r.pool
	p.Offer(r.candidatesLocked(a.qualityTracker(), now, a.networkID()))
	for i := 0; i < len(r.order)+1; i++ {
		id, gen, ok := p.NextStart()
		if !ok {
			return false
		}
		if id == node {
			if !transferConfirmed {
				_ = p.MarkDegraded(id, gen, "ready без подтверждения реальной передачи")
				return false
			}
			if err := p.MarkReady(id, gen, true); err != nil {
				return false
			}
			r.active = p.ActiveNode()
			return true
		}
		// Движок один: прочие кандидаты NextStart не запускаются; короткий
		// cooldown не даёт повторно выбирать их в этом же проходе.
		_ = p.MarkFailed(id, gen, errNodeNotSelected)
	}
	return false
}

// pathCandidatesLocked — кандидаты качества для выхода direct/proxy.
func (r *nodeRouter) pathCandidatesLocked(a *AdaptiveSession, tr *quality.Tracker, now time.Time, scope quality.Key) []quality.Candidate {
	paths := []string{"direct", "proxy"}
	if a != nil {
		if !a.policy.DirectAllowed {
			paths = []string{"proxy"}
		}
		if !a.policy.ProxyAllowed || a.mainOutboundIsDirect() {
			paths = []string{"direct"}
		}
	}
	out := make([]quality.Candidate, 0, len(paths))
	for _, p := range paths {
		k := scope
		k.Path = p
		k.NodeID = quality.NodeID(p)
		agg, ok := aggregateMetrics(tr, []quality.Key{k}, now)
		if !ok {
			continue
		}
		transport := scope.Protocol
		if transport == "" {
			transport = "tcp"
		}
		out = append(out, quality.Candidate{
			NodeID: quality.NodeID(p), Intent: intentPath, ProbeKind: "passive",
			ObservedAt: agg.observed, Samples: agg.samples, Metrics: agg.metrics,
			Class: quality.ClassGeneral, Direct: p == "direct",
			Transport: transport, WindowID: passiveRankWindow(a, now),
		})
	}
	return out
}

// pathDirectHealthy — прямой выход не деградировал по классификатору.
func pathDirectHealthy(a *AdaptiveSession, now time.Time, k quality.Key) bool {
	if a == nil || a.tracker == nil || a.classifier == nil {
		return true
	}
	seen, ok := a.tracker.LastSeen(k, now)
	if !ok || now.Sub(seen) > qualityWindow {
		return true
	}
	switch a.classifier.Snapshot(k, quality.DirDownload).State {
	case quality.StateSuspect, quality.StateDegraded, quality.StateRecovering:
		return false
	}
	return true
}

func candidateGoodput(cands []quality.Candidate, current string) (cur, bestOther float64) {
	for _, c := range cands {
		if !c.Metrics.Goodput.Valid {
			continue
		}
		if string(c.NodeID) == current {
			cur = c.Metrics.Goodput.Value
		} else if c.Metrics.Goodput.Value > bestOther {
			bestOther = c.Metrics.Goodput.Value
		}
	}
	return cur, bestOther
}

// pathGateLocked — automation-выключатели для автопереключения пути нового
// потока. Пустой результат — можно; иначе причина блокировки.
// pinnedID returns the manually pinned node under the router lock.
func (r *nodeRouter) pinnedID() string {
	if r == nil {
		return ""
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.pinned
}

func (r *nodeRouter) pathGateLocked(a *AdaptiveSession, current, winner string) string {
	if !effectiveBool(a.switches(), automation.SwitchSelectPath) {
		return "select_path_off"
	}
	if !effectiveBool(a.switches(), automation.SwitchSwitchNode) {
		return "switch_node_off"
	}
	if effectiveBool(a.switches(), automation.SwitchAskBeforeSwitch) {
		return "ask_before_switch"
	}
	if !effectiveBool(a.switches(), automation.SwitchSelectNode) {
		return "select_node_off"
	}
	if current == "direct" && winner == "proxy" {
		if !effectiveBool(a.switches(), automation.SwitchFallback) {
			return "fallback_off"
		}
		if !effectiveBool(a.switches(), automation.SwitchMultiNode) {
			return "multi_node_off"
		}
	}
	return ""
}

// nodeGateLocked — automation-выключатели для автопереключения узла пула.
func (r *nodeRouter) nodeGateLocked(a *AdaptiveSession) string {
	if !effectiveBool(a.switches(), automation.SwitchSelectPath) {
		return "select_path_off"
	}
	if !effectiveBool(a.switches(), automation.SwitchSelectNode) {
		return "select_node_off"
	}
	if !effectiveBool(a.switches(), automation.SwitchSwitchNode) {
		return "switch_node_off"
	}
	if effectiveBool(a.switches(), automation.SwitchAskBeforeSwitch) {
		return "ask_before_switch"
	}
	if !effectiveBool(a.switches(), automation.SwitchMultiNode) {
		return "multi_node_off"
	}
	return ""
}

// rankPaths — решение quality.Rank для выхода НОВЫХ потоков. Возвращает
// итоговый путь (direct/proxy), причину и признак смены. Метрики — из
// реального Tracker (path-ключи direct/proxy); при неуверенности/равенстве
// остаётся текущий путь. pin/explicit узел: автосмена пути не делается.
func (r *nodeRouter) rankPaths(a *AdaptiveSession, now time.Time, base string, keys ...quality.Key) (string, string, bool) {
	return r.rankPathsMode(a, now, base, true, keys...)
}

// rankPathsMode is the shared path ranking decision. apply=false returns the
// same decision without mutating endpoint/rank state, switch budget or events.
func (r *nodeRouter) rankPathsMode(a *AdaptiveSession, now time.Time, base string, apply bool, keys ...quality.Key) (string, string, bool) {
	if a == nil || r == nil {
		return base, "", false
	}
	if base != "direct" && base != "proxy" {
		return base, "", false
	}
	tr := a.qualityTracker()
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return base, "", false
	}
	if r.pinned != "" {
		return base, "pinned", false
	}
	if !effectiveBool(a.switches(), automation.SwitchPassive) {
		// passive=false: пассивные наблюдения не меняют маршрут.
		return base, "passive_off", false
	}
	if len(keys) == 0 {
		return base, "missing_scope", false
	}
	scope := keys[0]
	state := r.endpoints[scope]
	if state != nil && now.Sub(state.seen) > 10*time.Minute {
		if apply {
			delete(r.endpoints, scope)
		}
		state = nil
	}
	if base == "proxy" && state == nil {
		return base, "", false
	}
	cands := r.pathCandidatesLocked(a, tr, now, scope)
	if len(cands) < 2 {
		return base, "", false
	}
	rankState := quality.NewRankState()
	currentPath := ""
	if state != nil {
		currentPath = state.path
		if apply {
			rankState = state.rank
		} else if state.rank != nil {
			rankState = state.rank.Clone()
		}
	} else {
		if !apply {
			live := 0
			for _, v := range r.endpoints {
				if now.Sub(v.seen) <= 10*time.Minute {
					live++
				}
			}
			if live >= 1024 {
				return base, "capacity", false
			}
		} else {
			if r.endpoints == nil {
				r.endpoints = map[quality.Key]*endpointRank{}
			}
			if len(r.endpoints) >= 1024 {
				for k, v := range r.endpoints {
					if now.Sub(v.seen) > 10*time.Minute {
						delete(r.endpoints, k)
					}
				}
				if len(r.endpoints) >= 1024 {
					return base, "capacity", false
				}
			}
			state = &endpointRank{rank: quality.NewRankState()}
			r.endpoints[scope] = state
			rankState = state.rank
		}
	}
	if apply && state != nil {
		state.seen = now
	}
	current := currentPath
	if current == "" || (current != base && r.pathGateLocked(a, base, current) != "") {
		current = base
	}
	curGP, altGP := candidateGoodput(cands, current)
	profile := a.qualityProfile()
	cfg := quality.RankConfig{
		Now:              now,
		AllowSwitch:      true,
		PreferDirect:     a.policy.PreferDirect && current == "direct",
		DirectHealthy:    pathDirectHealthy(a, now, scope),
		SpeedCriteriaMet: !(altGP > curGP) || quality.AlternativeSufficient(curGP, altGP, quality.ClassGeneral),
		State:            rankState,
		Profile:          profile,
		RequireWindows:   profile != nil,
	}
	winner, changed, why := quality.Rank(quality.NodeID(current), cands, cfg)
	w := string(winner)
	if w != "direct" && w != "proxy" {
		w = current
	}
	if !changed || w == current {
		return current, why, false
	}
	if blocked := r.pathGateLocked(a, current, w); blocked != "" {
		if apply {
			a.publishRankBlocked(now, blocked, "path", current, w, why, cands...)
		}
		return current, blocked, false
	}
	if r.switchBud != nil {
		if blocked := r.switchBud.BlockReason(now, false); blocked != "" {
			if apply {
				a.publishRankBlocked(now, blocked, "path", current, w, why, cands...)
			}
			return current, blocked, false
		}
	}
	if !apply {
		return w, why, true
	}
	r.path = w
	state.path = w
	if r.switchBud != nil {
		r.switchBud.RecordSwitch(now)
	}
	r.publishNodeChanged(a, now, "path", current, w, "rank:"+why, cands...)
	return w, why, true
}

// nodeCandidatesLocked — кандидаты ранжирования узлов пула: текущий узел и
// готовые незакреплённые узлы с историей (NodeID-ключи трекера).
func (r *nodeRouter) nodeCandidatesLocked(tr *quality.Tracker, snap nodepool.Snapshot, current string, now time.Time, networkID string) []quality.Candidate {
	out := make([]quality.Candidate, 0, len(snap.Nodes))
	for _, n := range snap.Nodes {
		m, known := r.metas[n.ID]
		if !known || m.stale != "" {
			continue
		}
		if n.ID != current && n.Status != nodepool.StatusReady {
			continue
		}
		if n.ID != current && (m.pinned || m.explicit) {
			continue // чужие закреплённые узлы не цель автоподмены
		}
		agg, ok := aggregateMetrics(tr, r.keysForNodeLocked(tr, n.ID, networkID), now)
		if !ok {
			continue
		}
		out = append(out, quality.Candidate{
			NodeID: quality.NodeID(n.ID), Intent: intentNode, ProbeKind: "passive",
			ObservedAt: agg.observed, Samples: agg.samples, Metrics: agg.metrics,
			Class: quality.ClassGeneral, Transport: "tcp",
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].NodeID < out[j].NodeID })
	return out
}

// activeDegradedLocked — подтверждённый движковый узел деградировал: статус
// пула degraded/failed либо классификатор по его ключам в StateDegraded.
func (r *nodeRouter) activeDegradedLocked(a *AdaptiveSession, snap nodepool.Snapshot) bool {
	if r.active == "" {
		return false
	}
	for _, n := range snap.Nodes {
		if n.ID == r.active && (n.Status == nodepool.StatusDegraded || n.Status == nodepool.StatusFailed) {
			return true
		}
	}
	if a.classifier != nil && a.tracker != nil {
		for _, k := range r.keysForNodeLocked(a.tracker, r.active, a.networkID()) {
			if a.classifier.Snapshot(k, quality.DirDownload).State == quality.StateDegraded {
				return true
			}
		}
	}
	return false
}

// evaluateNodes — такт пула: обновить оценки/статусы, закрыть отстоявшиеся
// draining-узлы, при необходимости переключить основной узел по quality.Rank
// (с удержанием 120 с при деградации и бюджетом неаварийных переключений).
func (r *nodeRouter) evaluateNodes(a *AdaptiveSession, now time.Time) {
	if a == nil || r == nil {
		return
	}
	tr := a.qualityTracker()
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed || r.pool == nil {
		return
	}
	p := r.pool
	networkID := a.networkID()
	p.Offer(r.candidatesLocked(tr, now, networkID))
	p.Tick()
	if r.active == "" {
		if cur := p.ActiveNode(); cur != "" {
			r.active = cur
		}
	}
	snap := p.Snapshot()
	current := p.ActiveNode()
	if current == "" {
		current = r.active
	}
	if current != r.active {
		r.active = current
	}
	cands := r.nodeCandidatesLocked(tr, snap, current, now, networkID)
	if len(cands) < 2 {
		r.degradeSince = time.Time{}
		return
	}
	win := passiveRankWindow(a, now)
	for i := range cands {
		cands[i].WindowID = win
	}
	degraded := r.activeDegradedLocked(a, snap)
	curGP, altGP := candidateGoodput(cands, current)
	profile := a.qualityProfile()
	cfg := quality.RankConfig{
		Now:              now,
		AllowSwitch:      true,
		PinnedNode:       quality.NodeID(r.pinned),
		State:            r.nodeRank,
		SpeedCriteriaMet: !(altGP > curGP) || quality.AlternativeSufficient(curGP, altGP, quality.ClassGeneral),
		Profile:          profile,
		RequireWindows:   profile != nil,
	}
	if degraded {
		if r.degradeSince.IsZero() {
			r.degradeSince = now
		}
		// Критерии quality/degrade: удержание 120 с и выигрыш ≥25% при
		// достижении минимального уровня класса.
		if now.Sub(r.degradeSince) < qualityDegradeHold {
			return
		}
		cfg.SpeedCriteriaMet = quality.AlternativeSufficient(curGP, altGP, quality.ClassGeneral)
		// Удержание 120 с — уже гистерезис деградации; отдельные три оценки
		// нужны обычной оптимизации, а не аварийной замене деградировавшего узла.
		cfg.NeededEvaluations = 1
	} else {
		r.degradeSince = time.Time{}
	}
	winner, changed, why := quality.Rank(quality.NodeID(current), cands, cfg)
	w := string(winner)
	if !changed || w == current {
		return
	}
	if blocked := r.nodeGateLocked(a); blocked != "" {
		a.publishRankBlocked(now, blocked, "node", current, w, why, cands...)
		return
	}
	if r.switchBud != nil {
		if blocked := r.switchBud.BlockReason(now, false); blocked != "" {
			a.publishRankBlocked(now, blocked, "node", current, w, why, cands...)
			return
		}
	}
	var gen uint64
	found := false
	for _, n := range snap.Nodes {
		if n.ID == w {
			gen, found = n.Generation, true
			break
		}
	}
	if !found {
		return
	}
	if err := p.Switch(w, gen); err != nil {
		return
	}
	r.active = w
	r.degradeSince = time.Time{}
	if r.switchBud != nil {
		r.switchBud.RecordSwitch(now)
	}
	r.publishNodeChanged(a, now, "node", current, w, "rank:"+why, cands...)
}

// acquireFlow выдаёт lease потоку на узел: для пути proxy — подтверждённый
// движковый узел (или закреплённый, если он же обслуживает движок). Ошибки
// пула не ломают пересылку: поток продолжает идти прежним путём.
func (r *nodeRouter) acquireFlow(a *AdaptiveSession, flowID uint64, now time.Time) error {
	if r == nil || a == nil || flowID == 0 {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.acquireFlowLocked(a, flowID, now)
}

func (r *nodeRouter) acquireFlowLocked(a *AdaptiveSession, flowID uint64, now time.Time) error {
	if r == nil || a == nil || flowID == 0 || r.closed || r.pool == nil {
		return nil
	}
	if _, ok := r.flows[flowID]; ok {
		return nil
	}
	p := r.pool
	p.Offer(r.candidatesLocked(a.qualityTracker(), now, a.networkID()))
	req := nodepool.AcquireRequest{FlowID: flowLeaseFlowID(flowID), CurrentNode: r.active}
	if r.pinned != "" && r.pinned == r.active {
		req.PinnedNode = r.pinned
	}
	lease, err := p.Acquire(req)
	if err != nil {
		return err
	}
	r.flows[flowID] = lease.ID
	r.flowNodes[flowID] = lease.NodeID
	r.flowUpstream[flowID] = "proxy"
	return nil
}

func flowLeaseFlowID(flowID uint64) string {
	return "flow-" + strconv.FormatUint(flowID, 10)
}

func (r *nodeRouter) releaseFlowLocked(flowID uint64) {
	lid, ok := r.flows[flowID]
	if ok && r.pool != nil && lid != "" && !strings.HasPrefix(lid, "exit:") {
		_ = r.pool.Release(lid)
	}
	delete(r.flows, flowID)
	delete(r.flowNodes, flowID)
	delete(r.flowUpstream, flowID)
}

// releaseFlow освобождает lease потока; повторный вызов безопасен.
func (r *nodeRouter) releaseFlow(flowID uint64) {
	if r == nil || flowID == 0 {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.releaseFlowLocked(flowID)
}

// bindFlow ties a flow reservation to the upstream tag that actually served
// the connection, releasing an unused primary reservation when fallback wins.
func (r *nodeRouter) bindFlow(a *AdaptiveSession, flowID uint64, upstream, nodeID string, now time.Time) {
	if r == nil || a == nil || flowID == 0 {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return
	}
	if current, ok := r.flowUpstream[flowID]; ok && current == upstream {
		if upstream == "proxy" && r.flows[flowID] == "" {
			_ = r.acquireFlowLocked(a, flowID, now)
		}
		if upstream != "direct" && upstream != "proxy" && r.flows[flowID] == "" {
			r.flows[flowID] = "exit:" + upstream
		}
		return
	}
	r.releaseFlowLocked(flowID)
	r.flowUpstream[flowID] = upstream
	switch upstream {
	case "direct":
		return
	case "proxy":
		_ = r.acquireFlowLocked(a, flowID, now)
		return
	}
	id := nodeID
	if id == "" {
		id = upstream
	}
	r.flowNodes[flowID] = id
	if r.pool != nil {
		// Keep the destination visible as a non-ready reservation. Readiness
		// and a real lease are issued only after a confirmed payload reply.
		r.pool.Offer(r.candidatesLocked(a.qualityTracker(), now, a.networkID()))
	}
	r.flows[flowID] = "exit:" + upstream
}

// confirmFlow promotes a reserved alternate flow only after its first payload
// reply. Until then the exit must not become ready or displace ready nodes.
func (r *nodeRouter) confirmFlow(a *AdaptiveSession, flowID uint64, upstream string) {
	if r == nil || a == nil || flowID == 0 || upstream == "" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return
	}
	if current, ok := r.flowUpstream[flowID]; !ok || current != upstream {
		return
	}
	switch upstream {
	case "direct":
		return
	case "proxy":
		if r.flows[flowID] == "" {
			_ = r.acquireFlowLocked(a, flowID, a.now())
		}
		return
	}
	id := r.flowNodes[flowID]
	if id == "" {
		id = upstream
	}
	if r.pool != nil {
		r.pool.Offer(r.candidatesLocked(a.qualityTracker(), a.now(), a.networkID()))
		meta, known := r.metas[id]
		if known && meta.stale == "" {
			if err := r.pool.ConfirmTransfer(id, true); err == nil {
				if lease, err := r.pool.Acquire(nodepool.AcquireRequest{FlowID: flowLeaseFlowID(flowID), PinnedNode: id, CurrentNode: id}); err == nil {
					r.flows[flowID] = lease.ID
					r.flowNodes[flowID] = id
					return
				}
			}
		}
	}
	if r.flows[flowID] == "" {
		r.flows[flowID] = "exit:" + upstream
	}
}

func (r *nodeRouter) failFlow(flowID uint64, upstream string) {
	if r == nil || flowID == 0 || upstream == "" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if current, ok := r.flowUpstream[flowID]; ok && current == upstream {
		r.releaseFlowLocked(flowID)
	}
}

// tick — продвинуть время пула (закрытие draining после 60 с покоя,
// cooldown, тайм-аут starting). События пула пока не публикуются отдельно:
// изменения активного узла идут через node.changed.
func (r *nodeRouter) tick(now time.Time) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed || r.pool == nil {
		return
	}
	r.pool.Tick()
	_ = now
}

// resetNetworkEstimates сбрасывает привязанные к прежней сети оценки
// ранжирования (§5): гистерезис путей и узлов, выбранный путь, удержание
// деградации и бюджет переключений. Активный/закреплённый узел и политика
// сохраняются; пул и его lease не пересоздаются.
func (r *nodeRouter) resetNetworkEstimates(cfg quality.ClassifierConfig) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return
	}
	r.endpoints = nil
	r.nodeRank = quality.NewRankState()
	r.path = ""
	r.degradeSince = time.Time{}
	r.switchBud = quality.NewSwitchBudget(cfg)
}

// close закрывает пул (lease освобождаются), идемпотентно.
func (r *nodeRouter) close() {
	if r == nil {
		return
	}
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return
	}
	r.closed = true
	p := r.pool
	r.mu.Unlock()
	if p != nil {
		p.Close()
	}
}

// rankCandidatesView — кандидаты ранжирования в форме события: выход/узел,
// число отсчётов, окно, время наблюдения, выбран и метрики ТОЛЬКО при
// наличии измерения (goodput_bps — Б/с, rtt_ms/jitter_ms — мс, loss — доля):
// отсутствие измерения — поля нет (не null и не 0).
func rankCandidatesView(cands []quality.Candidate, selected string) []map[string]any {
	out := make([]map[string]any, 0, len(cands))
	for _, c := range cands {
		m := map[string]any{
			"exit":        string(c.NodeID),
			"selected":    string(c.NodeID) == selected,
			"samples":     c.Samples,
			"window":      c.WindowID,
			"observed_ms": c.ObservedAt.UnixMilli(),
		}
		if c.Metrics.Goodput.Valid {
			m["goodput_bps"] = c.Metrics.Goodput.Value
		}
		if c.Metrics.RTTMS.Valid {
			m["rtt_ms"] = c.Metrics.RTTMS.Value
		}
		if c.Metrics.JitterMS.Valid {
			m["jitter_ms"] = c.Metrics.JitterMS.Value
		}
		if c.Metrics.Loss.Valid {
			m["loss"] = c.Metrics.Loss.Value
		}
		out = append(out, m)
	}
	return out
}

// publishNodeChanged публикует неблокирующее событие node.changed с
// old/new/reason/generation/timestamp (формат как у quality.degraded) и
// кандидатами ранжирования (cands — для rank-переключений пути/узла).
func (r *nodeRouter) publishNodeChanged(a *AdaptiveSession, now time.Time, scope, oldID, newID, reason string, cands ...quality.Candidate) {
	if a == nil || a.owner == nil || a.owner.bus == nil || oldID == newID {
		return
	}
	gen := a.Epoch()
	if r != nil && r.pool != nil {
		gen = r.pool.Snapshot().Generation
	}
	data := map[string]any{
		"type":          "node.changed",
		"scope":         scope,
		"old":           oldID,
		"new":           newID,
		"reason":        reason,
		"choice_reason": reason,
		"reject_reason": "",
		"goodput_unit":  "bytes/s",
		"candidates":    rankCandidatesView(cands, newID),
		"generation":    gen,
		"epoch":         a.Epoch(),
		"timestamp":     now.UTC().Format(time.RFC3339Nano),
		"timestamp_ms":  now.UnixMilli(),
	}
	a.owner.bus.Publish("node.changed", data)
}

// publishRankBlocked — предупреждение routing.action_required, когда
// quality.Rank нашёл лучший узел/путь, но автоматическое переключение
// запрещено выключателем automation или исчерпан бюджет (дедуп 30 с).
// cands — кандидаты ранжирования с метриками (для причин выбора/отказа).
func (a *AdaptiveSession) publishRankBlocked(now time.Time, blocked, scope, oldID, newID, why string, cands ...quality.Candidate) bool {
	if a == nil || a.owner == nil || a.owner.bus == nil {
		return false
	}
	data := map[string]any{
		"type":            "routing.action_required",
		"timestamp":       now.UTC().Format(time.RFC3339Nano),
		"timestamp_ms":    now.UnixMilli(),
		"reason":          reasonQualityRank,
		"blocked_by":      blocked,
		"scope":           "adaptive",
		"rank_scope":      scope,
		"old_decision":    oldID,
		"new_decision":    newID,
		"rank_reason":     why,
		"choice_reason":   "rank:" + why,
		"reject_reason":   blocked,
		"goodput_unit":    "bytes/s",
		"candidates":      rankCandidatesView(cands, newID),
		"correlation_id":  a.nextCorrelation(now),
		"policy_revision": a.PolicyRevision(),
		"generation":      a.Epoch(),
		"allowed_actions": []string{actionChangeProfile, actionIgnore},
		"ttl_ms":          qualityActionTTL.Milliseconds(),
	}
	return a.publishQuality("routing.action_required", reasonQualityRank+"|"+blocked+"|"+scope+"|"+oldID+"|"+newID, data)
}

// snapshot — состояние пула для reachability.status/routing.state.
func (r *nodeRouter) snapshot() map[string]any {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	out := map[string]any{
		"enabled": r.pool != nil, "active_node": "", "ready": 0, "draining": 0,
		"starting": 0, "degraded": 0, "path": r.path, "pinned_node": r.pinned,
		"closed": r.closed,
	}
	if r.pool == nil {
		return out
	}
	snap := r.pool.Snapshot()
	ready, draining, starting, degraded, failed, cold := 0, 0, 0, 0, 0, 0
	nodes := make([]any, 0, len(snap.Nodes))
	for _, n := range snap.Nodes {
		switch n.Status {
		case nodepool.StatusReady:
			ready++
		case nodepool.StatusDraining:
			draining++
		case nodepool.StatusStarting:
			starting++
		case nodepool.StatusDegraded:
			degraded++
		case nodepool.StatusFailed:
			failed++
		case nodepool.StatusCold:
			cold++
		}
		nodes = append(nodes, map[string]any{
			"id": n.ID, "status": string(n.Status), "generation": n.Generation,
			"leases": n.Leases, "pinned": n.Pinned, "score": n.Score, "has_score": n.HasScore,
		})
	}
	out["active_node"] = r.pool.ActiveNode()
	out["ready"] = ready
	out["draining"] = draining
	out["starting"] = starting
	out["degraded"] = degraded
	out["failed"] = failed
	out["cold"] = cold
	out["max_ready"] = snap.MaxReady
	out["generation"] = snap.Generation
	out["closed"] = snap.Closed || r.closed
	out["nodes"] = nodes
	return out
}

func (a *AdaptiveSession) rankedPath(base, target string, udp bool) string {
	return a.rankedPathMode(base, target, udp, true)
}

func (a *AdaptiveSession) rankedPathMode(base, target string, udp, apply bool) string {
	if a == nil || a.nr == nil {
		return base
	}
	k, ok := a.qualityKey(target, "direct", udp)
	if !ok {
		return base
	}
	var winner string
	if apply {
		winner, _, _ = a.nr.rankPaths(a, a.now(), base, k)
	} else {
		winner, _, _ = a.nr.rankPathsMode(a, a.now(), base, false, k)
	}
	if winner == "direct" || winner == "proxy" {
		return winner
	}
	return base
}

func (a *AdaptiveSession) acquireProxyLease(flowID uint64) {
	if a == nil || a.nr == nil || flowID == 0 {
		return
	}
	_ = a.nr.acquireFlow(a, flowID, a.now())
}

// ReleaseFlow освобождает lease потока relay (вызывается при закрытии/
// окончательном отказе потока flowproxy; не зависит от passive).
func (a *AdaptiveSession) ReleaseFlow(flowID uint64) {
	if a == nil || flowID == 0 {
		return
	}
	a.releaseFlowAllowance(flowID)
	a.releasePolicyFlowReservations(flowID, "")
	if a.nr == nil {
		return
	}
	a.nr.releaseFlow(flowID)
}

// BindFlowUpstream binds a relay flow reservation to the actually selected
// upstream (proxy, direct or a named alternate exit).
func (a *AdaptiveSession) BindFlowUpstream(flowID uint64, upstream string) {
	if a == nil || flowID == 0 || upstream == "" {
		return
	}
	a.releasePolicyFlowReservations(flowID, upstream)
	if a.nr == nil {
		return
	}
	nodeID := ""
	for _, x := range a.altSnapshot().candidates {
		if x.Tag == upstream {
			nodeID = x.ID
			break
		}
	}
	a.nr.bindFlow(a, flowID, upstream, nodeID, a.now())
}

// ConfirmFlowUpstream promotes a flow reservation after a confirmed payload
// reply, issuing a real lease and marking the configured exit ready.
func (a *AdaptiveSession) ConfirmFlowUpstream(flowID uint64, upstream string) {
	if a == nil || flowID == 0 || upstream == "" {
		return
	}
	if a.nr == nil {
		return
	}
	a.nr.confirmFlow(a, flowID, upstream)
}

// FailFlowUpstream releases a reservation when its planned/actual candidate
// fails before a usable upstream is established.
func (a *AdaptiveSession) FailFlowUpstream(flowID uint64, upstream string) {
	if a == nil || a.nr == nil || flowID == 0 {
		return
	}
	a.nr.failFlow(flowID, upstream)
}

// engineStartFailed — старт движка не подтверждён: узел пула не Ready.
func (a *AdaptiveSession) engineStartFailed() {
	if a == nil || a.nr == nil {
		return
	}
	a.nr.engineStartFailed(a)
}

func (a *AdaptiveSession) closeRouter() {
	if a == nil || a.nr == nil {
		return
	}
	a.nr.close()
}

func (a *AdaptiveSession) nodePoolSnapshot() map[string]any {
	if a == nil || a.nr == nil {
		return nil
	}
	return a.nr.snapshot()
}

// poolStateSnapshot — блок pool для reachability.status и routing.state.
func (s *Server) poolStateSnapshot() map[string]any {
	if a := s.liveReach.Load(); a != nil && a.nr != nil {
		if sn := a.nr.snapshot(); sn != nil {
			return sn
		}
	}
	return map[string]any{"enabled": false, "active_node": "", "ready": 0, "draining": 0}
}

func (s *Server) rememberActiveNode(node string) string {
	s.nodeMu.Lock()
	defer s.nodeMu.Unlock()
	prev := s.activeNodeSeen
	s.activeNodeSeen = node
	return prev
}

func (s *Server) closeLivePool() {
	if a := s.liveReach.Load(); a != nil {
		a.closeRouter()
	}
}
