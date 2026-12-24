package daemon

import (
	"crypto/sha256"
	"encoding/hex"
	"sort"
	"strings"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/kernel/nodepool"
)

// ExitCandidate — запись единого реестра выходов (план §3 п.2): AlternateExit
// + меты каталога node_router + состояние пула узлов. Реестр — единственный
// источник кандидатов для compareExits/compareUDPExits/rankPaths.
type ExitCandidate struct {
	NodeID           string
	Generation       string
	Transports       []string
	Engine           string
	PackageOK        bool
	PackageExpiresAt time.Time
	Pinned           bool
	Explicit         bool
	Ready            bool
	Draining         bool
	Leases           int
	Tag              string
	Alias            string
}

// SupportsTCP — выход несёт TCP (пустой набор транспортов у legacy-кандидата
// считается TCP-only).
func (c ExitCandidate) SupportsTCP() bool {
	if len(c.Transports) == 0 {
		return true
	}
	for _, t := range c.Transports {
		if t == "tcp" {
			return true
		}
	}
	return false
}

// SupportsUDP — выход несёт UDP. TCP-only узел UDP не поддерживает: признак
// не выводится из наличия TCP.
func (c ExitCandidate) SupportsUDP() bool {
	for _, t := range c.Transports {
		if t == "udp" {
			return true
		}
	}
	return false
}

// Usable — пригоден ли выход для новых проб и выбора: пакет активен и не
// истёк, узел не draining.
func (c ExitCandidate) Usable(now time.Time) bool {
	if !c.PackageOK || c.Draining {
		return false
	}
	if !c.PackageExpiresAt.IsZero() && !c.PackageExpiresAt.After(now) {
		return false
	}
	return true
}

// UnusableReason — причина непригодности для новых проб/выбора ("" — пригоден).
func (c ExitCandidate) UnusableReason(now time.Time) string {
	switch {
	case !c.PackageOK:
		return "package_unavailable"
	case !c.PackageExpiresAt.IsZero() && !c.PackageExpiresAt.After(now):
		return "package_expired"
	case c.Draining:
		return "draining"
	}
	return ""
}

// exitRegistryGeneration — тег поколения реестра: провайдер/поколение из
// меты, если задано, иначе детерминированный хэш состава мет + выбранных тегов.
func exitRegistryGeneration(a *AdaptiveSession, cands []ExitCandidate) string {
	var parts []string
	for _, c := range cands {
		if p := a.exitMetaTag(c.NodeID); p != "" {
			parts = append(parts, c.NodeID+"="+p)
		}
	}
	if len(parts) > 0 {
		sort.Strings(parts)
		sum := sha256.Sum256([]byte(strings.Join(parts, "\n")))
		return "meta-" + hex.EncodeToString(sum[:6])
	}
	rows := make([]string, 0, len(cands))
	for _, c := range cands {
		exp := ""
		if !c.PackageExpiresAt.IsZero() {
			exp = c.PackageExpiresAt.UTC().Format(time.RFC3339)
		}
		rows = append(rows, strings.Join([]string{
			c.NodeID, strings.Join(c.Transports, ","), c.Engine, c.Tag,
			exp, boolBit(c.PackageOK), boolBit(c.Pinned), boolBit(c.Explicit),
		}, "|"))
	}
	sort.Strings(rows)
	a.alt.mu.Lock()
	for _, ch := range a.alt.choices {
		rows = append(rows, "choice:"+ch.exit.ID+"="+ch.exit.Tag)
	}
	a.alt.mu.Unlock()
	sort.Strings(rows)
	sum := sha256.Sum256([]byte(strings.Join(rows, "\n")))
	return "g-" + hex.EncodeToString(sum[:6])
}

func boolBit(b bool) string {
	if b {
		return "1"
	}
	return "0"
}

// exitMetaTag — провайдер/поколение из меты узла (если каталог их задал).
func (a *AdaptiveSession) exitMetaTag(id string) string {
	if a == nil || a.owner == nil || a.owner.store == nil {
		return ""
	}
	st, err := a.owner.store.Load()
	if err != nil || st == nil {
		return ""
	}
	catalog, _ := st.Data["catalog"].(map[string]any)
	nodes, _ := catalog["nodes"].([]any)
	for _, item := range nodes {
		obj, ok := item.(map[string]any)
		if !ok {
			continue
		}
		objID, _ := obj["id"].(string)
		if objID != id {
			continue
		}
		for _, key := range []string{"provider_generation", "generation", "provider_id", "provider"} {
			if s := optString(obj[key]); s != "" {
				return key + ":" + s
			}
		}
		return ""
	}
	return ""
}

// exitRegistry собирает кандидатов из alternate, node_router (metas) и пула
// узлов. Узел, отсутствующий в метах (например, выход, заданный
// ConfigureExits в тестах), остаётся кандидатом со своими транспортами.
func (a *AdaptiveSession) exitRegistry(now time.Time) []ExitCandidate {
	if a == nil {
		return nil
	}
	poolState := map[string]nodepool.NodeState{}
	hasPool := false
	if a.nr != nil && a.nr.pool != nil {
		snap := a.nr.pool.Snapshot()
		for _, n := range snap.Nodes {
			poolState[n.ID] = n
		}
		hasPool = len(snap.Nodes) > 0 || snap.MaxReady > 0
	}
	altCands := a.altSnapshot().candidates
	altByID := map[string]AlternateExit{}
	for _, x := range altCands {
		if x.ID != "" {
			altByID[x.ID] = x
		}
	}
	var order []string
	seen := map[string]bool{}
	var metas map[string]nodeMeta
	if a.nr != nil {
		a.nr.mu.Lock()
		metas = make(map[string]nodeMeta, len(a.nr.metas))
		for id, m := range a.nr.metas {
			metas[id] = m
		}
		for _, id := range a.nr.order {
			if !seen[id] {
				seen[id] = true
				order = append(order, id)
			}
		}
		a.nr.mu.Unlock()
		for id := range metas {
			if !seen[id] {
				seen[id] = true
				order = append(order, id)
			}
		}
	}
	for _, x := range altCands {
		if x.ID != "" && !seen[x.ID] {
			seen[x.ID] = true
			order = append(order, x.ID)
		}
	}
	out := make([]ExitCandidate, 0, len(order))
	for _, id := range order {
		c := ExitCandidate{NodeID: id, PackageOK: true, Ready: true}
		if m, ok := metas[id]; ok {
			c.Transports = transportsForMeta(m)
			c.Engine = m.engine
			c.PackageOK = m.packageOK
			c.PackageExpiresAt = m.expires
			c.Pinned = m.pinned
			c.Explicit = m.explicit
		} else {
			c.Transports = []string{"tcp"}
		}
		if x, ok := altByID[id]; ok {
			c.Tag, c.Alias = x.Tag, x.Alias
			if len(x.Protocols) > 0 {
				c.Transports = append([]string(nil), x.Protocols...)
			}
			if !x.expires.IsZero() && (c.PackageExpiresAt.IsZero() || x.expires.Before(c.PackageExpiresAt)) {
				c.PackageExpiresAt = x.expires
			}
		}
		if hasPool {
			if n, ok := poolState[id]; ok {
				c.Ready = n.Status == nodepool.StatusReady
				c.Draining = n.Status == nodepool.StatusDraining
				c.Leases = n.Leases
				if c.Leases == 0 {
					c.Leases = n.ActiveFlows
				}
			} else {
				c.Ready = false
			}
		}
		out = append(out, c)
	}
	gen := exitRegistryGeneration(a, out)
	for i := range out {
		out[i].Generation = gen
	}
	return out
}

// transportsForMeta — UDP только при явном указании: protocols содержит
// udp или в каталоге задано udp=true. Из TCP-only узла (без udp=true) UDP
// не выводится; дефолтный tcp не отменяет явный udp=true.
func transportsForMeta(m nodeMeta) []string {
	if len(m.protocols) == 0 {
		if m.udpExplicit {
			return []string{"tcp", "udp"}
		}
		return []string{"tcp"}
	}
	hasUDP := slicesContains(m.protocols, "udp")
	if !hasUDP && m.udpExplicit {
		hasUDP = true
	}
	out := make([]string, 0, len(m.protocols)+1)
	for _, p := range m.protocols {
		if p != "" && !slicesContains(out, p) {
			out = append(out, p)
		}
	}
	if hasUDP && !slicesContains(out, "udp") {
		out = append(out, "udp")
	}
	if len(out) == 0 {
		out = []string{"tcp"}
	}
	return out
}

func slicesContains(list []string, v string) bool {
	for _, s := range list {
		if s == v {
			return true
		}
	}
	return false
}
