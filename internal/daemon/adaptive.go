package daemon

import (
	"context"
	"github.com/Blazeeers/bypass-manager/internal/domain/config"
	d "github.com/Blazeeers/bypass-manager/internal/domain/reachability"
	"github.com/Blazeeers/bypass-manager/internal/domain/routing"
	kr "github.com/Blazeeers/bypass-manager/internal/kernel/reachability"
	"github.com/Blazeeers/bypass-manager/internal/storage"
	"net"
	"strconv"
	"sync"
	"sync/atomic"
	"time"
)

// AdaptiveSession owns decisions for one confirmed external executor.
type AdaptiveSession struct {
	owner     *Server
	seed      map[string]storage.ReachabilityCacheEntry
	rules     []config.ProfileRoute
	Mode      string
	Idle      int
	policyID  string
	network   atomic.Value
	counter   atomic.Uint64
	Counts    func() (int64, int64)
	policy    d.Policy
	Check     func(context.Context, string, string) (bool, bool)
	sched     *kr.Scheduler
	probes    atomic.Int64
	dropped   atomic.Int64
	lastEvent atomic.Int64
	mu        sync.Mutex
	targets   map[string]time.Time
	epoch     atomic.Uint64
}

func (s *Server) newAdaptive(st *storage.State, node string, in *config.Input) *AdaptiveSession {
	cfg := routing.SettingsFrom(st.Data)
	rc := cfg.Reachability
	if rc.Mode == "off" || rc.Mode == "" || cfg.TunEnabled || cfg.Mode == "all" {
		return nil
	}
	needed := rc.Mode == "all_captured"
	for _, v := range in.ProfileRoutes {
		if v.Path == "adaptive" {
			needed = true
		}
	}
	if !needed {
		return nil
	}
	s.reachCoord.Configure(rc.MaxEntries, rc.Persist)
	a := &AdaptiveSession{owner: s, Mode: rc.Mode, Idle: rc.UDPIdleSeconds, policyID: s.routingSettingsKey(st) + ":" + node, policy: reachPolicyFromSettings(cfg)}
	a.rules = append([]config.ProfileRoute(nil), in.ProfileRoutes...)
	a.network.Store(s.reachNetworkID())
	if rc.Persist && s.reachCache != nil {
		if disk, err := s.reachCache.Load(); err == nil {
			a.seed = map[string]storage.ReachabilityCacheEntry{}
			for _, e := range disk.Entries {
				if validCached(e, time.Now()) && len(a.seed) < rc.MaxEntries {
					a.seed[e.KeyHMAC] = e
				}
			}
		}
	}
	if rc.ActiveChecks == "configured" {
		a.targets = map[string]time.Time{}
		for _, v := range in.ProfileRoutes {
			if v.Path == "adaptive" && v.Target != "" {
				a.targets[v.Target] = time.Time{}
			}
		}
		a.sched = kr.NewScheduler(kr.SchedulerOptions{Workers: rc.ProbeWorkers, ProbesPerMinute: rc.ProbesPerMinute, Probe: a})
	}
	return a
}
func (a *AdaptiveSession) Ready() {
	a.owner.liveReach.Store(a)
	if a.sched != nil {
		a.sched.Start()
	}
}
func (a *AdaptiveSession) Retire() {
	if a.owner != nil {
		a.owner.liveReach.CompareAndSwap(a, nil)
	}
	if a.sched != nil {
		a.sched.Stop()
	}
}
func (a *AdaptiveSession) key(target string, udp bool) (d.EndpointKey, error) {
	host, p, err := net.SplitHostPort(target)
	if err != nil {
		return d.EndpointKey{}, err
	}
	port, err := strconv.Atoi(p)
	if err != nil {
		return d.EndpointKey{}, err
	}
	transport := d.TransportTCP
	if udp {
		transport = d.TransportUDP
	}
	return d.NewEndpointKey(a.network.Load().(string), a.policyID, "default", transport, host, port)
}
func (a *AdaptiveSession) Route(target string, udp bool) (string, error) {
	key, err := a.key(target, udp)
	if err != nil {
		return "", err
	}
	a.mu.Lock()
	if len(a.seed) > 0 {
		h := a.owner.reachCache.KeyHMAC(key.String())
		if e, ok := a.seed[h]; ok {
			delete(a.seed, h)
			if validCached(e, time.Now()) && (e.State == "direct_ok" || e.State == "proxy_ok") {
				a.owner.reachCoord.Restore(key, d.Path(e.Preferred), time.UnixMilli(e.LastGoodMS), time.Duration(e.TTLMs)*time.Millisecond)
			}
		}
	}
	a.mu.Unlock()
	if a.sched != nil && !udp && key.Port == 443 && key.Family == d.FamilyName {
		a.mu.Lock()
		next, exists := a.targets[key.Host]
		now := time.Now()
		if exists && !now.Before(next) && a.match(key.Host, "", 0) == "adaptive" {
			a.targets[key.Host] = now.Add(5 * time.Minute)
			if !a.sched.Schedule(key, d.PathDirect, now) {
				a.dropped.Add(1)
			}
		}
		a.mu.Unlock()
	}
	result := a.owner.reachCoord.Decide(key, a.policy, d.Availability{DirectOK: true, ProxyOK: true})
	return string(result.Route), nil
}
func (a *AdaptiveSession) Epoch() uint64 { return a.epoch.Load() }
func (a *AdaptiveSession) ObserveAt(epoch uint64, target, tag string, udp, ok bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if epoch != a.Epoch() {
		return
	}
	if a.owner.liveReach.Load() != a {
		return
	}
	key, err := a.key(target, udp)
	if err != nil {
		return
	}
	a.record(key, tag, ok, -1)
}
func (a *AdaptiveSession) record(key d.EndpointKey, tag string, ok bool, rtt float64) {
	ev := d.Event{RTTMS: rtt, Type: d.EventFirstReply, Now: time.Now(), Path: d.Path(tag), Quality: d.QualityStrong, FlowID: a.counter.Add(1)}
	if !ok {
		ev.Type = d.EventConnectError
		ev.ErrorClass = d.ErrClassReset
	}
	st := a.owner.reachCoord.RecordEvent(key, ev)
	now := time.Now().Unix()
	if prev := a.lastEvent.Load(); prev < now && a.lastEvent.CompareAndSwap(prev, now) {
		a.owner.bus.Publish("reachability.changed", map[string]any{"state": st.String()})
	}
}

// Probe is invoked only for exact, configured HTTPS names used this session.
func (a *AdaptiveSession) Probe(ctx context.Context, key d.EndpointKey, path d.Path) kr.ProbeResult {
	result := kr.ProbeResult{Key: key, Path: path}
	epoch := a.epoch.Load()
	current := func() bool {
		return a.owner.liveReach.Load() == a && a.epoch.Load() == epoch && a.network.Load() == key.NetworkID
	}
	if !current() || a.Check == nil {
		return result
	}
	start := time.Now()
	ok, measured := a.Check(ctx, key.Host, string(path))
	a.probes.Add(1)
	if !measured || !current() || ctx.Err() == context.Canceled {
		return result
	}
	result.RTTMS = float64(time.Since(start).Microseconds()) / 1000
	result.OK = ok
	a.mu.Lock()
	if !current() {
		a.mu.Unlock()
		return result
	}
	a.record(key, string(path), ok, result.RTTMS)
	a.mu.Unlock()
	if path == d.PathDirect && !ok {
		a.sched.Schedule(key, d.PathProxy, time.Now())
		a.mu.Lock()
		a.targets[key.Host] = time.Now().Add(30 * time.Second)
		a.mu.Unlock()
	}
	return result
}
