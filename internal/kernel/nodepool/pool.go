// Package nodepool — пул узлов VPN: lease, поколения, статусы, лимиты,
// draining и закрепление потоков (план автоматизации, §7 «Выбор VPN и
// закрепление потоков»).
//
// Пакет — чистая машина состояний: без ОС, процессов, сокетов и таймеров.
// Всё внешнее (запуск исполнителя, подтверждение реальной передачи, проверка
// loopback и владельца) подаётся вызывающим кодом: NextStart лишь выдаёт
// кандидата и новое поколение, MarkReady(..., true) подтверждает, что путь
// реально передал данные.
//
// Модель:
//   - Offer только регистрирует прошедших фильтр кандидатов холодными узлами
//     (discovery не подключает каждый сервер).
//   - NextStart запускает один кандидат за раз (одновременно не больше одного
//     starting); из истории рассматриваются не более MaxCandidates (3).
//   - готовых узлов не больше MaxReady (по умолчанию 2, предел 4);
//     закреплённые (Pinned/Explicit или с закреплёнными lease) не вытесняются:
//     если слоты заняты ими, запуск и замена откладываются (ok=false/ErrDeferred).
//   - новый выход попадает в выбор только после MarkReady(gen, true);
//     без подтверждения передачи узел становится degraded, не ready.
//   - cooldown после сбоя фиксированный: CooldownUntil = now + Config.Cooldown.
//   - Switch переводит старый выход в draining: новые lease туда не выдаются,
//     закрытие — после освобождения последнего lease и DrainIdle (60 с) покоя.
//   - Close закрывает все узлы и помечает все lease освобождёнными.
//
// Все методы потокобезопасны (одна sync.Mutex). Lease, Candidate, NodeState,
// Snapshot и Event — значимые типы-снимки: Acquire возвращает Lease по
// значению (копию), поэтому менять его поля у вызывающего бессмысленно;
// актуальное состояние lease даёт Pool.Lease, а освобождение — Release.
package nodepool

import (
	"errors"
	"fmt"
	"sort"
	"sync"
	"time"
)

// Status — статус узла пула.
type Status string

const (
	StatusCold     Status = "cold"     // зарегистрирован, не запущен
	StatusStarting Status = "starting" // исполнитель запускается, ждём MarkReady
	StatusReady    Status = "ready"    // подтверждён реальной передачей
	StatusDegraded Status = "degraded" // не готов: сбой или нет подтверждения передачи
	StatusDraining Status = "draining" // выведен из выбора, ждём освобождения lease и покоя
	StatusFailed   Status = "failed"   // сбой, лежит в cooldown
)

// Типы событий пула (выдаются через Tick).
const (
	EventNodeStarting    = "node_starting"
	EventNodeReady       = "node_ready"
	EventNodeDegraded    = "node_degraded"
	EventNodeFailed      = "node_failed"
	EventNodeDraining    = "node_draining"
	EventNodeDrained     = "node_drained"
	EventNodeCooldownEnd = "node_cooldown_end"
)

const (
	defaultMaxReady        = 2
	absoluteMaxReady       = 4
	defaultMaxCandidates   = 3
	defaultDrainIdle       = 60 * time.Second
	defaultCooldown        = 30 * time.Second
	defaultStartingTimeout = 30 * time.Second
	defaultProtocol        = "tcp"
	maxPendingEvents       = 1024
)

// Ошибки пула.
var (
	ErrClosed            = errors.New("nodepool: пул закрыт")
	ErrNoReady           = errors.New("nodepool: нет готового узла")
	ErrPinnedUnavailable = errors.New("nodepool: закреплённый узел недоступен")
	ErrDeferred          = errors.New("nodepool: готовые слоты заняты закреплёнными узлами, замена отложена")
	ErrDuplicate         = errors.New("nodepool: поток уже держит lease на другом узле")
	ErrStaleGeneration   = errors.New("nodepool: устаревшее поколение")
	ErrUnknownNode       = errors.New("nodepool: неизвестный узел")
	ErrUnknownLease      = errors.New("nodepool: неизвестный lease")
	ErrLeaseReleased     = errors.New("nodepool: lease уже освобождён")
	ErrInvalidState      = errors.New("nodepool: недопустимое состояние узла")
	ErrInvalidFlow       = errors.New("nodepool: пустой идентификатор потока")
	ErrMaxReady          = errors.New("nodepool: MaxReady больше допустимого максимума")
)

// Candidate — кандидат в пул (строка каталога + история).
//
// ProfileAllowed=false, PackageOK=false, пустой/неподходящий Protocols,
// неподходящий Engine, истёкший PackageExpiresAt и будущий CooldownUntil
// отсеиваются в Offer. Нулевой PackageExpiresAt — срок не ограничен.
type Candidate struct {
	ID               string
	Pinned           bool      // закреплён пользователем: не вытесняется и не отдаётся авто-потокам
	Explicit         bool      // явный выбор сервера: не вытесняется и не отдаётся авто-потокам
	ProfileAllowed   bool      // профиль разрешает этот узел
	Protocols        []string  // поддерживаемые протоколы: "tcp", "udp"
	UDP              bool      // есть поддержка UDP
	Engine           string    // совместимый движок
	PackageOK        bool      // пакет/подписка доступны
	PackageExpiresAt time.Time // срок действия пакета; zero — без ограничения
	Score            float64   // оценка из истории (больше — лучше)
	HasScore         bool      // есть ли история для Score
	LastUsed         time.Time
	CooldownUntil    time.Time // пауза из истории кандидата
}

// Config — параметры пула. Нулевые значения получают значения по умолчанию.
type Config struct {
	MaxReady        int              // по умолчанию 2; больше MaxReadyLimit — ошибка
	MaxReadyLimit   int              // по умолчанию и максимум 4
	MaxCandidates   int              // по умолчанию 3
	DrainIdle       time.Duration    // по умолчанию 60 с
	Cooldown        time.Duration    // по умолчанию 30 с; фиксированный
	StartingTimeout time.Duration    // по умолчанию 30 с
	Now             func() time.Time // nil — time.Now

	Protocol   string // обязательный протокол кандидата; пусто — "tcp"
	Engine     string // требуемый движок; пусто — любой
	RequireUDP bool   // требовать Candidate.UDP
}

// Lease — выданное право потока на узел (значимый снимок).
type Lease struct {
	ID         string
	FlowID     string
	NodeID     string
	Generation uint64
	Pinned     bool
	Acquired   time.Time
	Released   bool
}

// AcquireRequest — запрос lease для потока.
type AcquireRequest struct {
	FlowID string
	// PinnedNode — явный узел (server/закреплённый поток): lease только на нём,
	// без ухода на другой узел или direct; не ready — ErrPinnedUnavailable.
	PinnedNode string
	// CurrentNode — текущий узел потока: при равной оценке остаётся он.
	CurrentNode string
}

// NodeState — снимок состояния узла.
type NodeState struct {
	ID            string
	Status        Status
	Generation    uint64
	ActiveFlows   int
	Leases        int
	Pinned        int
	Score         float64
	HasScore      bool
	CooldownUntil time.Time
	LastUsed      time.Time
	StartedAt     time.Time
	LastError     string
}

// Snapshot — согласованный снимок пула.
type Snapshot struct {
	Nodes      []NodeState
	Ready      int
	Starting   int
	MaxReady   int
	Generation uint64
	Closed     bool
}

// Event — событие перехода; копится в пуле и отдаётся через Tick.
type Event struct {
	Type       string
	NodeID     string
	Generation uint64
	Reason     string
	At         time.Time
}

// node — внутреннее состояние узла.
type node struct {
	id            string
	status        Status
	generation    uint64
	activeFlows   int
	leases        int
	pinnedLeases  int
	score         float64
	hasScore      bool
	cooldownUntil time.Time
	lastUsed      time.Time
	startedAt     time.Time
	lastError     string
	idleSince     time.Time // draining: с какого момента узел простаивает

	pinned           bool
	explicit         bool
	profileAllowed   bool
	protocols        []string
	udp              bool
	engine           string
	packageOK        bool
	packageExpiresAt time.Time
	seq              uint64 // порядок регистрации (стабильность без истории)
}

// Pool — пул узлов. Все методы потокобезопасны.
type Pool struct {
	mu sync.Mutex

	maxReady        int
	maxCandidates   int
	drainIdle       time.Duration
	cooldown        time.Duration
	startingTimeout time.Duration
	protocol        string
	engine          string
	requireUDP      bool
	now             func() time.Time

	nodes     map[string]*node
	leases    map[string]*Lease
	flowLease map[string]string
	nextLease uint64
	nextSeq   uint64
	pending   []Event
	gen       uint64
	active    string
	closed    bool
}

// New создаёт пул. MaxReady по умолчанию 2; MaxReady > MaxReadyLimit (и > 4) —
// ErrMaxReady. MaxReadyLimit больше 4 ограничивается четырьмя.
func New(cfg Config) (*Pool, error) {
	limit := cfg.MaxReadyLimit
	if limit <= 0 || limit > absoluteMaxReady {
		limit = absoluteMaxReady
	}
	if cfg.MaxReady < 0 {
		return nil, fmt.Errorf("%w: отрицательный MaxReady=%d", ErrMaxReady, cfg.MaxReady)
	}
	maxReady := cfg.MaxReady
	if maxReady == 0 {
		maxReady = defaultMaxReady
	}
	if maxReady > limit {
		return nil, fmt.Errorf("%w: MaxReady=%d при пределе %d", ErrMaxReady, maxReady, limit)
	}
	p := &Pool{
		maxReady:        maxReady,
		maxCandidates:   cfg.MaxCandidates,
		drainIdle:       cfg.DrainIdle,
		cooldown:        cfg.Cooldown,
		startingTimeout: cfg.StartingTimeout,
		protocol:        cfg.Protocol,
		engine:          cfg.Engine,
		requireUDP:      cfg.RequireUDP,
		now:             cfg.Now,
		nodes:           map[string]*node{},
		leases:          map[string]*Lease{},
		flowLease:       map[string]string{},
	}
	if p.maxCandidates <= 0 {
		p.maxCandidates = defaultMaxCandidates
	}
	if p.drainIdle <= 0 {
		p.drainIdle = defaultDrainIdle
	}
	if p.cooldown <= 0 {
		p.cooldown = defaultCooldown
	}
	if p.startingTimeout <= 0 {
		p.startingTimeout = defaultStartingTimeout
	}
	if p.protocol == "" {
		p.protocol = defaultProtocol
	}
	if p.now == nil {
		p.now = time.Now
	}
	return p, nil
}

// nowLocked — текущее время пула (вызывать под p.mu).
func (p *Pool) nowLocked() time.Time { return p.now() }

// emitLocked кладёт событие в очередь для Tick (вызывать под p.mu).
func (p *Pool) emitLocked(ev Event) {
	if len(p.pending) >= maxPendingEvents {
		copy(p.pending, p.pending[1:])
		p.pending = p.pending[:len(p.pending)-1]
	}
	p.pending = append(p.pending, ev)
}

func errText(err error) string {
	if err == nil {
		return "failed"
	}
	return err.Error()
}

// passesStatic — фильтры кандидата, не зависящие от времени.
func (n *node) passesStatic(protocol, engine string, requireUDP bool) bool {
	if n.id == "" || !n.profileAllowed || !n.packageOK {
		return false
	}
	if engine != "" && n.engine != engine {
		return false
	}
	if requireUDP && !n.udp {
		return false
	}
	for _, pr := range n.protocols {
		if pr == protocol {
			return true
		}
	}
	return false
}

// passesAt — статические фильтры + срок пакета + cooldown.
func (p *Pool) passesAt(n *node, now time.Time) bool {
	if !n.passesStatic(p.protocol, p.engine, p.requireUDP) {
		return false
	}
	if !n.packageExpiresAt.IsZero() && !now.Before(n.packageExpiresAt) {
		return false
	}
	if n.cooldownUntil.After(now) {
		return false
	}
	return true
}

// reserved — узел занят pinned/explicit кандидатом: не вытесняется и не
// выдаётся автоматическим потокам.
func (n *node) reserved() bool { return n.pinned || n.explicit }

// protected — узел нельзя вытеснить: pinned/explicit или держит закреплённые lease.
func (n *node) protected() bool { return n.reserved() || n.pinnedLeases > 0 }

// Offer фильтрует кандидатов и регистрирует прошедших как cold-узлы; ничего
// не запускает. Уже известные узлы сохраняют статус и счётчики, у них лишь
// обновляются статические признаки, оценка, LastUsed и cooldown.
//
// Возвращает прошедших фильтр (без дублей по ID) в порядке: с историей —
// по Score убыв., равный счёт — по ID; без истории — в порядке входа (после
// оценённых). После Close возвращает nil.
func (p *Pool) Offer(cands []Candidate) []Candidate {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return nil
	}
	now := p.nowLocked()
	out := make([]Candidate, 0, len(cands))
	seen := make(map[string]bool, len(cands))
	for _, c := range cands {
		if c.ID == "" || seen[c.ID] {
			continue
		}
		if !c.ProfileAllowed || !c.PackageOK {
			continue
		}
		if !c.PackageExpiresAt.IsZero() && !now.Before(c.PackageExpiresAt) {
			continue
		}
		if c.CooldownUntil.After(now) {
			continue
		}
		ok := false
		for _, pr := range c.Protocols {
			if pr == p.protocol {
				ok = true
				break
			}
		}
		if !ok {
			continue
		}
		if p.requireUDP && !c.UDP {
			continue
		}
		if p.engine != "" && c.Engine != p.engine {
			continue
		}
		if n := p.nodes[c.ID]; n != nil && n.cooldownUntil.After(now) {
			continue // узел в cooldown после сбоя
		}
		seen[c.ID] = true
		out = append(out, c)
		p.upsertLocked(c)
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.HasScore != b.HasScore {
			return a.HasScore
		}
		if a.HasScore && a.Score != b.Score {
			return a.Score > b.Score
		}
		if a.HasScore && a.ID != b.ID {
			return a.ID < b.ID
		}
		return false
	})
	return out
}

// upsertLocked регистрирует нового cold-узла или обновляет метаданные
// существующего, не трогая его статус, поколение и счётчики.
func (p *Pool) upsertLocked(c Candidate) {
	n := p.nodes[c.ID]
	created := false
	if n == nil {
		n = &node{id: c.ID, status: StatusCold, seq: p.nextSeq}
		p.nextSeq++
		p.nodes[c.ID] = n
		created = true
	}
	n.pinned = c.Pinned
	n.explicit = c.Explicit
	n.profileAllowed = c.ProfileAllowed
	n.protocols = append([]string(nil), c.Protocols...)
	n.udp = c.UDP
	n.engine = c.Engine
	n.packageOK = c.PackageOK
	n.packageExpiresAt = c.PackageExpiresAt
	n.score = c.Score
	n.hasScore = c.HasScore
	if c.LastUsed.After(n.lastUsed) {
		n.lastUsed = c.LastUsed
	}
	if c.CooldownUntil.After(n.cooldownUntil) {
		n.cooldownUntil = c.CooldownUntil
	}
	if created {
		p.gen++
	}
}

// orderedNodesLocked — все узлы в порядке истории: оценённые по Score убыв.
// (равенство — по ID), затем без оценки в порядке регистрации.
func (p *Pool) orderedNodesLocked() []*node {
	list := make([]*node, 0, len(p.nodes))
	for _, n := range p.nodes {
		list = append(list, n)
	}
	sort.SliceStable(list, func(i, j int) bool {
		a, b := list[i], list[j]
		if a.hasScore != b.hasScore {
			return a.hasScore
		}
		if a.hasScore && a.score != b.score {
			return a.score > b.score
		}
		if a.hasScore && a.id != b.id {
			return a.id < b.id
		}
		return a.seq < b.seq
	})
	return list
}

// sortedNodesLocked — узлы по ID (детерминированный порядок событий и снимка).
func (p *Pool) sortedNodesLocked() []*node {
	list := make([]*node, 0, len(p.nodes))
	for _, n := range p.nodes {
		list = append(list, n)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].id < list[j].id })
	return list
}

// readyCountLocked — сколько узлов в статусе ready (включая закреплённые).
func (p *Pool) readyCountLocked() int {
	c := 0
	for _, n := range p.nodes {
		if n.status == StatusReady {
			c++
		}
	}
	return c
}

// reservedReadyCountLocked — сколько ready-узлов занято pinned/explicit.
func (p *Pool) reservedReadyCountLocked() int {
	c := 0
	for _, n := range p.nodes {
		if n.status == StatusReady && n.reserved() {
			c++
		}
	}
	return c
}

// weakestDisplaceableReadyLocked — самый слабый ready-узел, который можно
// вытеснить (не protected и не exclude). nil — вытеснять некого.
func (p *Pool) weakestDisplaceableReadyLocked(exclude string) *node {
	var weakest *node
	for _, n := range p.nodes {
		if n.status != StatusReady || n.protected() || n.id == exclude {
			continue
		}
		if weakest == nil || weakerNode(n, weakest) {
			weakest = n
		}
	}
	return weakest
}

// weakerNode — a слабее b: без оценки слабее оценённого, меньше Score слабее;
// при равенстве слабее лексикографически больший ID (детерминизм).
func weakerNode(a, b *node) bool {
	if a.hasScore != b.hasScore {
		return !a.hasScore
	}
	if a.hasScore && a.score != b.score {
		return a.score < b.score
	}
	return a.id > b.id
}

// betterCandidate — стоит ли c вытеснять текущий ready-узел cur: только при
// наличии истории и строго большей оценке; при равенстве текущий остаётся.
func betterCandidate(c, cur *node) bool {
	if !c.hasScore {
		return false
	}
	if !cur.hasScore {
		return true
	}
	return c.score > cur.score
}

// markDrainingLocked переводит узел в draining; если потоков нет — покой
// начинается сейчас.
func (p *Pool) markDrainingLocked(n *node, now time.Time, reason string) {
	n.status = StatusDraining
	if n.activeFlows == 0 {
		n.idleSince = now
	}
	p.gen++
	p.emitLocked(Event{Type: EventNodeDraining, NodeID: n.id, Generation: n.generation, Reason: reason, At: now})
}

// expireStartingLocked переводит истёкшие по StartingTimeout starting-узлы в
// failed с фиксированным cooldown. Возвращает true, если что-то изменилось.
func (p *Pool) expireStartingLocked(now time.Time) bool {
	changed := false
	for _, n := range p.sortedNodesLocked() {
		if n.status != StatusStarting {
			continue
		}
		if now.Sub(n.startedAt) < p.startingTimeout {
			continue
		}
		n.status = StatusFailed
		n.lastError = "starting timeout"
		n.cooldownUntil = now.Add(p.cooldown)
		n.idleSince = time.Time{}
		p.gen++
		p.emitLocked(Event{Type: EventNodeFailed, NodeID: n.id, Generation: n.generation, Reason: n.lastError, At: now})
		changed = true
	}
	return changed
}

// NextStart выбирает ОДИН запускаемый кандидат и переводит его в starting с
// новым поколением. Условия: пул не закрыт, нет другого starting-узла,
// кандидат прошёл фильтры и не в cooldown, among startable-кандидатов он
// входит в первые MaxCandidates по истории. Если ready-лимит заполнен:
// вытесняется самый слабый незакреплённый ready-узел, но только если
// кандидат строго лучше него по истории; если все ready-узлы закреплены —
// ok=false (замена отложена, матч не убивается).
func (p *Pool) NextStart() (string, uint64, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return "", 0, false
	}
	now := p.nowLocked()
	p.expireStartingLocked(now)
	for _, n := range p.nodes {
		if n.status == StatusStarting {
			return "", 0, false
		}
	}
	var candidates []*node
	for _, n := range p.orderedNodesLocked() {
		if n.status != StatusCold && n.status != StatusDegraded && n.status != StatusFailed {
			continue
		}
		if !p.passesAt(n, now) {
			continue
		}
		candidates = append(candidates, n)
		if len(candidates) >= p.maxCandidates {
			break
		}
	}
	for _, c := range candidates {
		if !p.ensureReadySlotLocked(c, now) {
			continue
		}
		c.status = StatusStarting
		c.generation++
		c.startedAt = now
		c.lastError = ""
		c.cooldownUntil = time.Time{}
		c.idleSince = time.Time{}
		p.gen++
		p.emitLocked(Event{Type: EventNodeStarting, NodeID: c.id, Generation: c.generation, At: now})
		return c.id, c.generation, true
	}
	return "", 0, false
}

// ensureReadySlotLocked освобождает место под запуск/готовность c. false —
// место занято закреплёнными узлами или кандидат не лучше вытесняемого.
func (p *Pool) ensureReadySlotLocked(c *node, now time.Time) bool {
	for p.readyCountLocked() >= p.maxReady {
		victim := p.weakestDisplaceableReadyLocked("")
		if victim == nil {
			return false // слоты заняты закреплёнными — замена отложена
		}
		if c != nil && !betterCandidate(c, victim) {
			return false // при равенстве/меньшей оценке текущий остаётся
		}
		p.markDrainingLocked(victim, now, "replaced")
	}
	return true
}

// ensureActiveLocked — основной подтверждённый исполнитель: меняется на id,
// только если текущий не ready.
func (p *Pool) ensureActiveLocked(id string) {
	if p.activeNodeReadyLocked() == "" {
		p.active = id
	}
}

func (p *Pool) activeNodeReadyLocked() string {
	n := p.nodes[p.active]
	if n == nil || n.status != StatusReady {
		return ""
	}
	return p.active
}

// MarkReady подтверждает запуск текущего поколения. Без подтверждения
// реальной передачи (transferConfirmed=false) узел НЕ становится ready, а
// переходит в degraded с причиной. При подтверждении узел становится ready;
// если ready-лимит превышен (например, появился pinned/explicit), самый
// слабый незакреплённый ready-узел (кроме только что подтверждённого)
// переводится в draining. Если основной исполнитель не ready — им становится
// этот узел.
func (p *Pool) MarkReady(id string, gen uint64, transferConfirmed bool) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return ErrClosed
	}
	n := p.nodes[id]
	if n == nil {
		return ErrUnknownNode
	}
	if gen != n.generation {
		return ErrStaleGeneration
	}
	if n.status != StatusStarting {
		return ErrInvalidState
	}
	now := p.nowLocked()
	if !transferConfirmed {
		n.status = StatusDegraded
		n.lastError = "ready без подтверждения реальной передачи"
		p.gen++
		p.emitLocked(Event{Type: EventNodeDegraded, NodeID: n.id, Generation: n.generation, Reason: n.lastError, At: now})
		return nil
	}
	n.status = StatusReady
	n.lastError = ""
	p.gen++
	p.emitLocked(Event{Type: EventNodeReady, NodeID: n.id, Generation: n.generation, At: now})
	p.ensureActiveLocked(n.id)
	for p.readyCountLocked() > p.maxReady {
		victim := p.weakestDisplaceableReadyLocked(n.id)
		if victim == nil {
			break // вытеснять некого — только что подтверждённый не трогаем
		}
		p.markDrainingLocked(victim, now, "ready limit")
	}
	return nil
}

// ConfirmTransfer records a confirmed transfer through a configured local exit
// that is not started by the engine's single-process NextStart path. With
// confirmed=true the node becomes ready and may serve lifetime-bound leases;
// confirmed=false marks it degraded without issuing leases.
func (p *Pool) ConfirmTransfer(id string, confirmed bool) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return ErrClosed
	}
	n := p.nodes[id]
	if n == nil {
		return ErrUnknownNode
	}
	now := p.nowLocked()
	if !confirmed {
		if n.status == StatusDraining || n.status == StatusFailed {
			return ErrInvalidState
		}
		if n.status != StatusDegraded {
			n.status = StatusDegraded
			n.lastError = "передача не подтверждена"
			p.gen++
			p.emitLocked(Event{Type: EventNodeDegraded, NodeID: n.id, Generation: n.generation, Reason: n.lastError, At: now})
		}
		return nil
	}
	if n.status == StatusDraining {
		return ErrInvalidState
	}
	if n.status == StatusReady {
		return nil
	}
	if n.status != StatusStarting {
		n.generation++
	}
	n.status = StatusReady
	n.lastError = ""
	n.startedAt = now
	n.cooldownUntil = time.Time{}
	n.idleSince = time.Time{}
	p.gen++
	p.emitLocked(Event{Type: EventNodeReady, NodeID: n.id, Generation: n.generation, At: now})
	p.ensureActiveLocked(n.id)
	for p.readyCountLocked() > p.maxReady {
		victim := p.weakestDisplaceableReadyLocked(n.id)
		if victim == nil {
			break
		}
		p.markDrainingLocked(victim, now, "ready limit")
	}
	return nil
}

// MarkDegraded помечает узел (starting/ready/degraded) как degraded с причиной;
// действующие lease сохраняются, новые lease на degraded не выдаются.
func (p *Pool) MarkDegraded(id string, gen uint64, reason string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return ErrClosed
	}
	n := p.nodes[id]
	if n == nil {
		return ErrUnknownNode
	}
	if gen != n.generation {
		return ErrStaleGeneration
	}
	if n.status != StatusStarting && n.status != StatusReady && n.status != StatusDegraded {
		return ErrInvalidState
	}
	now := p.nowLocked()
	n.status = StatusDegraded
	n.lastError = reason
	p.gen++
	p.emitLocked(Event{Type: EventNodeDegraded, NodeID: n.id, Generation: n.generation, Reason: reason, At: now})
	return nil
}

// MarkFailed фиксирует сбой узла (starting/ready/degraded/draining): узел
// уходит в failed с фиксированным cooldown (now+Cooldown). Пул не закрывается,
// активные lease и основной исполнитель (ActiveNode) остаются как были, пока
// нет нового Ready. Устаревшее поколение — ErrStaleGeneration.
func (p *Pool) MarkFailed(id string, gen uint64, err error) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return ErrClosed
	}
	n := p.nodes[id]
	if n == nil {
		return ErrUnknownNode
	}
	if gen != n.generation {
		return ErrStaleGeneration
	}
	switch n.status {
	case StatusStarting, StatusReady, StatusDegraded, StatusDraining:
	default:
		return ErrInvalidState
	}
	now := p.nowLocked()
	n.status = StatusFailed
	n.lastError = errText(err)
	n.cooldownUntil = now.Add(p.cooldown)
	n.idleSince = time.Time{}
	p.gen++
	p.emitLocked(Event{Type: EventNodeFailed, NodeID: n.id, Generation: n.generation, Reason: n.lastError, At: now})
	return nil
}

// Acquire выдаёт lease потоку. Повторный вызов с тем же FlowID, пока lease
// активен, идемпотентен (тот же lease, тот же узел; PinnedNode пуст или
// совпадает) — возвращается существующий lease. Тот же FlowID с другим
// PinnedNode — ErrDuplicate.
//
// PinnedNode != "": только этот узел; не ready/неизвестен — ErrPinnedUnavailable
// (без ухода на другой узел или direct). Иначе выбирается лучший ready-узел
// среди незакреплённых (pinned/explicit); при равной оценке остаётся
// CurrentNode, иначе меньший ID. Нет готовых авто-узлов: если ready-слоты
// заняты pinned/explicit — ErrDeferred, иначе ErrNoReady. ActiveNode меняют
// только MarkReady и Switch, не Acquire.
func (p *Pool) Acquire(req AcquireRequest) (Lease, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return Lease{}, ErrClosed
	}
	if req.FlowID == "" {
		return Lease{}, ErrInvalidFlow
	}
	if lid, ok := p.flowLease[req.FlowID]; ok {
		if l := p.leases[lid]; l != nil && !l.Released {
			if req.PinnedNode == "" || req.PinnedNode == l.NodeID {
				return *l, nil
			}
			return Lease{}, ErrDuplicate
		}
		delete(p.flowLease, req.FlowID)
	}
	now := p.nowLocked()
	if req.PinnedNode != "" {
		n := p.nodes[req.PinnedNode]
		if n == nil || n.status != StatusReady {
			return Lease{}, ErrPinnedUnavailable
		}
		return p.newLeaseLocked(n, req.FlowID, true, now), nil
	}
	best := p.pickAutoReadyLocked(req.CurrentNode)
	if best == nil {
		if p.reservedReadyCountLocked() > 0 {
			return Lease{}, ErrDeferred
		}
		return Lease{}, ErrNoReady
	}
	return p.newLeaseLocked(best, req.FlowID, false, now), nil
}

// pickAutoReadyLocked — лучший ready-узел для автоматического потока среди
// незакреплённых (не pinned/explicit). Равная оценка: остаётся current, если
// он в группе лучших; иначе наименьший ID.
func (p *Pool) pickAutoReadyLocked(current string) *node {
	var top []*node
	for _, n := range p.nodes {
		if n.status != StatusReady || n.reserved() {
			continue
		}
		if len(top) == 0 {
			top = []*node{n}
			continue
		}
		if cmp := compareReady(n, top[0]); cmp > 0 {
			top = []*node{n}
		} else if cmp == 0 {
			top = append(top, n)
		}
	}
	if len(top) == 0 {
		return nil
	}
	for _, n := range top {
		if n.id == current {
			return n
		}
	}
	best := top[0]
	for _, n := range top[1:] {
		if n.id < best.id {
			best = n
		}
	}
	return best
}

// compareReady: >0 — a лучше b, 0 — равная оценка.
func compareReady(a, b *node) int {
	if a.hasScore != b.hasScore {
		if a.hasScore {
			return 1
		}
		return -1
	}
	if a.hasScore && a.score != b.score {
		if a.score > b.score {
			return 1
		}
		return -1
	}
	return 0
}

// newLeaseLocked создаёт lease и обновляет счётчики узла.
func (p *Pool) newLeaseLocked(n *node, flowID string, pinned bool, now time.Time) Lease {
	p.nextLease++
	l := &Lease{
		ID:         fmt.Sprintf("lease-%d", p.nextLease),
		FlowID:     flowID,
		NodeID:     n.id,
		Generation: n.generation,
		Pinned:     pinned,
		Acquired:   now,
	}
	p.leases[l.ID] = l
	p.flowLease[flowID] = l.ID
	n.activeFlows++
	n.leases++
	if pinned {
		n.pinnedLeases++
	}
	n.lastUsed = now
	n.idleSince = time.Time{}
	p.gen++
	return *l
}

// Release освобождает lease; повторный вызов — nil (идемпотентно). Неизвестный
// leaseID — ErrUnknownLease. Обновляет LastUsed; если узел в draining и потоков
// не осталось — с этого момента отсчитывается DrainIdle.
func (p *Pool) Release(leaseID string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	l := p.leases[leaseID]
	if l == nil {
		return ErrUnknownLease
	}
	if l.Released {
		return nil
	}
	l.Released = true
	if lid, ok := p.flowLease[l.FlowID]; ok && lid == leaseID {
		delete(p.flowLease, l.FlowID)
	}
	now := p.nowLocked()
	if n := p.nodes[l.NodeID]; n != nil {
		if n.activeFlows > 0 {
			n.activeFlows--
		}
		if n.leases > 0 {
			n.leases--
		}
		if l.Pinned && n.pinnedLeases > 0 {
			n.pinnedLeases--
		}
		n.lastUsed = now
		if n.status == StatusDraining && n.activeFlows == 0 {
			n.idleSince = now
		}
	}
	p.gen++
	return nil
}

// Pin закрепляет существующий активный lease: узел не вытесняется, пока есть
// закреплённые lease. Повторный Pin идемпотентен.
func (p *Pool) Pin(leaseID string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return ErrClosed
	}
	l := p.leases[leaseID]
	if l == nil {
		return ErrUnknownLease
	}
	if l.Released {
		return ErrLeaseReleased
	}
	if l.Pinned {
		return nil
	}
	l.Pinned = true
	if n := p.nodes[l.NodeID]; n != nil {
		n.pinnedLeases++
	}
	p.gen++
	return nil
}

// Unpin снимает закрепление lease; идемпотентен (в т.ч. для освобождённого
// lease — nil).
func (p *Pool) Unpin(leaseID string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return ErrClosed
	}
	l := p.leases[leaseID]
	if l == nil {
		return ErrUnknownLease
	}
	if l.Released || !l.Pinned {
		return nil
	}
	l.Pinned = false
	if n := p.nodes[l.NodeID]; n != nil && n.pinnedLeases > 0 {
		n.pinnedLeases--
	}
	p.gen++
	return nil
}

// Switch переключает основного подтверждённого исполнителя: новый узел должен
// быть ready текущего поколения. Старый ready/starting/degraded-узел уходит в
// draining (новые lease туда не выдаются); если он держит закреплённые потоки,
// он ждёт их освобождения и DrainIdle. ActiveNode меняется на newNode.
func (p *Pool) Switch(newNode string, gen uint64) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return ErrClosed
	}
	nn := p.nodes[newNode]
	if nn == nil {
		return ErrUnknownNode
	}
	if gen != nn.generation {
		return ErrStaleGeneration
	}
	if nn.status != StatusReady {
		return ErrInvalidState
	}
	if p.active == newNode {
		return nil
	}
	now := p.nowLocked()
	if old := p.nodes[p.active]; old != nil {
		switch old.status {
		case StatusReady, StatusStarting, StatusDegraded:
			p.markDrainingLocked(old, now, "switch")
		}
	}
	p.active = newNode
	p.gen++
	return nil
}

// Drain вручную выводит узел из ready (новые lease не выдаются). Узел в
// draining ждёт освобождения потоков и DrainIdle, затем закрывается в Tick.
// Повторный Drain — nil; cold/failed — ErrInvalidState.
func (p *Pool) Drain(id string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return ErrClosed
	}
	n := p.nodes[id]
	if n == nil {
		return ErrUnknownNode
	}
	switch n.status {
	case StatusDraining:
		return nil
	case StatusReady, StatusStarting, StatusDegraded:
		p.markDrainingLocked(n, p.nowLocked(), "drain")
		return nil
	default:
		return ErrInvalidState
	}
}

// Tick продвигает время пула и возвращает все накопленные события (включая
// события этого вызова) в порядке возникновения. Закрывает draining-узлы с
// ActiveFlows==0, простоявшие DrainIdle (узел удаляется, node_drained);
// истёкшие starting → failed + cooldown (node_failed); истёкший cooldown →
// cold (node_cooldown_end). Для закрытого пула возвращает nil.
func (p *Pool) Tick() []Event {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return nil
	}
	now := p.nowLocked()
	p.expireStartingLocked(now)
	nodes := p.sortedNodesLocked()
	for _, n := range nodes {
		if n.status != StatusFailed || n.cooldownUntil.IsZero() || now.Before(n.cooldownUntil) {
			continue
		}
		n.status = StatusCold
		n.cooldownUntil = time.Time{}
		n.lastError = ""
		p.gen++
		p.emitLocked(Event{Type: EventNodeCooldownEnd, NodeID: n.id, Generation: n.generation, At: now})
	}
	for _, n := range nodes {
		if p.nodes[n.id] == nil {
			continue
		}
		if n.status != StatusDraining || n.activeFlows != 0 || n.idleSince.IsZero() {
			continue
		}
		if now.Sub(n.idleSince) < p.drainIdle {
			continue
		}
		p.emitLocked(Event{Type: EventNodeDrained, NodeID: n.id, Generation: n.generation, Reason: "idle", At: now})
		delete(p.nodes, n.id)
		p.gen++
	}
	ev := p.pending
	p.pending = nil
	return ev
}

// Close закрывает пул: все lease помечаются Released, счётчики обнуляются,
// все узлы переводятся в failed («pool closed»), основной исполнитель
// сбрасывается. Идемпотентен, не ждёт освобождений. После Close Acquire,
// NextStart, Mark*, Drain, Switch, Pin, Unpin возвращают ErrClosed/false, а
// Release известного lease — nil (идемпотентно).
func (p *Pool) Close() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return
	}
	p.closed = true
	for _, l := range p.leases {
		l.Released = true
	}
	p.flowLease = map[string]string{}
	for _, n := range p.nodes {
		n.activeFlows = 0
		n.leases = 0
		n.pinnedLeases = 0
		n.idleSince = time.Time{}
		if n.status != StatusCold {
			n.status = StatusFailed
			n.lastError = "pool closed"
		}
	}
	p.active = ""
	p.pending = nil
	p.gen++
}

// Snapshot — согласованная копия состояния пула (узлы по ID). Безопасна
// конкурентно.
func (p *Pool) Snapshot() Snapshot {
	p.mu.Lock()
	defer p.mu.Unlock()
	nodes := p.sortedNodesLocked()
	snap := Snapshot{
		Nodes:      make([]NodeState, 0, len(nodes)),
		MaxReady:   p.maxReady,
		Generation: p.gen,
		Closed:     p.closed,
	}
	for _, n := range nodes {
		switch n.status {
		case StatusReady:
			snap.Ready++
		case StatusStarting:
			snap.Starting++
		}
		snap.Nodes = append(snap.Nodes, NodeState{
			ID:            n.id,
			Status:        n.status,
			Generation:    n.generation,
			ActiveFlows:   n.activeFlows,
			Leases:        n.leases,
			Pinned:        n.pinnedLeases,
			Score:         n.score,
			HasScore:      n.hasScore,
			CooldownUntil: n.cooldownUntil,
			LastUsed:      n.lastUsed,
			StartedAt:     n.startedAt,
			LastError:     n.lastError,
		})
	}
	return snap
}

// ActiveNode — идентификатор основного подтверждённого исполнителя ("" —
// нет). MarkFailed текущего узел не меняет автоматически: он меняется при
// Switch или при MarkReady нового узла, если текущий не ready.
func (p *Pool) ActiveNode() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.active
}

// Lease возвращает текущее состояние lease по ID (копию).
func (p *Pool) Lease(leaseID string) (Lease, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	l := p.leases[leaseID]
	if l == nil {
		return Lease{}, false
	}
	return *l, true
}
