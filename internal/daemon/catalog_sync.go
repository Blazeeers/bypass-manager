package daemon

import (
	"sort"
	"strings"

	"github.com/Blazeeers/bypass-manager/internal/domain/automation"
	"github.com/Blazeeers/bypass-manager/internal/domain/routing"
	"github.com/Blazeeers/bypass-manager/internal/storage"
)

// syncLiveCatalog notifies the live adaptive session after a committed
// catalog replacement without touching the network or reloading storage.
func (s *Server) syncLiveCatalog(st *storage.State) {
	if a := s.liveReach.Load(); a != nil {
		a.syncCatalog(st)
	}
}

func catalogNodeObjects(data map[string]any) map[string]map[string]any {
	catalog, _ := data["catalog"].(map[string]any)
	nodes, _ := catalog["nodes"].([]any)
	out := make(map[string]map[string]any, len(nodes))
	for _, item := range nodes {
		obj, ok := item.(map[string]any)
		if !ok {
			continue
		}
		id, _ := obj["id"].(string)
		if id != "" {
			out[id] = obj
		}
	}
	return out
}

func mapHasKey(m map[string]any, key string) bool {
	_, ok := m[key]
	return ok
}

func catalogMetaEntry(id string, obj map[string]any, old nodeMeta, hadOld bool, explicitServer bool, pinnedNode string) nodeMeta {
	m := nodeMeta{
		id:        id,
		protocols: nodeProtocols(obj),
		udp:       true,
		engine:    optString(obj["engine"]),
		packageOK: true,
		expires:   nodeExpires(obj["package_expires_at"]),
		pinned:    optBool(obj["pinned"]) || id == pinnedNode,
		explicit:  optBool(obj["explicit"]) || explicitServer,
		endpoint:  optString(obj["endpoint"]),
	}
	if hadOld {
		if !mapHasKey(obj, "protocols") && !mapHasKey(obj, "protocol") {
			m.protocols = append([]string(nil), old.protocols...)
		}
		if !mapHasKey(obj, "udp") {
			m.udp = old.udp
			m.udpExplicit = old.udpExplicit
		}
		if m.engine == "" {
			m.engine = old.engine
		}
		if !mapHasKey(obj, "package_ok") {
			m.packageOK = old.packageOK
		}
		if !mapHasKey(obj, "package_expires_at") {
			m.expires = old.expires
		}
		if !mapHasKey(obj, "explicit") && !explicitServer {
			m.explicit = old.explicit
		}
	}
	if v, ok := obj["udp"].(bool); ok {
		m.udp = v
		m.udpExplicit = v
	} else if mapHasKey(obj, "udp") {
		m.udp = true
		m.udpExplicit = false
	}
	if v, ok := obj["package_ok"].(bool); ok {
		m.packageOK = v
	} else if mapHasKey(obj, "package_ok") {
		m.packageOK = true
	}
	return m
}

func sameNodeMeta(a, b nodeMeta) bool {
	return sameStrings(a.protocols, b.protocols) && a.udp == b.udp && a.udpExplicit == b.udpExplicit &&
		a.engine == b.engine && a.packageOK == b.packageOK && a.expires.Equal(b.expires) &&
		a.pinned == b.pinned && a.explicit == b.explicit && a.endpoint == b.endpoint && a.stale == b.stale
}

func sameStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func sameAlternateExits(a, b []AlternateExit) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].ID != b[i].ID || a[i].Alias != b[i].Alias || a[i].Tag != b[i].Tag ||
			!sameStrings(a[i].Protocols, b[i].Protocols) || !a[i].expires.Equal(b[i].expires) {
			return false
		}
	}
	return true
}

func catalogCandidateOrder(requested []string, order []string, active, dormant []AlternateExit, general bool) []string {
	seen := map[string]bool{}
	var ids []string
	add := func(id string) {
		if id == "" || seen[id] {
			return
		}
		seen[id] = true
		ids = append(ids, id)
	}
	for _, id := range requested {
		add(id)
	}
	if general {
		for _, id := range order {
			add(id)
		}
	}
	for _, x := range active {
		add(x.ID)
	}
	dormantIDs := make([]string, 0, len(dormant))
	for _, x := range dormant {
		if x.ID != "" {
			dormantIDs = append(dormantIDs, x.ID)
		}
	}
	sort.Strings(dormantIDs)
	for _, id := range dormantIDs {
		add(id)
	}
	return ids
}

// syncCatalog rebuilds catalog metadata and alternate candidates for the live
// session without touching the network, recreating the pool or dropping active
// flow leases. Configured exits retain their provider identity across temporary
// catalog ineligibility; newly eligible nodes are exposed uninstalled.
func (a *AdaptiveSession) syncCatalog(st *storage.State) {
	if a == nil || st == nil || a.nr == nil {
		return
	}
	data := st.Data
	requested := a.requestedPolicyNodeIDs()
	requestedSet := make(map[string]bool, len(requested))
	for _, id := range requested {
		requestedSet[id] = true
	}
	explicitServers := map[string]bool{}
	for _, r := range a.rules {
		if r.Server != "" {
			explicitServers[r.Server] = true
		}
	}
	now := a.now()
	auto, _ := adaptiveAutomation(data, routing.SettingsFrom(data))
	allow := make(map[string]bool, len(auto.Pool.Allow))
	for _, id := range auto.Pool.Allow {
		allow[id] = true
	}
	allowed := func(id string) bool { return len(allow) == 0 || allow[id] }
	pinnedNode := ""
	if active, _ := data["active_node"].(string); active != "" {
		if mode, _ := data["selection_mode"].(string); mode != "auto" {
			pinnedNode = active
		}
	}
	general := pinnedNode == "" && auto.Pool.MaxReady > 1 &&
		effectiveBool(a.switches(), automation.SwitchSelectPath) &&
		effectiveBool(a.switches(), automation.SwitchSelectNode) &&
		effectiveBool(a.switches(), automation.SwitchSwitchNode) &&
		!effectiveBool(a.switches(), automation.SwitchAskBeforeSwitch) &&
		effectiveBool(a.switches(), automation.SwitchMultiNode)

	a.nr.mu.Lock()
	oldPinned := a.nr.pinned
	oldMetas := make(map[string]nodeMeta, len(a.nr.metas))
	for id, m := range a.nr.metas {
		oldMetas[id] = m
	}
	a.nr.mu.Unlock()

	b := &a.alt
	b.mu.Lock()
	oldCandidates := append([]AlternateExit(nil), b.candidates...)
	oldDormant := make(map[string]AlternateExit, len(b.dormant))
	for id, x := range b.dormant {
		oldDormant[id] = x
	}

	catalog, _ := data["catalog"].(map[string]any)
	rawNodes, _ := catalog["nodes"].([]any)
	removed := map[string]bool{}
	remapped := map[string]bool{}
	engineChanged := map[string]bool{}
	nextMetas := make(map[string]nodeMeta, len(rawNodes)+1)
	nextOrder := make([]string, 0, len(rawNodes)+1)
	metaChanged := false
	for _, item := range rawNodes {
		obj, ok := item.(map[string]any)
		if !ok {
			continue
		}
		id, _ := obj["id"].(string)
		if id == "" || !allowed(id) {
			continue
		}
		old, hadOld := oldMetas[id]
		m := catalogMetaEntry(id, obj, old, hadOld, explicitServers[id], pinnedNode)
		if hadOld && id != a.nr.engine {
			if old.endpoint != "" && m.endpoint != old.endpoint {
				remapped[id] = true
			}
			if old.engine != "" && optString(obj["engine"]) != "" && old.engine != m.engine {
				remapped[id] = true
				engineChanged[id] = true
			}
		}
		if remapped[id] {
			m.stale = "node_unavailable"
		}
		if !hadOld || !sameNodeMeta(old, m) {
			metaChanged = true
		}
		nextMetas[id] = m
		nextOrder = append(nextOrder, id)
	}
	for id, old := range oldMetas {
		if _, exists := nextMetas[id]; exists {
			continue
		}
		if id == a.nr.engine {
			nextMetas[id] = old
			nextOrder = append(nextOrder, id)
			continue
		}
		removed[id] = true
		metaChanged = true
	}
	seenOrder := map[string]bool{}
	finalOrder := make([]string, 0, len(nextOrder))
	for _, id := range nextOrder {
		if seenOrder[id] {
			continue
		}
		seenOrder[id] = true
		finalOrder = append(finalOrder, id)
	}

	activeByID := map[string]AlternateExit{}
	for _, x := range oldCandidates {
		if x.ID != "" {
			if _, exists := activeByID[x.ID]; !exists {
				activeByID[x.ID] = x
			}
		}
	}
	dormantList := make([]AlternateExit, 0, len(oldDormant))
	for _, x := range oldDormant {
		dormantList = append(dormantList, x)
	}
	desired := catalogCandidateOrder(requested, finalOrder, oldCandidates, dormantList, general)

	kept := make([]AlternateExit, 0, len(desired))
	dormant := map[string]AlternateExit{}
	for _, id := range desired {
		m, metaOK := nextMetas[id]
		managed, hasManaged := activeByID[id]
		if !hasManaged {
			managed, hasManaged = oldDormant[id]
		}
		ep, err := nodeEndpoint(data, id)
		alias, external := strings.CutPrefix(ep, "external:")
		alias = strings.TrimSpace(alias)
		aliasOK := err == nil && external && alias != ""
		installedMismatch := hasManaged && managed.Tag != "" && managed.Alias != "" && managed.Alias != alias
		if installedMismatch {
			if metaOK {
				m.stale = "node_unavailable"
				if !sameNodeMeta(oldMetas[id], m) {
					metaChanged = true
				}
				nextMetas[id] = m
			}
		} else if metaOK && m.stale != "" && !engineChanged[id] {
			// Uninstalled candidates can follow the current catalog endpoint.
			// Installed providers only clear stale when the endpoint identity
			// matches their owned alias again.
			if !hasManaged || managed.Tag == "" || managed.Alias == alias {
				m.stale = ""
				if !sameNodeMeta(oldMetas[id], m) {
					metaChanged = true
				}
				nextMetas[id] = m
			}
		}
		eligible := metaOK && aliasOK && id != a.nr.engine && m.stale == "" && !m.pinned && m.packageOK &&
			(m.expires.IsZero() || now.Before(m.expires)) && !(m.explicit && !requestedSet[id])
		var protocols []string
		if eligible {
			protocols = transportsForMeta(m)
			if len(protocols) == 0 {
				eligible = false
			}
		}
		if eligible {
			var x AlternateExit
			if hasManaged {
				x = managed
				if x.Tag == "" || x.Alias == "" {
					x.Alias = alias
				}
			} else {
				x = AlternateExit{ID: id, Alias: alias}
			}
			x.Protocols = append([]string(nil), protocols...)
			x.expires = m.expires
			kept = append(kept, x)
			continue
		}
		if hasManaged && managed.Tag != "" {
			// Preserve only installed provider identity (including its runtime
			// tag and original alias) for a later eligible catalog update.
			if managed.ID == "" {
				managed.ID = id
			}
			dormant[id] = managed
		}
	}

	if len(dormant) == 0 {
		dormant = nil
	}
	b.candidates = kept
	b.dormant = dormant
	b.mu.Unlock()

	pinChanged := oldPinned != pinnedNode
	mainUDPDisabled := catalogMainUDPDisabled(st, a.nr.engine)
	a.nr.mu.Lock()
	a.nr.metas = nextMetas
	a.nr.order = finalOrder
	a.nr.pinned = pinnedNode
	a.nr.mainUDPDisabled = mainUDPDisabled
	if a.nr.pool != nil {
		for id := range removed {
			_ = a.nr.pool.Drain(id)
		}
		for id := range remapped {
			_ = a.nr.pool.Drain(id)
		}
	}
	a.nr.mu.Unlock()

	changed := len(removed) > 0 || len(remapped) > 0 || metaChanged || pinChanged || !sameAlternateExits(oldCandidates, kept)
	if changed {
		a.stopComparison()
		tagsByNode := func(cands []AlternateExit, dormant map[string]AlternateExit) map[string]string {
			out := map[string]string{}
			for _, x := range cands {
				if x.ID != "" && x.Tag != "" {
					out[x.ID] = x.Tag
				}
			}
			for id, x := range dormant {
				if x.Tag != "" {
					out[id] = x.Tag
				}
			}
			return out
		}
		oldTags := tagsByNode(oldCandidates, oldDormant)
		newTags := tagsByNode(kept, dormant)
		invalidTags := map[string]bool{}
		for id, old := range oldMetas {
			cur, ok := nextMetas[id]
			if oldTags[id] != newTags[id] {
				if oldTags[id] != "" {
					invalidTags[oldTags[id]] = true
				}
				if newTags[id] != "" {
					invalidTags[newTags[id]] = true
				}
			}
			if id == a.nr.engine {
				if !ok || !sameNodeMeta(old, cur) {
					invalidTags["proxy"] = true
				}
				continue
			}
			if ok && sameNodeMeta(old, cur) {
				continue
			}
			if tag := oldTags[id]; tag != "" {
				invalidTags[tag] = true
			}
			if tag := newTags[id]; tag != "" {
				invalidTags[tag] = true
			}
		}
		for id, cur := range nextMetas {
			if id == a.nr.engine {
				old, had := oldMetas[id]
				if !had || !sameNodeMeta(old, cur) {
					invalidTags["proxy"] = true
				}
				continue
			}
			old, had := oldMetas[id]
			if had && sameNodeMeta(old, cur) {
				continue
			}
			if tag := oldTags[id]; tag != "" {
				invalidTags[tag] = true
			}
			if tag := newTags[id]; tag != "" {
				invalidTags[tag] = true
			}
		}
		if a.policyMemo != nil {
			a.policyMemo.invalidateTags(invalidTags)
		}
	}
}
