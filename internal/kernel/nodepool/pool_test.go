package nodepool

import (
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// fakeClock — управляемые часы пула (детерминизм).
type fakeClock struct{ now time.Time }

func (c *fakeClock) Now() time.Time          { return c.now }
func (c *fakeClock) Advance(d time.Duration) { c.now = c.now.Add(d) }

var t0 = time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)

func baseCand(id string) Candidate {
	return Candidate{
		ID: id, ProfileAllowed: true, Protocols: []string{"tcp"},
		Engine: "xray", PackageOK: true,
	}
}

func newTestPool(t *testing.T, mutate func(*Config)) (*Pool, *fakeClock) {
	t.Helper()
	clk := &fakeClock{now: t0}
	cfg := Config{
		Now: clk.Now, Cooldown: 10 * time.Second,
		StartingTimeout: 5 * time.Second, DrainIdle: 60 * time.Second,
	}
	if mutate != nil {
		mutate(&cfg)
	}
	p, err := New(cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return p, clk
}

func nodeOf(t *testing.T, p *Pool, id string) NodeState {
	t.Helper()
	for _, n := range p.Snapshot().Nodes {
		if n.ID == id {
			return n
		}
	}
	t.Fatalf("узел %q не найден в снимке %+v", id, p.Snapshot().Nodes)
	return NodeState{}
}

func hasNode(s Snapshot, id string) bool {
	for _, n := range s.Nodes {
		if n.ID == id {
			return true
		}
	}
	return false
}

func startAndReady(t *testing.T, p *Pool, wantID string) uint64 {
	t.Helper()
	id, gen, ok := p.NextStart()
	if !ok || id != wantID {
		t.Fatalf("NextStart = (%q,%d,%v), хотим (%q)", id, gen, ok, wantID)
	}
	if err := p.MarkReady(id, gen, true); err != nil {
		t.Fatalf("MarkReady(%q,%d): %v", id, gen, err)
	}
	return gen
}

func hasEvent(events []Event, typ, nodeID string) bool {
	for _, e := range events {
		if e.Type == typ && e.NodeID == nodeID {
			return true
		}
	}
	return false
}

func TestNewDefaultsAndMaxReadyLimit(t *testing.T) {
	p, err := New(Config{})
	if err != nil {
		t.Fatalf("New(нулевой конфиг): %v", err)
	}
	s := p.Snapshot()
	if s.MaxReady != 2 || s.Ready != 0 || s.Starting != 0 || s.Closed {
		t.Fatalf("снимок по умолчанию: %+v", s)
	}
	if p.protocol != "tcp" || p.maxCandidates != 3 || p.drainIdle != 60*time.Second {
		t.Fatalf("умолчания: protocol=%q maxCandidates=%d drainIdle=%v", p.protocol, p.maxCandidates, p.drainIdle)
	}

	p4, err := New(Config{MaxReady: 4})
	if err != nil {
		t.Fatalf("MaxReady=4 должен быть допустим: %v", err)
	}
	if p4.Snapshot().MaxReady != 4 {
		t.Fatalf("MaxReady=4 не применился: %d", p4.Snapshot().MaxReady)
	}

	if _, err := New(Config{MaxReady: 5}); !errors.Is(err, ErrMaxReady) {
		t.Fatalf("MaxReady=5: ожидался ErrMaxReady, получено %v", err)
	}
	if _, err := New(Config{MaxReady: 4, MaxReadyLimit: 3}); !errors.Is(err, ErrMaxReady) {
		t.Fatalf("MaxReady=4 при MaxReadyLimit=3: ожидался ErrMaxReady, получено %v", err)
	}
	if _, err := New(Config{MaxReady: 3, MaxReadyLimit: 3}); err != nil {
		t.Fatalf("MaxReady=3 при MaxReadyLimit=3: %v", err)
	}
	if _, err := New(Config{MaxReady: -1}); !errors.Is(err, ErrMaxReady) {
		t.Fatalf("MaxReady=-1: ожидался ErrMaxReady, получено %v", err)
	}
	// MaxReadyLimit выше абсолютного предела ограничивается четырьмя.
	if _, err := New(Config{MaxReady: 5, MaxReadyLimit: 8}); !errors.Is(err, ErrMaxReady) {
		t.Fatalf("MaxReady=5 при MaxReadyLimit=8: ожидался ErrMaxReady, получено %v", err)
	}
}

func TestOfferFilters(t *testing.T) {
	clk := &fakeClock{now: t0}
	p, err := New(Config{
		Now: clk.Now, Cooldown: 10 * time.Second, StartingTimeout: 5 * time.Second,
		Engine: "xray", RequireUDP: true,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	base := baseCand("ok")
	base.UDP = true

	cases := []struct {
		name string
		mod  func(*Candidate)
		want bool
	}{
		{"валидный", func(c *Candidate) {}, true},
		{"пустой ID", func(c *Candidate) { c.ID = "" }, false},
		{"профиль запрещает", func(c *Candidate) { c.ProfileAllowed = false }, false},
		{"нет tcp", func(c *Candidate) { c.Protocols = []string{"udp"} }, false},
		{"протоколы пусты", func(c *Candidate) { c.Protocols = nil }, false},
		{"нет поддержки UDP", func(c *Candidate) { c.UDP = false }, false},
		{"чужой движок", func(c *Candidate) { c.Engine = "sing-box" }, false},
		{"пакет недоступен", func(c *Candidate) { c.PackageOK = false }, false},
		{"срок истёк ровно сейчас", func(c *Candidate) { c.PackageExpiresAt = t0 }, false},
		{"срок истёк в прошлом", func(c *Candidate) { c.PackageExpiresAt = t0.Add(-time.Minute) }, false},
		{"срок в будущем", func(c *Candidate) { c.PackageExpiresAt = t0.Add(time.Hour) }, true},
		{"срок не задан", func(c *Candidate) { c.PackageExpiresAt = time.Time{} }, true},
		{"cooldown в будущем", func(c *Candidate) { c.CooldownUntil = t0.Add(time.Second) }, false},
		{"cooldown в прошлом", func(c *Candidate) { c.CooldownUntil = t0.Add(-time.Second) }, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := base
			c.Protocols = append([]string(nil), base.Protocols...)
			tc.mod(&c)
			got := p.Offer([]Candidate{c})
			if (len(got) == 1) != tc.want {
				t.Fatalf("Offer = %d кандидатов, хотим пропуск=%v", len(got), tc.want)
			}
		})
	}

	t.Run("протокол udp", func(t *testing.T) {
		pu, err := New(Config{Now: clk.Now, Protocol: "udp", RequireUDP: true})
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		tcp := baseCand("tcp-only")
		udp := baseCand("udp-ok")
		udp.Protocols = []string{"tcp", "udp"}
		udp.UDP = true
		got := pu.Offer([]Candidate{tcp, udp})
		if len(got) != 1 || got[0].ID != "udp-ok" {
			t.Fatalf("udp-фильтр: %+v", got)
		}
	})

	t.Run("cooldown узла после сбоя", func(t *testing.T) {
		pc, clk2 := newTestPool(t, nil)
		pc.Offer([]Candidate{baseCand("a")})
		gen := startAndReady(t, pc, "a")
		if err := pc.MarkFailed("a", gen, errors.New("boom")); err != nil {
			t.Fatalf("MarkFailed: %v", err)
		}
		if got := pc.Offer([]Candidate{baseCand("a")}); len(got) != 0 {
			t.Fatalf("узел в cooldown не должен проходить Offer: %+v", got)
		}
		clk2.Advance(10 * time.Second)
		if got := pc.Offer([]Candidate{baseCand("a")}); len(got) != 1 {
			t.Fatalf("после cooldown узел должен снова проходить Offer: %+v", got)
		}
	})
}

func TestOfferRegistersColdWithoutStarting(t *testing.T) {
	p, _ := newTestPool(t, nil)
	cands := []Candidate{baseCand("a"), baseCand("b")}
	got := p.Offer(cands)
	if len(got) != 2 {
		t.Fatalf("Offer вернул %d", len(got))
	}
	s := p.Snapshot()
	if s.Ready != 0 || s.Starting != 0 {
		t.Fatalf("Offer не должен запускать узлы: ready=%d starting=%d", s.Ready, s.Starting)
	}
	for _, n := range s.Nodes {
		if n.Status != StatusCold || n.Generation != 0 || n.ActiveFlows != 0 || n.Leases != 0 {
			t.Fatalf("узел после Offer: %+v", n)
		}
	}

	// Повторный Offer обновляет историю, но не сбрасывает готовый узел.
	startAndReady(t, p, "a")
	upd := baseCand("a")
	upd.Score, upd.HasScore, upd.LastUsed = 42, true, t0.Add(time.Minute)
	p.Offer([]Candidate{upd})
	n := nodeOf(t, p, "a")
	if n.Status != StatusReady || n.Generation != 1 || n.Score != 42 || !n.HasScore {
		t.Fatalf("Offer сбросил готовый узел: %+v", n)
	}
	if n.LastUsed != t0.Add(time.Minute) {
		t.Fatalf("LastUsed не обновился из истории: %v", n.LastUsed)
	}

	// Дубли по ID в одном вызове отбрасываются (первый побеждает).
	dup := p.Offer([]Candidate{baseCand("x"), baseCand("x")})
	if len(dup) != 1 {
		t.Fatalf("дубли не отброшены: %+v", dup)
	}
}

func TestOfferOrdering(t *testing.T) {
	p, _ := newTestPool(t, nil)

	t.Run("без истории — порядок входа", func(t *testing.T) {
		got := p.Offer([]Candidate{baseCand("z"), baseCand("a"), baseCand("m")})
		want := []string{"z", "a", "m"}
		for i, id := range want {
			if got[i].ID != id {
				t.Fatalf("порядок без истории: %v, хотим %v", ids(got), want)
			}
		}
	})

	t.Run("с историей — Score убыв., равные по ID; без оценки после оценённых", func(t *testing.T) {
		p2, _ := newTestPool(t, nil)
		mk := func(id string, score float64, has bool) Candidate {
			c := baseCand(id)
			c.Score, c.HasScore = score, has
			return c
		}
		got := p2.Offer([]Candidate{
			baseCand("b"), mk("a", 0, false), mk("d", 50, true),
			mk("c", 80, true), mk("e", 50, true),
		})
		want := []string{"c", "d", "e", "b", "a"}
		for i, id := range want {
			if got[i].ID != id {
				t.Fatalf("порядок с историей: %v, хотим %v", ids(got), want)
			}
		}
	})

	t.Run("смешанный вход", func(t *testing.T) {
		p3, _ := newTestPool(t, nil)
		s := baseCand("s")
		s.Score, s.HasScore = 10, true
		got := p3.Offer([]Candidate{baseCand("u"), s, baseCand("v")})
		want := []string{"s", "u", "v"}
		for i, id := range want {
			if got[i].ID != id {
				t.Fatalf("смешанный порядок: %v, хотим %v", ids(got), want)
			}
		}
	})
}

func ids(cs []Candidate) []string {
	out := make([]string, 0, len(cs))
	for _, c := range cs {
		out = append(out, c.ID)
	}
	return out
}

func TestMaxReadyDefaultTwoAndConfigurable(t *testing.T) {
	t.Run("по умолчанию два", func(t *testing.T) {
		p, _ := newTestPool(t, nil)
		p.Offer([]Candidate{baseCand("a"), baseCand("b"), baseCand("c"), baseCand("d")})
		startAndReady(t, p, "a")
		startAndReady(t, p, "b")
		if s := p.Snapshot(); s.Ready != 2 || s.MaxReady != 2 {
			t.Fatalf("ready=%d maxReady=%d, хотим 2/2", s.Ready, s.MaxReady)
		}
		if id, _, ok := p.NextStart(); ok {
			t.Fatalf("третий узел не должен запускаться: %q", id)
		}
	})

	t.Run("настраиваемо до четырёх", func(t *testing.T) {
		p, _ := newTestPool(t, func(c *Config) { c.MaxReady = 4 })
		p.Offer([]Candidate{baseCand("a"), baseCand("b"), baseCand("c"), baseCand("d"), baseCand("e")})
		for _, id := range []string{"a", "b", "c", "d"} {
			startAndReady(t, p, id)
		}
		if s := p.Snapshot(); s.Ready != 4 {
			t.Fatalf("ready=%d, хотим 4", s.Ready)
		}
		if id, _, ok := p.NextStart(); ok {
			t.Fatalf("пятый узел не должен запускаться: %q", id)
		}
	})

	t.Run("один", func(t *testing.T) {
		p, _ := newTestPool(t, func(c *Config) { c.MaxReady = 1 })
		p.Offer([]Candidate{baseCand("a"), baseCand("b")})
		startAndReady(t, p, "a")
		if id, _, ok := p.NextStart(); ok {
			t.Fatalf("при MaxReady=1 запустился %q", id)
		}
	})
}

func TestOneStartingAtATime(t *testing.T) {
	p, _ := newTestPool(t, nil)
	p.Offer([]Candidate{baseCand("a"), baseCand("b")})
	id, gen, ok := p.NextStart()
	if !ok || id != "a" || gen != 1 {
		t.Fatalf("NextStart = (%q,%d,%v)", id, gen, ok)
	}
	if s := p.Snapshot(); s.Starting != 1 || s.Ready != 0 {
		t.Fatalf("starting=%d ready=%d", s.Starting, s.Ready)
	}
	if id2, _, ok2 := p.NextStart(); ok2 {
		t.Fatalf("второй запуск при активном starting: %q", id2)
	}
	// Таймаут ещё не истёк — starting не тронут.
	p.Tick()
	if n := nodeOf(t, p, "a"); n.Status != StatusStarting {
		t.Fatalf("статус a=%s, хотим starting", n.Status)
	}
	if err := p.MarkReady(id, gen, true); err != nil {
		t.Fatalf("MarkReady: %v", err)
	}
	id2, gen2, ok2 := p.NextStart()
	if !ok2 || id2 != "b" || gen2 != 1 {
		t.Fatalf("после ready NextStart = (%q,%d,%v), хотим b/1", id2, gen2, ok2)
	}
}

func TestStartingTimeoutCooldownAndRestart(t *testing.T) {
	p, clk := newTestPool(t, nil)
	p.Offer([]Candidate{baseCand("a")})
	id, gen, ok := p.NextStart()
	if !ok || id != "a" || gen != 1 {
		t.Fatalf("NextStart = (%q,%d,%v)", id, gen, ok)
	}
	if ev := p.Tick(); !hasEvent(ev, EventNodeStarting, "a") {
		t.Fatalf("нет node_starting: %+v", ev)
	}

	clk.Advance(4 * time.Second)
	if ev := p.Tick(); hasEvent(ev, EventNodeFailed, "a") {
		t.Fatalf("таймаут сработал раньше срока: %+v", ev)
	}
	clk.Advance(time.Second) // ровно StartingTimeout
	ev := p.Tick()
	if !hasEvent(ev, EventNodeFailed, "a") {
		t.Fatalf("нет node_failed по таймауту: %+v", ev)
	}
	n := nodeOf(t, p, "a")
	if n.Status != StatusFailed || n.Generation != 1 || n.LastError == "" {
		t.Fatalf("узел после таймаута: %+v", n)
	}
	if !n.CooldownUntil.Equal(clk.Now().Add(10 * time.Second)) {
		t.Fatalf("cooldownUntil=%v, хотим now+10s=%v", n.CooldownUntil, clk.Now().Add(10*time.Second))
	}
	if _, _, ok := p.NextStart(); ok {
		t.Fatal("узел в cooldown не должен запускаться")
	}
	clk.Advance(9 * time.Second)
	if _, _, ok := p.NextStart(); ok {
		t.Fatal("cooldown ещё не истёк")
	}
	clk.Advance(time.Second)
	ev = p.Tick()
	if !hasEvent(ev, EventNodeCooldownEnd, "a") {
		t.Fatalf("нет node_cooldown_end: %+v", ev)
	}
	if n := nodeOf(t, p, "a"); n.Status != StatusCold || !n.CooldownUntil.IsZero() {
		t.Fatalf("узел после cooldown: %+v", n)
	}
	id2, gen2, ok2 := p.NextStart()
	if !ok2 || id2 != "a" || gen2 != 2 {
		t.Fatalf("перезапуск = (%q,%d,%v), хотим a/2", id2, gen2, ok2)
	}
	if err := p.MarkReady("a", 1, true); !errors.Is(err, ErrStaleGeneration) {
		t.Fatalf("MarkReady старым поколением: %v, хотим ErrStaleGeneration", err)
	}
	if err := p.MarkReady("a", 2, true); err != nil {
		t.Fatalf("MarkReady новым поколением: %v", err)
	}
}

func TestMarkReadyRequiresTransferConfirmation(t *testing.T) {
	p, _ := newTestPool(t, nil)
	p.Offer([]Candidate{baseCand("a"), baseCand("b")})
	id, gen, ok := p.NextStart()
	if !ok || id != "a" {
		t.Fatalf("NextStart = (%q,%d,%v)", id, gen, ok)
	}
	if err := p.MarkReady(id, gen, false); err != nil {
		t.Fatalf("MarkReady(false): %v", err)
	}
	n := nodeOf(t, p, "a")
	if n.Status != StatusDegraded {
		t.Fatalf("без подтверждения передачи статус=%s, хотим degraded", n.Status)
	}
	if n.LastError == "" {
		t.Fatal("причина degraded не записана")
	}
	if s := p.Snapshot(); s.Ready != 0 {
		t.Fatalf("узел без подтверждения стал ready: %+v", s)
	}
	if _, err := p.Acquire(AcquireRequest{FlowID: "f1"}); !errors.Is(err, ErrNoReady) {
		t.Fatalf("Acquire на degraded: %v, хотим ErrNoReady", err)
	}
	if _, err := p.Acquire(AcquireRequest{FlowID: "f1", PinnedNode: "a"}); !errors.Is(err, ErrPinnedUnavailable) {
		t.Fatalf("pinned Acquire на degraded: %v, хотим ErrPinnedUnavailable", err)
	}
	// Pending-события: node_starting, node_degraded.
	ev := p.Tick()
	if !hasEvent(ev, EventNodeStarting, "a") || !hasEvent(ev, EventNodeDegraded, "a") {
		t.Fatalf("события: %+v", ev)
	}
	// Повторное подтверждение с тем же поколением уже недопустимо.
	if err := p.MarkReady(id, gen, true); !errors.Is(err, ErrInvalidState) {
		t.Fatalf("повторный MarkReady: %v, хотим ErrInvalidState", err)
	}
	// Degraded можно запустить заново с новым поколением.
	id2, gen2, ok2 := p.NextStart()
	if !ok2 || id2 != "a" || gen2 != 2 {
		t.Fatalf("перезапуск degraded = (%q,%d,%v), хотим a/2", id2, gen2, ok2)
	}
	if err := p.MarkReady(id2, gen2, true); err != nil {
		t.Fatalf("MarkReady: %v", err)
	}
	n = nodeOf(t, p, "a")
	if n.Status != StatusReady || n.Generation != 2 || n.LastError != "" {
		t.Fatalf("узел после подтверждения: %+v", n)
	}
	if p.ActiveNode() != "a" {
		t.Fatalf("ActiveNode=%q, хотим a", p.ActiveNode())
	}
}

func TestStaleGenerationIgnored(t *testing.T) {
	p, clk := newTestPool(t, nil)
	p.Offer([]Candidate{baseCand("a")})
	if err := p.MarkReady("nope", 1, true); !errors.Is(err, ErrUnknownNode) {
		t.Fatalf("неизвестный узел: %v", err)
	}
	id, gen, _ := p.NextStart()
	if id != "a" || gen != 1 {
		t.Fatalf("NextStart = %q/%d", id, gen)
	}
	if err := p.MarkReady("a", 0, true); !errors.Is(err, ErrStaleGeneration) {
		t.Fatalf("MarkReady(gen=0): %v", err)
	}
	if err := p.MarkDegraded("a", 0, "x"); !errors.Is(err, ErrStaleGeneration) {
		t.Fatalf("MarkDegraded(gen=0): %v", err)
	}
	if err := p.MarkFailed("a", 0, errors.New("x")); !errors.Is(err, ErrStaleGeneration) {
		t.Fatalf("MarkFailed(gen=0): %v", err)
	}
	if n := nodeOf(t, p, "a"); n.Status != StatusStarting {
		t.Fatalf("устаревшие вызовы изменили узел: %+v", n)
	}
	if err := p.MarkReady("a", 1, true); err != nil {
		t.Fatalf("MarkReady(gen=1): %v", err)
	}
	if err := p.MarkFailed("a", 1, errors.New("упал")); err != nil {
		t.Fatalf("MarkFailed(gen=1): %v", err)
	}
	clk.Advance(10 * time.Second)
	p.Tick()
	id2, gen2, ok2 := p.NextStart()
	if !ok2 || id2 != "a" || gen2 != 2 {
		t.Fatalf("после cooldown = (%q,%d,%v), хотим a/2", id2, gen2, ok2)
	}
	if err := p.MarkReady("a", 1, true); !errors.Is(err, ErrStaleGeneration) {
		t.Fatalf("успех старого поколения оживил узел: %v", err)
	}
	if n := nodeOf(t, p, "a"); n.Status != StatusStarting || n.Generation != 2 {
		t.Fatalf("узел после устаревшего MarkReady: %+v", n)
	}
	if err := p.MarkReady("a", 2, true); err != nil {
		t.Fatalf("MarkReady(gen=2): %v", err)
	}
}

func TestPinnedExplicitNotDisplaced(t *testing.T) {
	for _, tc := range []struct {
		name string
		mod  func(*Candidate)
	}{
		{"explicit", func(c *Candidate) { c.Explicit = true }},
		{"pinned", func(c *Candidate) { c.Pinned = true }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, clk := newTestPool(t, func(c *Config) { c.MaxReady = 1 })
			e := baseCand("e")
			tc.mod(&e)
			p.Offer([]Candidate{e})
			startAndReady(t, p, "e")

			better := baseCand("b")
			better.Score, better.HasScore = 99, true
			p.Offer([]Candidate{better})

			if id, _, ok := p.NextStart(); ok {
				t.Fatalf("закреплённый узел вытеснен: запустился %q", id)
			}
			if n := nodeOf(t, p, "e"); n.Status != StatusReady {
				t.Fatalf("статус e=%s, хотим ready", n.Status)
			}
			if _, err := p.Acquire(AcquireRequest{FlowID: "auto"}); !errors.Is(err, ErrDeferred) {
				t.Fatalf("авто-potomok: %v, хотим ErrDeferred", err)
			}
			// Явно закреплённый поток получает lease на e и не отбирается.
			l, err := p.Acquire(AcquireRequest{FlowID: "pinned-flow", PinnedNode: "e"})
			if err != nil {
				t.Fatalf("pinned Acquire: %v", err)
			}
			if l.NodeID != "e" || !l.Pinned || l.Generation != 1 {
				t.Fatalf("pinned lease: %+v", l)
			}
			if id, _, ok := p.NextStart(); ok {
				t.Fatalf("после pinned lease запустился %q", id)
			}
			n := nodeOf(t, p, "e")
			if n.Status != StatusReady || n.ActiveFlows != 1 || n.Pinned != 1 {
				t.Fatalf("e после pinned lease: %+v", n)
			}
			clk.Advance(time.Hour)
			p.Tick()
			if n := nodeOf(t, p, "e"); n.Status != StatusReady || n.ActiveFlows != 1 {
				t.Fatalf("закреплённый готовый узел тронут Tick: %+v", n)
			}
		})
	}

	t.Run("вытесняется только незакреплённый", func(t *testing.T) {
		p, _ := newTestPool(t, func(c *Config) { c.MaxReady = 2 })
		e := baseCand("e")
		e.Explicit = true
		p.Offer([]Candidate{e, baseCand("a")})
		startAndReady(t, p, "e")
		startAndReady(t, p, "a")

		better := baseCand("b")
		better.Score, better.HasScore = 95, true
		p.Offer([]Candidate{better})
		id, gen, ok := p.NextStart()
		if !ok || id != "b" || gen != 1 {
			t.Fatalf("NextStart = (%q,%d,%v), хотим b/1", id, gen, ok)
		}
		if n := nodeOf(t, p, "e"); n.Status != StatusReady {
			t.Fatalf("explicit-узел вытеснен: %+v", n)
		}
		if n := nodeOf(t, p, "a"); n.Status != StatusDraining {
			t.Fatalf("незакреплённый a=%s, хотим draining", n.Status)
		}
		if err := p.MarkReady(id, gen, true); err != nil {
			t.Fatalf("MarkReady b: %v", err)
		}
		s := p.Snapshot()
		if s.Ready != 2 {
			t.Fatalf("ready=%d, хотим 2 (e и b)", s.Ready)
		}
	})
}

func TestPinnedLeaseProtectsNode(t *testing.T) {
	t.Run("lease по PinnedNode", func(t *testing.T) {
		p, _ := newTestPool(t, func(c *Config) { c.MaxReady = 1 })
		p.Offer([]Candidate{baseCand("a")})
		startAndReady(t, p, "a")
		l, err := p.Acquire(AcquireRequest{FlowID: "f1", PinnedNode: "a"})
		if err != nil {
			t.Fatalf("pinned Acquire: %v", err)
		}
		better := baseCand("b")
		better.Score, better.HasScore = 99, true
		p.Offer([]Candidate{better})
		if id, _, ok := p.NextStart(); ok {
			t.Fatalf("узел с pinned lease вытеснен: %q", id)
		}
		if n := nodeOf(t, p, "a"); n.Status != StatusReady || n.ActiveFlows != 1 || n.Pinned != 1 {
			t.Fatalf("a: %+v", n)
		}
		if err := p.Release(l.ID); err != nil {
			t.Fatalf("Release: %v", err)
		}
		id, _, ok := p.NextStart()
		if !ok || id != "b" {
			t.Fatalf("после освобождения NextStart = (%q,%v), хотим b", id, ok)
		}
		if n := nodeOf(t, p, "a"); n.Status != StatusDraining {
			t.Fatalf("a=%s, хотим draining", n.Status)
		}
	})

	t.Run("Pin/Unpin существующего lease", func(t *testing.T) {
		p, _ := newTestPool(t, func(c *Config) { c.MaxReady = 1 })
		p.Offer([]Candidate{baseCand("a")})
		startAndReady(t, p, "a")
		l, err := p.Acquire(AcquireRequest{FlowID: "f2"})
		if err != nil || l.NodeID != "a" || l.Pinned {
			t.Fatalf("Acquire: %+v, %v", l, err)
		}
		if err := p.Pin(l.ID); err != nil {
			t.Fatalf("Pin: %v", err)
		}
		if err := p.Pin(l.ID); err != nil {
			t.Fatalf("повторный Pin: %v", err)
		}
		if n := nodeOf(t, p, "a"); n.Pinned != 1 {
			t.Fatalf("Pinned=%d после Pin, хотим 1", n.Pinned)
		}
		c := baseCand("c")
		c.Score, c.HasScore = 99, true
		p.Offer([]Candidate{c})
		if id, _, ok := p.NextStart(); ok {
			t.Fatalf("узел с Pin вытеснен: %q", id)
		}
		if err := p.Unpin(l.ID); err != nil {
			t.Fatalf("Unpin: %v", err)
		}
		if err := p.Unpin(l.ID); err != nil {
			t.Fatalf("повторный Unpin: %v", err)
		}
		if n := nodeOf(t, p, "a"); n.Pinned != 0 {
			t.Fatalf("Pinned=%d после Unpin, хотим 0", n.Pinned)
		}
		if id, _, ok := p.NextStart(); !ok || id != "c" {
			t.Fatalf("после Unpin NextStart = (%q,%v), хотим c", id, ok)
		}
	})
}

func TestLimitBusyWithPinnedDeferred(t *testing.T) {
	p, clk := newTestPool(t, func(c *Config) { c.MaxReady = 2 })
	e1 := baseCand("e1")
	e1.Explicit = true
	e2 := baseCand("e2")
	e2.Pinned = true
	p.Offer([]Candidate{e1, e2})
	startAndReady(t, p, "e1")
	startAndReady(t, p, "e2")

	better := baseCand("b")
	better.Score, better.HasScore = 99, true
	p.Offer([]Candidate{better})
	if id, _, ok := p.NextStart(); ok {
		t.Fatalf("слоты заняты закреплёнными, но запустился %q", id)
	}
	for i, flow := range []string{"auto-1", "auto-2"} {
		if _, err := p.Acquire(AcquireRequest{FlowID: flow}); !errors.Is(err, ErrDeferred) {
			t.Fatalf("авто-поток %d: %v, хотим ErrDeferred", i+1, err)
		}
	}
	l1, err := p.Acquire(AcquireRequest{FlowID: "p1", PinnedNode: "e1"})
	if err != nil {
		t.Fatalf("pinned e1: %v", err)
	}
	l2, err := p.Acquire(AcquireRequest{FlowID: "p2", PinnedNode: "e2"})
	if err != nil {
		t.Fatalf("pinned e2: %v", err)
	}
	clk.Advance(time.Hour)
	ev := p.Tick()
	if hasEvent(ev, EventNodeDrained, "e1") || hasEvent(ev, EventNodeDrained, "e2") {
		t.Fatalf("закреплённые узлы закрыты: %+v", ev)
	}
	s := p.Snapshot()
	if s.Ready != 2 || s.Closed {
		t.Fatalf("снимок: %+v", s)
	}
	for _, n := range s.Nodes {
		if n.ID == "e1" || n.ID == "e2" {
			if n.Status != StatusReady || n.ActiveFlows != 1 || n.Pinned != 1 {
				t.Fatalf("узел %s после ожидания: %+v", n.ID, n)
			}
		}
	}
	// Pinned-lease не отобраны: Release работает и обнуляет счётчики.
	if err := p.Release(l1.ID); err != nil {
		t.Fatalf("Release p1: %v", err)
	}
	if err := p.Release(l2.ID); err != nil {
		t.Fatalf("Release p2: %v", err)
	}
	if n := nodeOf(t, p, "e1"); n.ActiveFlows != 0 || n.Pinned != 0 {
		t.Fatalf("e1 после Release: %+v", n)
	}
}

func TestAcquirePinnedUnavailable(t *testing.T) {
	p, _ := newTestPool(t, nil)
	p.Offer([]Candidate{baseCand("a"), baseCand("b")})
	startAndReady(t, p, "a")

	// b ещё cold, но есть готовый a — ухода на другой узел быть не должно.
	for _, node := range []string{"b", "missing"} {
		if _, err := p.Acquire(AcquireRequest{FlowID: "f1", PinnedNode: node}); !errors.Is(err, ErrPinnedUnavailable) {
			t.Fatalf("pinned Acquire на %q: %v, хотим ErrPinnedUnavailable", node, err)
		}
	}
	if n := nodeOf(t, p, "a"); n.ActiveFlows != 0 || n.Leases != 0 {
		t.Fatalf("неудачный pinned Acquire изменил a: %+v", n)
	}
	if n := nodeOf(t, p, "b"); n.Leases != 0 {
		t.Fatalf("неудачный pinned Acquire изменил b: %+v", n)
	}

	startAndReady(t, p, "b")
	l, err := p.Acquire(AcquireRequest{FlowID: "f1", PinnedNode: "b"})
	if err != nil || l.NodeID != "b" || !l.Pinned || l.Generation != 1 {
		t.Fatalf("pinned Acquire на b: %+v, %v", l, err)
	}
	if err := p.Drain("b"); err != nil {
		t.Fatalf("Drain b: %v", err)
	}
	if _, err := p.Acquire(AcquireRequest{FlowID: "f2", PinnedNode: "b"}); !errors.Is(err, ErrPinnedUnavailable) {
		t.Fatalf("pinned Acquire на draining: %v, хотим ErrPinnedUnavailable", err)
	}
	if n := nodeOf(t, p, "a"); n.Status != StatusReady || n.ActiveFlows != 0 {
		t.Fatalf("draining b не должен уводить поток на a: %+v", n)
	}
	// Тот же flow на том же узле — идемпотентно тот же lease, даже когда узел draining.
	l2, err := p.Acquire(AcquireRequest{FlowID: "f1", PinnedNode: "b"})
	if err != nil || l2.ID != l.ID {
		t.Fatalf("идемпотентный pinned Acquire: %+v, %v", l2, err)
	}
}

func TestAcquireIdempotentAndRelease(t *testing.T) {
	p, clk := newTestPool(t, nil)
	p.Offer([]Candidate{baseCand("a"), baseCand("b")})
	startAndReady(t, p, "a")
	startAndReady(t, p, "b")

	if _, err := p.Acquire(AcquireRequest{FlowID: ""}); !errors.Is(err, ErrInvalidFlow) {
		t.Fatalf("пустой FlowID: %v", err)
	}
	l1, err := p.Acquire(AcquireRequest{FlowID: "f1"})
	if err != nil {
		t.Fatalf("Acquire f1: %v", err)
	}
	if l1.NodeID != "a" || l1.Pinned || l1.Released || l1.FlowID != "f1" || !l1.Acquired.Equal(t0) {
		t.Fatalf("lease: %+v", l1)
	}
	clk.Advance(time.Second)
	l1again, err := p.Acquire(AcquireRequest{FlowID: "f1"})
	if err != nil || l1again.ID != l1.ID || l1again.NodeID != l1.NodeID {
		t.Fatalf("повторный Acquire: %+v, %v", l1again, err)
	}
	if n := nodeOf(t, p, "a"); n.ActiveFlows != 1 || n.Leases != 1 {
		t.Fatalf("повторный Acquire удвоил счётчики: %+v", n)
	}
	// Тот же flow с PinnedNode, совпадающим с узлом lease, — тот же lease.
	if l, err := p.Acquire(AcquireRequest{FlowID: "f1", PinnedNode: "a"}); err != nil || l.ID != l1.ID {
		t.Fatalf("идемпотентный pinned Acquire: %+v, %v", l, err)
	}
	if _, err := p.Acquire(AcquireRequest{FlowID: "f1", PinnedNode: "b"}); !errors.Is(err, ErrDuplicate) {
		t.Fatalf("дубль flow на другом узле: %v, хотим ErrDuplicate", err)
	}

	clk.Advance(time.Second)
	if err := p.Release(l1.ID); err != nil {
		t.Fatalf("Release: %v", err)
	}
	n := nodeOf(t, p, "a")
	if n.ActiveFlows != 0 || n.Leases != 0 || !n.LastUsed.Equal(clk.Now()) {
		t.Fatalf("a после Release: %+v", n)
	}
	if l, ok := p.Lease(l1.ID); !ok || !l.Released {
		t.Fatalf("Lease(%s) после Release: %+v, %v", l1.ID, l, ok)
	}
	if err := p.Release(l1.ID); err != nil {
		t.Fatalf("повторный Release: %v", err)
	}
	if n := nodeOf(t, p, "a"); n.ActiveFlows != 0 || n.Leases != 0 {
		t.Fatalf("повторный Release изменил счётчики: %+v", n)
	}
	if err := p.Release("lease-unknown"); !errors.Is(err, ErrUnknownLease) {
		t.Fatalf("неизвестный lease: %v", err)
	}
	if err := p.Pin(l1.ID); !errors.Is(err, ErrLeaseReleased) {
		t.Fatalf("Pin освобождённого lease: %v, хотим ErrLeaseReleased", err)
	}
	if err := p.Unpin(l1.ID); err != nil {
		t.Fatalf("Unpin освобождённого lease: %v", err)
	}
	if err := p.Pin("lease-unknown"); !errors.Is(err, ErrUnknownLease) {
		t.Fatalf("Pin неизвестного lease: %v", err)
	}

	// После Release тот же flow получает новый lease.
	l2, err := p.Acquire(AcquireRequest{FlowID: "f1"})
	if err != nil || l2.ID == l1.ID {
		t.Fatalf("новый lease после Release: %+v, %v", l2, err)
	}
	// Pinned-lease учитывается в Pinned и освобождается.
	lp, err := p.Acquire(AcquireRequest{FlowID: "fp", PinnedNode: "a"})
	if err != nil {
		t.Fatalf("pinned Acquire: %v", err)
	}
	if n := nodeOf(t, p, "a"); n.ActiveFlows != 2 || n.Pinned != 1 || n.Leases != 2 {
		t.Fatalf("a после pinned lease: %+v", n)
	}
	if err := p.Release(lp.ID); err != nil {
		t.Fatalf("Release pinned: %v", err)
	}
	if n := nodeOf(t, p, "a"); n.ActiveFlows != 1 || n.Pinned != 0 || n.Leases != 1 {
		t.Fatalf("a после Release pinned: %+v", n)
	}
}

func TestAcquireBestAndTieKeepsCurrent(t *testing.T) {
	t.Run("равный счёт", func(t *testing.T) {
		p, _ := newTestPool(t, func(c *Config) { c.MaxReady = 2 })
		a, b := baseCand("a"), baseCand("b")
		a.Score, a.HasScore, b.Score, b.HasScore = 80, true, 80, true
		p.Offer([]Candidate{a, b})
		startAndReady(t, p, "a")
		startAndReady(t, p, "b")

		l1, err := p.Acquire(AcquireRequest{FlowID: "f1", CurrentNode: "b"})
		if err != nil || l1.NodeID != "b" {
			t.Fatalf("текущий b при равенстве: %+v, %v", l1, err)
		}
		l2, err := p.Acquire(AcquireRequest{FlowID: "f2"})
		if err != nil || l2.NodeID != "a" {
			t.Fatalf("без текущего: %+v, %v (хотим a — меньший ID)", l2, err)
		}
		l3, err := p.Acquire(AcquireRequest{FlowID: "f3", CurrentNode: "zzz"})
		if err != nil || l3.NodeID != "a" {
			t.Fatalf("неизвестный текущий: %+v, %v", l3, err)
		}
	})

	t.Run("лучший по оценке вытесняет слабейшего и выбирается", func(t *testing.T) {
		p, _ := newTestPool(t, func(c *Config) { c.MaxReady = 2 })
		a, b := baseCand("a"), baseCand("b")
		a.Score, a.HasScore, b.Score, b.HasScore = 80, true, 80, true
		p.Offer([]Candidate{a, b})
		startAndReady(t, p, "a")
		startAndReady(t, p, "b")

		c := baseCand("c")
		c.Score, c.HasScore = 90, true
		p.Offer([]Candidate{c})
		startAndReady(t, p, "c")
		if n := nodeOf(t, p, "b"); n.Status != StatusDraining {
			t.Fatalf("b=%s, хотим draining (слабейший при равенстве — больший ID)", n.Status)
		}
		l, err := p.Acquire(AcquireRequest{FlowID: "f1", CurrentNode: "a"})
		if err != nil || l.NodeID != "c" {
			t.Fatalf("при строго лучшем c: %+v, %v", l, err)
		}
	})

	t.Run("история обновляется через Offer для готового узла", func(t *testing.T) {
		p, _ := newTestPool(t, func(c *Config) { c.MaxReady = 2 })
		a, b := baseCand("a"), baseCand("b")
		a.Score, a.HasScore, b.Score, b.HasScore = 80, true, 70, true
		p.Offer([]Candidate{a, b})
		startAndReady(t, p, "a")
		startAndReady(t, p, "b")

		l, err := p.Acquire(AcquireRequest{FlowID: "f1"})
		if err != nil || l.NodeID != "a" {
			t.Fatalf("Acquire: %+v, %v", l, err)
		}
		b2 := baseCand("b")
		b2.Score, b2.HasScore = 95, true
		p.Offer([]Candidate{b2})
		l2, err := p.Acquire(AcquireRequest{FlowID: "f2", CurrentNode: "a"})
		if err != nil || l2.NodeID != "b" {
			t.Fatalf("после обновления истории: %+v, %v (хотим b)", l2, err)
		}
	})

	t.Run("без истории — стабильно по ID, равный счёт держит текущий", func(t *testing.T) {
		p, _ := newTestPool(t, func(c *Config) { c.MaxReady = 2 })
		p.Offer([]Candidate{baseCand("x"), baseCand("y")})
		startAndReady(t, p, "x")
		startAndReady(t, p, "y")
		l1, err := p.Acquire(AcquireRequest{FlowID: "f1", CurrentNode: "y"})
		if err != nil || l1.NodeID != "y" {
			t.Fatalf("текущий y: %+v, %v", l1, err)
		}
		l2, err := p.Acquire(AcquireRequest{FlowID: "f2"})
		if err != nil || l2.NodeID != "x" {
			t.Fatalf("без текущего: %+v, %v (хотим x)", l2, err)
		}
	})

	t.Run("оценённый узел предпочтительнее неоценённого", func(t *testing.T) {
		p, _ := newTestPool(t, func(c *Config) { c.MaxReady = 2 })
		a, b := baseCand("a"), baseCand("b")
		a.Score, a.HasScore = -5, true // даже низкая оценка из истории выше отсутствия истории
		p.Offer([]Candidate{a, b})
		startAndReady(t, p, "a")
		startAndReady(t, p, "b")
		l, err := p.Acquire(AcquireRequest{FlowID: "f1", CurrentNode: "b"})
		if err != nil || l.NodeID != "a" {
			t.Fatalf("оценённый a: %+v, %v", l, err)
		}
	})
}

func TestSwitchDrainingAndIdleClose(t *testing.T) {
	p, clk := newTestPool(t, func(c *Config) { c.MaxReady = 2 })
	p.Offer([]Candidate{baseCand("a"), baseCand("b")})
	startAndReady(t, p, "a")
	genB := startAndReady(t, p, "b")
	if p.ActiveNode() != "a" {
		t.Fatalf("ActiveNode=%q, хотим a (первый подтверждённый)", p.ActiveNode())
	}
	l1, err := p.Acquire(AcquireRequest{FlowID: "f1"})
	if err != nil || l1.NodeID != "a" {
		t.Fatalf("f1: %+v, %v (хотим a)", l1, err)
	}

	if err := p.Switch("a", 1); err != nil {
		t.Fatalf("Switch на уже активный a: %v", err)
	}
	if err := p.Switch("b", 0); !errors.Is(err, ErrStaleGeneration) {
		t.Fatalf("Switch с чужим поколением: %v", err)
	}
	if err := p.Switch("missing", 1); !errors.Is(err, ErrUnknownNode) {
		t.Fatalf("Switch на неизвестный: %v", err)
	}
	if err := p.Switch("b", genB); err != nil {
		t.Fatalf("Switch b: %v", err)
	}
	if p.ActiveNode() != "b" {
		t.Fatalf("ActiveNode=%q после Switch, хотим b", p.ActiveNode())
	}
	if n := nodeOf(t, p, "a"); n.Status != StatusDraining || n.ActiveFlows != 1 {
		t.Fatalf("a после Switch: %+v", n)
	}
	if s := p.Snapshot(); s.Ready != 1 || s.Starting != 0 {
		t.Fatalf("снимок после Switch: %+v", s)
	}

	// Новые lease — только на новый узел.
	for _, req := range []AcquireRequest{
		{FlowID: "f2"}, {FlowID: "f3", CurrentNode: "a"},
	} {
		l, err := p.Acquire(req)
		if err != nil || l.NodeID != "b" {
			t.Fatalf("новый lease %s: %+v, %v (хотим b)", req.FlowID, l, err)
		}
	}
	if n := nodeOf(t, p, "a"); n.ActiveFlows != 1 {
		t.Fatalf("на draining a выданы новые lease: %+v", n)
	}
	ev := p.Tick()
	if !hasEvent(ev, EventNodeDraining, "a") {
		t.Fatalf("нет node_draining: %+v", ev)
	}

	// Старый узел с активным lease не закрывается, сколько бы ни ждали.
	clk.Advance(10 * time.Minute)
	ev = p.Tick()
	if hasEvent(ev, EventNodeDrained, "a") || !hasNode(p.Snapshot(), "a") {
		t.Fatalf("a закрыт при активном lease: %+v", ev)
	}
	if n := nodeOf(t, p, "a"); n.Status != StatusDraining {
		t.Fatalf("a=%s, хотим draining", n.Status)
	}

	// Последний Release запускает отсчёт DrainIdle (60 с).
	if err := p.Release(l1.ID); err != nil {
		t.Fatalf("Release f1: %v", err)
	}
	clk.Advance(59 * time.Second)
	if ev := p.Tick(); hasEvent(ev, EventNodeDrained, "a") || !hasNode(p.Snapshot(), "a") {
		t.Fatalf("a закрыт раньше 60 с: %+v", ev)
	}
	clk.Advance(time.Second)
	ev = p.Tick()
	if !hasEvent(ev, EventNodeDrained, "a") {
		t.Fatalf("нет node_drained через 60 с: %+v", ev)
	}
	if hasNode(p.Snapshot(), "a") {
		t.Fatalf("a не удалён из пула: %+v", p.Snapshot().Nodes)
	}
	if l, err := p.Acquire(AcquireRequest{FlowID: "f4"}); err != nil || l.NodeID != "b" {
		t.Fatalf("f4 после закрытия a: %+v, %v", l, err)
	}
	if err := p.MarkFailed("a", 1, errors.New("x")); !errors.Is(err, ErrUnknownNode) {
		t.Fatalf("закрытый узел всё ещё известен: %v", err)
	}
}

func TestSwitchPinnedLeaseWaits(t *testing.T) {
	p, clk := newTestPool(t, func(c *Config) { c.MaxReady = 2 })
	p.Offer([]Candidate{baseCand("a"), baseCand("b")})
	startAndReady(t, p, "a")
	startAndReady(t, p, "b")
	lp, err := p.Acquire(AcquireRequest{FlowID: "pinned", PinnedNode: "a"})
	if err != nil {
		t.Fatalf("pinned Acquire: %v", err)
	}
	if err := p.Switch("b", 1); err != nil {
		t.Fatalf("Switch: %v", err)
	}
	if n := nodeOf(t, p, "a"); n.Status != StatusDraining || n.Pinned != 1 || n.ActiveFlows != 1 {
		t.Fatalf("a после Switch с pinned lease: %+v", n)
	}
	clk.Advance(10 * time.Minute)
	ev := p.Tick()
	if hasEvent(ev, EventNodeDrained, "a") || !hasNode(p.Snapshot(), "a") {
		t.Fatalf("a с pinned lease убит: %+v", ev)
	}
	// Новый поток на draining a не уходит, в т.ч. pinned.
	if _, err := p.Acquire(AcquireRequest{FlowID: "new-pinned", PinnedNode: "a"}); !errors.Is(err, ErrPinnedUnavailable) {
		t.Fatalf("pinned Acquire на draining a: %v, хотим ErrPinnedUnavailable", err)
	}
	if l, err := p.Acquire(AcquireRequest{FlowID: "auto"}); err != nil || l.NodeID != "b" {
		t.Fatalf("авто-поток: %+v, %v (хотим b)", l, err)
	}
	if err := p.Release(lp.ID); err != nil {
		t.Fatalf("Release pinned: %v", err)
	}
	clk.Advance(60 * time.Second)
	ev = p.Tick()
	if !hasEvent(ev, EventNodeDrained, "a") {
		t.Fatalf("нет node_drained после освобождения pinned lease и 60 с: %+v", ev)
	}
	if hasNode(p.Snapshot(), "a") {
		t.Fatal("a не закрыт")
	}
}

func TestDrainManual(t *testing.T) {
	p, clk := newTestPool(t, func(c *Config) { c.MaxReady = 2 })
	p.Offer([]Candidate{baseCand("a"), baseCand("b"), baseCand("c")})
	startAndReady(t, p, "a")
	startAndReady(t, p, "b")
	l1, err := p.Acquire(AcquireRequest{FlowID: "f1"})
	if err != nil || l1.NodeID != "a" {
		t.Fatalf("f1: %+v, %v", l1, err)
	}
	if err := p.Drain("missing"); !errors.Is(err, ErrUnknownNode) {
		t.Fatalf("Drain неизвестного: %v", err)
	}
	if err := p.Drain("c"); !errors.Is(err, ErrInvalidState) {
		t.Fatalf("Drain cold-узла: %v, хотим ErrInvalidState", err)
	}
	if err := p.Drain("a"); err != nil {
		t.Fatalf("Drain a: %v", err)
	}
	if err := p.Drain("a"); err != nil {
		t.Fatalf("повторный Drain a: %v", err)
	}
	if n := nodeOf(t, p, "a"); n.Status != StatusDraining || n.ActiveFlows != 1 {
		t.Fatalf("a после Drain: %+v", n)
	}
	l2, err := p.Acquire(AcquireRequest{FlowID: "f2", CurrentNode: "a"})
	if err != nil || l2.NodeID != "b" {
		t.Fatalf("f2: %+v, %v (хотим b)", l2, err)
	}
	clk.Advance(2 * time.Minute)
	ev := p.Tick()
	if !hasEvent(ev, EventNodeDraining, "a") || hasEvent(ev, EventNodeDrained, "a") {
		t.Fatalf("a закрыт с активным lease или нет node_draining: %+v", ev)
	}
	if err := p.Release(l1.ID); err != nil {
		t.Fatalf("Release f1: %v", err)
	}
	clk.Advance(60 * time.Second)
	ev = p.Tick()
	if !hasEvent(ev, EventNodeDrained, "a") {
		t.Fatalf("события Drain: %+v", ev)
	}
	if hasNode(p.Snapshot(), "a") {
		t.Fatal("a не закрыт после Release+60с")
	}
	if n := nodeOf(t, p, "b"); n.Status != StatusReady {
		t.Fatalf("b затронут: %+v", n)
	}

	// Освобождаем f2 на b, затем Drain без потоков: закрытие ровно через DrainIdle.
	if err := p.Release(l2.ID); err != nil {
		t.Fatalf("Release f2: %v", err)
	}
	if err := p.Drain("b"); err != nil {
		t.Fatalf("Drain b: %v", err)
	}
	clk.Advance(59 * time.Second)
	if ev := p.Tick(); hasEvent(ev, EventNodeDrained, "b") || !hasNode(p.Snapshot(), "b") {
		t.Fatalf("b закрыт раньше DrainIdle: %+v", ev)
	}
	clk.Advance(time.Second)
	ev = p.Tick()
	if !hasEvent(ev, EventNodeDrained, "b") || hasNode(p.Snapshot(), "b") {
		t.Fatalf("b не закрыт через DrainIdle: %+v", ev)
	}
	if _, err := p.Acquire(AcquireRequest{FlowID: "f3"}); !errors.Is(err, ErrNoReady) {
		t.Fatalf("Acquire без ready: %v, хотим ErrNoReady", err)
	}
	if err := p.Drain("b"); !errors.Is(err, ErrUnknownNode) {
		t.Fatalf("Drain закрытого узла: %v", err)
	}
}

func TestMarkFailedKeepsActiveAndPoolAlive(t *testing.T) {
	p, clk := newTestPool(t, func(c *Config) { c.MaxReady = 2 })
	p.Offer([]Candidate{baseCand("a"), baseCand("b")})
	startAndReady(t, p, "a")
	l1, err := p.Acquire(AcquireRequest{FlowID: "f1"})
	if err != nil || l1.NodeID != "a" {
		t.Fatalf("f1: %+v, %v", l1, err)
	}
	if _, genB, ok := p.NextStart(); !ok || genB != 1 {
		t.Fatalf("NextStart b: ok=%v", ok)
	}
	// Сдох кандидат b (starting) — действующий a остаётся.
	if err := p.MarkFailed("b", 1, errors.New("b boom")); err != nil {
		t.Fatalf("MarkFailed b: %v", err)
	}
	nb := nodeOf(t, p, "b")
	if nb.Status != StatusFailed || nb.LastError != "b boom" || !nb.CooldownUntil.Equal(t0.Add(10*time.Second)) {
		t.Fatalf("b после сбоя: %+v", nb)
	}
	if s := p.Snapshot(); s.Closed {
		t.Fatal("сбой кандидата закрыл пул")
	}
	if p.ActiveNode() != "a" {
		t.Fatalf("ActiveNode=%q, хотим a", p.ActiveNode())
	}
	if n := nodeOf(t, p, "a"); n.Status != StatusReady || n.ActiveFlows != 1 {
		t.Fatalf("действующий a затронут сбоем b: %+v", n)
	}
	l2, err := p.Acquire(AcquireRequest{FlowID: "f2"})
	if err != nil || l2.NodeID != "a" {
		t.Fatalf("новый поток после сбоя b: %+v, %v", l2, err)
	}
	if _, _, ok := p.NextStart(); ok {
		t.Fatal("b в cooldown не должен перезапускаться")
	}

	// Сдох действующий a: пул жив, ActiveNode не меняется автоматически.
	if err := p.MarkFailed("a", 1, errors.New("a сдох")); err != nil {
		t.Fatalf("MarkFailed a: %v", err)
	}
	na := nodeOf(t, p, "a")
	if na.Status != StatusFailed || na.LastError != "a сдох" || na.ActiveFlows != 2 {
		t.Fatalf("a после сбоя: %+v", na)
	}
	if na.CooldownUntil.Equal(time.Time{}) {
		t.Fatal("cooldown не назначен")
	}
	if p.ActiveNode() != "a" {
		t.Fatalf("ActiveNode=%q: при MarkFailed текущий не должен меняться сам", p.ActiveNode())
	}
	if p.Snapshot().Closed {
		t.Fatal("сбой действующего узла закрыл пул")
	}
	if _, err := p.Acquire(AcquireRequest{FlowID: "f3"}); !errors.Is(err, ErrNoReady) {
		t.Fatalf("Acquire без ready: %v, хотим ErrNoReady", err)
	}
	// Существующие lease можно освободить.
	if err := p.Release(l1.ID); err != nil {
		t.Fatalf("Release f1: %v", err)
	}
	if n := nodeOf(t, p, "a"); n.ActiveFlows != 1 {
		t.Fatalf("a.ActiveFlows=%d после Release f1, хотим 1", n.ActiveFlows)
	}
	if err := p.Release(l2.ID); err != nil {
		t.Fatalf("Release f2: %v", err)
	}
	if n := nodeOf(t, p, "a"); n.ActiveFlows != 0 || n.Leases != 0 {
		t.Fatalf("a после освобождения всех lease: %+v", n)
	}
	if err := p.MarkFailed("a", 1, errors.New("повтор")); !errors.Is(err, ErrInvalidState) {
		t.Fatalf("MarkFailed уже failed: %v, хотим ErrInvalidState", err)
	}

	// Истёк cooldown обоих — оба снова cold, сбой не отключил VPN.
	clk.Advance(10 * time.Second)
	ev := p.Tick()
	if !hasEvent(ev, EventNodeCooldownEnd, "a") || !hasEvent(ev, EventNodeCooldownEnd, "b") {
		t.Fatalf("нет node_cooldown_end: %+v", ev)
	}
	if s := p.Snapshot(); s.Closed || s.Ready != 0 {
		t.Fatalf("снимок после cooldown: %+v", s)
	}
	id, gen, ok := p.NextStart()
	if !ok || id != "a" || gen != 2 {
		t.Fatalf("NextStart после cooldown: (%q,%d,%v), хотим a/2", id, gen, ok)
	}
	if err := p.MarkReady(id, gen, true); err != nil {
		t.Fatalf("MarkReady: %v", err)
	}
	if l, err := p.Acquire(AcquireRequest{FlowID: "f4"}); err != nil || l.NodeID != "a" {
		t.Fatalf("f4 после восстановления: %+v, %v", l, err)
	}
}

func TestMarkFailedRepointsActiveOnNewReady(t *testing.T) {
	p, _ := newTestPool(t, func(c *Config) { c.MaxReady = 2 })
	p.Offer([]Candidate{baseCand("a"), baseCand("b")})
	startAndReady(t, p, "a")
	startAndReady(t, p, "b")
	if p.ActiveNode() != "a" {
		t.Fatalf("ActiveNode=%q, хотим a (при равной оценке текущий остаётся)", p.ActiveNode())
	}
	if err := p.MarkFailed("a", 1, errors.New("сбой")); err != nil {
		t.Fatalf("MarkFailed: %v", err)
	}
	if p.ActiveNode() != "a" {
		t.Fatalf("ActiveNode=%q: не должен меняться автоматически", p.ActiveNode())
	}
	l, err := p.Acquire(AcquireRequest{FlowID: "f1"})
	if err != nil || l.NodeID != "b" {
		t.Fatalf("поток после сбоя a: %+v, %v (хотим b)", l, err)
	}
	if p.ActiveNode() != "a" {
		t.Fatalf("ActiveNode=%q: Acquire на b не меняет его, пока прежний не готов", p.ActiveNode())
	}
	// b остаётся один ready; c (с историей, первой в порядке) становится ready —
	// ActiveNode переходит на c, потому что прежний a не ready.
	c := baseCand("c")
	c.Score, c.HasScore = 50, true
	p.Offer([]Candidate{c})
	genC := startAndReady(t, p, "c")
	if genC != 1 {
		t.Fatalf("поколение c=%d, хотим 1", genC)
	}
	if p.ActiveNode() != "c" {
		t.Fatalf("ActiveNode=%q после нового Ready, хотим c", p.ActiveNode())
	}
}

func TestMarkDegraded(t *testing.T) {
	p, _ := newTestPool(t, func(c *Config) { c.MaxReady = 2 })
	p.Offer([]Candidate{baseCand("a"), baseCand("b")})
	startAndReady(t, p, "a")
	l, err := p.Acquire(AcquireRequest{FlowID: "f1"})
	if err != nil || l.NodeID != "a" {
		t.Fatalf("f1: %+v, %v", l, err)
	}
	if err := p.MarkDegraded("a", 1, "деградация"); err != nil {
		t.Fatalf("MarkDegraded: %v", err)
	}
	n := nodeOf(t, p, "a")
	if n.Status != StatusDegraded || n.LastError != "деградация" || n.ActiveFlows != 1 {
		t.Fatalf("a после MarkDegraded: %+v", n)
	}
	if p.ActiveNode() != "a" {
		t.Fatalf("ActiveNode=%q при degraded, хотим a", p.ActiveNode())
	}
	if _, err := p.Acquire(AcquireRequest{FlowID: "f2"}); !errors.Is(err, ErrNoReady) {
		t.Fatalf("новый поток на degraded: %v, хотим ErrNoReady", err)
	}
	if err := p.MarkDegraded("a", 0, "старое"); !errors.Is(err, ErrStaleGeneration) {
		t.Fatalf("MarkDegraded старым поколением: %v", err)
	}
	if err := p.MarkDegraded("b", 0, "cold"); !errors.Is(err, ErrInvalidState) {
		t.Fatalf("MarkDegraded cold-узла: %v, хотим ErrInvalidState", err)
	}
	if err := p.MarkDegraded("a", 1, "причина 2"); err != nil {
		t.Fatalf("повторный MarkDegraded: %v", err)
	}
	if n := nodeOf(t, p, "a"); n.LastError != "причина 2" {
		t.Fatalf("причина не обновилась: %+v", n)
	}
	// Lease на degraded продолжает действовать; degraded можно перезапустить.
	if n := nodeOf(t, p, "a"); n.ActiveFlows != 1 || n.Leases != 1 {
		t.Fatalf("lease на degraded потерян: %+v", n)
	}
	id, gen, ok := p.NextStart()
	if !ok || id != "a" || gen != 2 {
		t.Fatalf("NextStart degraded = (%q,%d,%v), хотим a/2", id, gen, ok)
	}
	if err := p.MarkReady(id, gen, true); err != nil {
		t.Fatalf("MarkReady: %v", err)
	}
	if n := nodeOf(t, p, "a"); n.Status != StatusReady || n.Generation != 2 || n.LastError != "" {
		t.Fatalf("a после восстановления: %+v", n)
	}
}

func TestOverflowDrainSkipsProtectedAndDrainsWeakest(t *testing.T) {
	// Через публичный API превышение ready-лимита недостижимо (NextStart и
	// MarkReady его держат), поэтому защитный цикл освобождения слота
	// проверяется белой проверкой ensureReadySlotLocked.
	p, _ := newTestPool(t, func(c *Config) { c.MaxReady = 2 })
	a, b := baseCand("a"), baseCand("b")
	a.Score, a.HasScore, b.Score, b.HasScore = 90, true, 60, true
	p.Offer([]Candidate{a, b})
	startAndReady(t, p, "a")
	startAndReady(t, p, "b")
	la, err := p.Acquire(AcquireRequest{FlowID: "pin-a", PinnedNode: "a"})
	if err != nil {
		t.Fatalf("pinned Acquire a: %v", err)
	}
	lb, err := p.Acquire(AcquireRequest{FlowID: "pin-b", PinnedNode: "b"})
	if err != nil {
		t.Fatalf("pinned Acquire b: %v", err)
	}

	// Оба ready-узла защищены pinned lease: освобождать слот нечем — false.
	p.mu.Lock()
	ok := p.ensureReadySlotLocked(nil, p.nowLocked())
	p.mu.Unlock()
	if ok {
		t.Fatal("ensureReadySlotLocked вернул true при защищённых a и b")
	}
	if na, nb := nodeOf(t, p, "a"), nodeOf(t, p, "b"); na.Status != StatusReady || nb.Status != StatusReady {
		t.Fatalf("защищённые узлы тронуты: a=%+v b=%+v", na, nb)
	}

	// Снимаем защиту: слабейший незакреплённый b (60 < 90) уходит в draining.
	if err := p.Release(la.ID); err != nil {
		t.Fatalf("Release a: %v", err)
	}
	if err := p.Release(lb.ID); err != nil {
		t.Fatalf("Release b: %v", err)
	}
	p.mu.Lock()
	ok = p.ensureReadySlotLocked(nil, p.nowLocked())
	p.mu.Unlock()
	if !ok {
		t.Fatal("ensureReadySlotLocked не освободил слот")
	}
	if na := nodeOf(t, p, "a"); na.Status != StatusReady {
		t.Fatalf("сильный a=%s, хотим ready", na.Status)
	}
	if nb := nodeOf(t, p, "b"); nb.Status != StatusDraining {
		t.Fatalf("слабый b=%s, хотим draining", nb.Status)
	}
}

func TestTickEventStream(t *testing.T) {
	p, clk := newTestPool(t, func(c *Config) { c.MaxReady = 2 })
	p.Offer([]Candidate{baseCand("a"), baseCand("b"), baseCand("c")})

	if id, gen, ok := p.NextStart(); !ok || id != "a" || gen != 1 {
		t.Fatalf("NextStart a: (%q,%d,%v)", id, gen, ok)
	}
	ev := p.Tick()
	if !hasEvent(ev, EventNodeStarting, "a") {
		t.Fatalf("нет node_starting: %+v", ev)
	}
	if err := p.MarkReady("a", 1, true); err != nil {
		t.Fatalf("MarkReady a: %v", err)
	}
	if id, gen, ok := p.NextStart(); !ok || id != "b" || gen != 1 {
		t.Fatalf("NextStart b: (%q,%d,%v)", id, gen, ok)
	}
	if err := p.MarkReady("b", 1, true); err != nil {
		t.Fatalf("MarkReady b: %v", err)
	}
	ev = p.Tick()
	for _, typ := range []string{EventNodeReady, EventNodeStarting} {
		if !hasEvent(ev, typ, "a") && !hasEvent(ev, typ, "b") {
			t.Fatalf("нет %s: %+v", typ, ev)
		}
	}
	if !hasEvent(ev, EventNodeReady, "a") || !hasEvent(ev, EventNodeReady, "b") || !hasEvent(ev, EventNodeStarting, "b") {
		t.Fatalf("события запуска/готовности: %+v", ev)
	}

	if err := p.MarkFailed("b", 1, errors.New("boom")); err != nil {
		t.Fatalf("MarkFailed b: %v", err)
	}
	if err := p.Switch("a", 1); err != nil {
		t.Fatalf("Switch a: %v", err)
	}
	ev = p.Tick()
	if !hasEvent(ev, EventNodeFailed, "b") {
		t.Fatalf("нет node_failed: %+v", ev)
	}
	// a — текущий; чтобы получить node_draining, переключаемся на c.
	id, gen, ok := p.NextStart()
	if !ok || id != "c" || gen != 1 {
		t.Fatalf("NextStart c: (%q,%d,%v)", id, gen, ok)
	}
	if err := p.MarkReady(id, gen, true); err != nil {
		t.Fatalf("MarkReady c: %v", err)
	}
	if p.ActiveNode() != "a" {
		t.Fatalf("ActiveNode=%q, хотим a (текущий ready не меняется)", p.ActiveNode())
	}
	if err := p.Switch("c", 1); err != nil {
		t.Fatalf("Switch c: %v", err)
	}
	if p.ActiveNode() != "c" {
		t.Fatalf("ActiveNode=%q, хотим c", p.ActiveNode())
	}
	ev = p.Tick()
	if !hasEvent(ev, EventNodeDraining, "a") {
		t.Fatalf("нет node_draining: %+v", ev)
	}
	clk.Advance(60 * time.Second)
	ev = p.Tick()
	if !hasEvent(ev, EventNodeDrained, "a") {
		t.Fatalf("нет node_drained: %+v", ev)
	}
	if !hasEvent(ev, EventNodeCooldownEnd, "b") {
		t.Fatalf("нет node_cooldown_end: %+v", ev)
	}
	if n := nodeOf(t, p, "c"); n.Status != StatusReady {
		t.Fatalf("c=%s, хотим ready", n.Status)
	}
	if len(p.Tick()) != 0 {
		t.Fatal("повторный Tick без изменений должен вернуть пусто")
	}
}

func TestClose(t *testing.T) {
	p, clk := newTestPool(t, func(c *Config) { c.MaxReady = 2 })
	p.Offer([]Candidate{baseCand("a"), baseCand("b"), baseCand("c")})
	genA := startAndReady(t, p, "a")
	if id, gen, ok := p.NextStart(); !ok || id != "b" || gen != 1 {
		t.Fatalf("NextStart b: (%q,%d,%v)", id, gen, ok)
	}
	l1, err := p.Acquire(AcquireRequest{FlowID: "f1"})
	if err != nil {
		t.Fatalf("Acquire f1: %v", err)
	}
	l2, err := p.Acquire(AcquireRequest{FlowID: "f2", PinnedNode: "a"})
	if err != nil {
		t.Fatalf("Acquire f2: %v", err)
	}
	_ = l2

	p.Close()
	s := p.Snapshot()
	if !s.Closed || s.Ready != 0 || s.Starting != 0 {
		t.Fatalf("снимок после Close: %+v", s)
	}
	for _, n := range s.Nodes {
		if n.ActiveFlows != 0 || n.Leases != 0 || n.Pinned != 0 {
			t.Fatalf("счётчики узла %s не обнулены: %+v", n.ID, n)
		}
	}
	if n := nodeOf(t, p, "a"); n.Status != StatusFailed {
		t.Fatalf("a=%s после Close, хотим failed", n.Status)
	}
	if n := nodeOf(t, p, "b"); n.Status != StatusFailed {
		t.Fatalf("b(starting)=%s после Close, хотим failed", n.Status)
	}
	if n := nodeOf(t, p, "c"); n.Status != StatusCold {
		t.Fatalf("c(cold)=%s после Close, хотим cold", n.Status)
	}
	if p.ActiveNode() != "" {
		t.Fatalf("ActiveNode=%q после Close", p.ActiveNode())
	}
	if l, ok := p.Lease(l1.ID); !ok || !l.Released {
		t.Fatalf("lease %s не помечен Released: %+v", l1.ID, l)
	}

	genBefore := s.Generation
	p.Close() // идемпотентно
	if p.Snapshot().Generation != genBefore {
		t.Fatal("повторный Close изменил пул")
	}

	if _, err := p.Acquire(AcquireRequest{FlowID: "f3"}); !errors.Is(err, ErrClosed) {
		t.Fatalf("Acquire после Close: %v, хотим ErrClosed", err)
	}
	if _, err := p.Acquire(AcquireRequest{FlowID: "f1"}); !errors.Is(err, ErrClosed) {
		t.Fatalf("Acquire существующего flow после Close: %v, хотим ErrClosed", err)
	}
	if id, _, ok := p.NextStart(); ok {
		t.Fatalf("NextStart после Close вернул %q", id)
	}
	if got := p.Offer([]Candidate{baseCand("d")}); got != nil {
		t.Fatalf("Offer после Close: %+v", got)
	}
	if ev := p.Tick(); ev != nil {
		t.Fatalf("Tick после Close: %+v", ev)
	}
	if err := p.MarkReady("a", genA, true); !errors.Is(err, ErrClosed) {
		t.Fatalf("MarkReady после Close: %v", err)
	}
	if err := p.MarkDegraded("a", genA, "x"); !errors.Is(err, ErrClosed) {
		t.Fatalf("MarkDegraded после Close: %v", err)
	}
	if err := p.MarkFailed("a", genA, errors.New("x")); !errors.Is(err, ErrClosed) {
		t.Fatalf("MarkFailed после Close: %v", err)
	}
	if err := p.Drain("a"); !errors.Is(err, ErrClosed) {
		t.Fatalf("Drain после Close: %v", err)
	}
	if err := p.Switch("a", genA); !errors.Is(err, ErrClosed) {
		t.Fatalf("Switch после Close: %v", err)
	}
	if err := p.Pin(l1.ID); !errors.Is(err, ErrClosed) {
		t.Fatalf("Pin после Close: %v", err)
	}
	if err := p.Unpin(l1.ID); !errors.Is(err, ErrClosed) {
		t.Fatalf("Unpin после Close: %v", err)
	}
	// Освобождение уже помеченного lease — идемпотентно и безопасно.
	if err := p.Release(l1.ID); err != nil {
		t.Fatalf("Release после Close: %v", err)
	}
	if err := p.Release(l1.ID); err != nil {
		t.Fatalf("повторный Release после Close: %v", err)
	}
	clk.Advance(time.Hour)
	if ev := p.Tick(); ev != nil {
		t.Fatalf("Tick после Close и часа: %+v", ev)
	}
}

func TestConcurrentAcquireReleaseSnapshotClose(t *testing.T) {
	p, err := New(Config{
		MaxReady: 4, MaxReadyLimit: 4, MaxCandidates: 4,
		DrainIdle: 5 * time.Millisecond, Cooldown: 5 * time.Millisecond,
		StartingTimeout: 5 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	p.Offer([]Candidate{baseCand("a"), baseCand("b"), baseCand("c"), baseCand("d")})
	for i := 0; i < 4; i++ {
		id, gen, ok := p.NextStart()
		if !ok {
			t.Fatalf("NextStart #%d не удался", i)
		}
		if err := p.MarkReady(id, gen, true); err != nil {
			t.Fatalf("MarkReady %s: %v", id, err)
		}
	}

	var ops atomic.Int64
	var wg sync.WaitGroup
	allowed := map[error]bool{
		nil: true, ErrClosed: true, ErrNoReady: true, ErrDeferred: true,
		ErrPinnedUnavailable: true, ErrDuplicate: true, ErrLeaseReleased: true,
		ErrStaleGeneration: true, ErrInvalidState: true, ErrUnknownNode: true,
	}
	for w := 0; w < 8; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := 0; i < 150; i++ {
				flow := fmt.Sprintf("w%d-f%d", w, i)
				l, err := p.Acquire(AcquireRequest{FlowID: flow})
				if !allowed[err] {
					t.Errorf("Acquire %s: неожиданная ошибка %v", flow, err)
					continue
				}
				if err != nil {
					ops.Add(1)
					continue
				}
				if i%5 == 0 {
					err := p.Pin(l.ID)
					if !allowed[err] {
						t.Errorf("Pin %s: неожиданная ошибка %v", flow, err)
					}
					if err := p.Unpin(l.ID); !allowed[err] {
						t.Errorf("Unpin %s: неожиданная ошибка %v", flow, err)
					}
				}
				if i%7 == 0 {
					_ = p.Snapshot()
					_ = p.ActiveNode()
					_ = p.Tick()
				}
				if i%11 == 0 {
					if id, gen, ok := p.NextStart(); ok {
						_ = p.MarkReady(id, gen, i%2 == 0)
					}
				}
				if err := p.Release(l.ID); !allowed[err] {
					t.Errorf("Release %s: неожиданная ошибка %v", flow, err)
				}
				if i%13 == 0 {
					_, _ = p.Snapshot(), p.ActiveNode()
				}
				ops.Add(1)
			}
		}(w)
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		for ops.Load() < 300 {
			_ = p.Snapshot()
			_ = p.Tick()
		}
		p.Close()
	}()
	wg.Wait()

	s := p.Snapshot()
	if !s.Closed {
		t.Fatal("пул не закрыт после конкурентного Close")
	}
	for _, n := range s.Nodes {
		if n.ActiveFlows != 0 || n.Leases != 0 || n.Pinned != 0 {
			t.Fatalf("узел %s после Close: %+v", n.ID, n)
		}
	}
	if p.ActiveNode() != "" {
		t.Fatalf("ActiveNode=%q после Close", p.ActiveNode())
	}
}
