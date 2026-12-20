package daemon

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/kernel/failover"
	"github.com/Blazeeers/bypass-manager/internal/storage"
)

func (s *Server) recoveryLoop() {
	t := time.NewTicker(time.Second)
	defer t.Stop()
	for {
		select {
		case <-s.stopCh:
			return
		case <-t.C:
			s.recoveryTick()
		}
	}
}

// A separate store avoids advancing the user's config revision for samples.
func (s *Server) recoveryTick() {
	a := &s.failover
	if !s.failoverEnabled || a.permit == nil || !a.run.TryLock() {
		return
	}
	defer a.run.Unlock()
	if s.stopping() {
		return
	}
	st, e := s.store.Load()
	if e != nil || s.admitSession(st, "", true) != nil {
		return
	}
	ex := s.currentExecutor()
	if ex == nil {
		return
	}
	x := ex.Status()
	if x.Generation != int64(connGeneration(st)) || !x.Running {
		return
	}
	if x.Generation == a.generation && x.PathMeasuredAt.UnixNano() <= a.lastSample {
		return
	}
	changed := a.generation != x.Generation
	a.generation = x.Generation
	a.lastSample = x.PathMeasuredAt.UnixNano()
	network, eligible := a.permit(st, x)
	proof, ok := s.namespaceProof()
	now := s.nowFunc()
	age := now.Sub(x.PathMeasuredAt)
	obs := failover.Observation{NowMS: now.UnixMilli(), Fresh: !x.PathMeasuredAt.IsZero() && age >= 0 && age <= pathFreshnessWindow, NetworkOK: network, GuardOK: ok, Degraded: x.Path == "unavailable", Current: activeNodeOf(st), Allowed: allowedNodesOf(st), EngineOK: eligible}
	if st.Data["selection_mode"] != "auto" {
		obs.Pinned = obs.Current
		if obs.Pinned == "" {
			return
		}
	}
	db := storage.NewStore(filepath.Join(s.dataDir, "recovery"))
	saved, err := db.Load()
	if err != nil {
		return
	}
	var b failover.Budget
	if saved.Revision != 0 {
		raw, ok := saved.Data["budget"].(string)
		if !ok || json.Unmarshal([]byte(raw), &b) != nil {
			return
		}
	}
	old := b
	if changed {
		b.Failures = 0
	}
	d, next := failover.Sample(a.policy, obs, b)
	if old != next {
		raw, _ := json.Marshal(next)
		if _, err := db.Save(func(out *storage.State) { out.Data["budget"] = string(raw) }); err != nil {
			return
		}
	}
	a.mu.Lock()
	a.last = d
	a.budget = next
	a.mu.Unlock()
	if d.Action != "check_ready" && d.Action != "reconnect_current" {
		return
	}
	if !s.sameGuard(proof) || s.stopping() {
		return
	}
	// Revision checks in both handlers reject concurrent manual changes.
	rev := st.Revision
	number := func(v int) json.Number { return json.Number(strconv.Itoa(v)) }
	id := fmt.Sprintf("recovery-%d-%d-%d", rev, x.Generation, now.UnixMilli())
	if d.Action == "check_ready" {
		cat, _ := st.Data["catalog"].(map[string]any)
		out, perr := s.handleConnectionSelect(map[string]any{"operation_id": id + "-select", "node_id": d.Node, "mode": "auto", "expected_config_rev": number(rev), "catalog_rev": number(intFromValue(cat["rev"]))})
		if perr != nil {
			return
		}
		rev = intFromValue(out["config_rev"])
	}
	if s.stopping() || !s.sameGuard(proof) {
		return
	}
	_, perr := s.handleConnectionRestart(map[string]any{"operation_id": id + "-restart", "expected_config_rev": number(rev)})
	a.mu.Lock()
	defer a.mu.Unlock()
	if perr != nil {
		a.last.Reason = "restart_failed"
	} else {
		a.last.Reason = "restart_confirmed"
	}
	a.last.NextAllowedMS = next.LastActionMS + a.policy.PauseMS
}

// Only explicitly authorized candidates with recent advisory evidence can
// participate. Binding sources does not grant permission to run recovery.
func (s *Server) bindRecoveryPolicy(ex SessionExecutor) {
	source, ok := ex.(interface {
		RecoveryCandidates(int, string) (bool, string)
		RecoveryCompatible(string, string) bool
	})
	if !ok {
		return
	}
	s.failover.permit = func(st *storage.State, x ExecutorStatus) (bool, map[string]bool) {
		cat, _ := st.Data["catalog"].(map[string]any)
		current := activeNodeOf(st)
		network, alt := source.RecoveryCandidates(intFromValue(cat["rev"]), current)
		allowed := map[string]bool{}
		if !network || current == "" || st.Data["applied_node"] != current {
			return false, allowed
		}
		endpoint, e := nodeEndpoint(st.Data, current)
		if e != nil {
			return false, allowed
		}
		allowed[current] = true
		// Never downgrade an encrypted external path to a plain endpoint.
		// P1.3: альтернатива разрешена в обычном режиме и запрещена при TUN.
		if candidate, e := nodeEndpoint(st.Data, alt); e == nil && alt != "" && strings.HasPrefix(candidate, "external:") && strings.HasPrefix(endpoint, "external:") && !x.TUN && source.RecoveryCompatible(endpoint, candidate) {
			allowed[alt] = true
		}
		return true, allowed
	}
}
