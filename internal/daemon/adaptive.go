package daemon

import (
	"github.com/Blazeeers/bypass-manager/internal/domain/config"
	d "github.com/Blazeeers/bypass-manager/internal/domain/reachability"
	"github.com/Blazeeers/bypass-manager/internal/domain/routing"
	"github.com/Blazeeers/bypass-manager/internal/storage"
	"net"
	"strconv"
	"sync/atomic"
	"time"
)

// AdaptiveSession owns decisions for one confirmed external executor.
type AdaptiveSession struct {
	owner    *Server
	Mode     string
	Idle     int
	policyID string
	network  atomic.Value
	counter  atomic.Uint64
	Counts   func() (int64, int64)
	policy   d.Policy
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
	a.network.Store(s.reachNetworkID())
	return a
}
func (a *AdaptiveSession) Ready()  { a.owner.liveReach.Store(a) }
func (a *AdaptiveSession) Retire() { a.owner.liveReach.CompareAndSwap(a, nil) }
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
	result := a.owner.reachCoord.Decide(key, a.policy, d.Availability{DirectOK: true, ProxyOK: true})
	return string(result.Route), nil
}
func (a *AdaptiveSession) Observe(target, tag string, udp, ok bool) {
	if a.owner.liveReach.Load() != a {
		return
	}
	key, err := a.key(target, udp)
	if err != nil {
		return
	}
	ev := d.Event{Type: d.EventFirstReply, Now: time.Now(), Path: d.Path(tag), Quality: d.QualityStrong, FlowID: a.counter.Add(1)}
	if !ok {
		ev.Type = d.EventConnectError
		ev.ErrorClass = d.ErrClassReset
	}
	a.owner.reachCoord.RecordEvent(key, ev)
}
