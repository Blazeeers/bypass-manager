package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/domain/routing"
	"github.com/Blazeeers/bypass-manager/internal/kernel/jobs"
	"github.com/Blazeeers/bypass-manager/internal/kernel/operations"
	"github.com/Blazeeers/bypass-manager/internal/probe"
	"github.com/Blazeeers/bypass-manager/internal/protocol"
	"github.com/Blazeeers/bypass-manager/internal/storage"
)

// routes.* — слои маршрутных решений (P1.1.2): список, аудит доменов,
// откат, принудительный reconfigure. Слои и снимки — в routing-
// хранилище (Data["layers"], Data["snapshots"], Data["last_audit_ms"]);
// ревизию пользовательских настроек не двигают.

// auditProbeTimeout — бюджет одной пробы домена.
const auditProbeTimeout = 8 * time.Second

// DomainProber — порт пробы домена (инъектируется в тестах; по умолчанию —
// probe.CheckDomain).
type DomainProber interface {
	Check(ctx context.Context, domain, proxyAddr string, viaProxy bool, timeout time.Duration) (ok bool, detail string)
}

// SetDomainProber задаёт пробера доменов (nil — по умолчанию).
func (s *Server) SetDomainProber(p DomainProber) {
	s.healthMu.Lock()
	defer s.healthMu.Unlock()
	s.domainProbe = p
}

func (s *Server) domainProber() DomainProber {
	s.healthMu.Lock()
	defer s.healthMu.Unlock()
	if s.domainProbe != nil {
		return s.domainProbe
	}
	return domainProberFunc(probe.CheckDomain)
}

type domainProberFunc func(ctx context.Context, domain, proxyAddr string, viaProxy bool, timeout time.Duration) (bool, string)

func (f domainProberFunc) Check(ctx context.Context, domain, proxyAddr string, viaProxy bool, timeout time.Duration) (bool, string) {
	return f(ctx, domain, proxyAddr, viaProxy, timeout)
}

func (s *Server) domainProberWithPolicy(hp healthProbePolicy) DomainProber {
	s.healthMu.Lock()
	custom := s.domainProbe
	s.healthMu.Unlock()
	if custom != nil {
		return custom
	}
	// The supplied snapshot is kept for compatibility, but every callback
	// re-authorizes live state so redirects and resolved addresses cannot use
	// stale policy after a concurrent settings.patch.
	return domainProberFunc(func(ctx context.Context, domain, proxyAddr string, viaProxy bool, timeout time.Duration) (bool, string) {
		return probe.CheckDomainWithPolicy(ctx, domain, proxyAddr, viaProxy, timeout,
			func(host string, via bool) bool {
				return hp.routeAllowedMainOnly(host, via) && s.auditHostAllowed(ctx, host, via)
			},
			func(host, addr string, via bool) bool {
				return hp.routeAllowedResolvedMainOnly(host, addr, via) && s.auditHostAllowedResolved(ctx, host, addr, via)
			})
	})
}

// domainProberWithLivePolicy re-evaluates audit policy for every hostname,
// redirect and resolved address inside a probe, so a concurrent settings.patch
// cannot rely on an earlier authorization snapshot.
func (s *Server) domainProberWithLivePolicy() DomainProber {
	s.healthMu.Lock()
	custom := s.domainProbe
	s.healthMu.Unlock()
	if custom != nil {
		return custom
	}
	allow := func(ctx context.Context, host, addr string, via bool, resolved bool) bool {
		if ctx.Err() != nil || s.stopping() {
			return false
		}
		_, _, hp, _, err := s.auditProbeState(ctx)
		if err != nil {
			return false
		}
		if resolved {
			return hp.routeAllowedResolvedMainOnly(host, addr, via)
		}
		return hp.routeAllowedMainOnly(host, via)
	}
	return domainProberFunc(func(ctx context.Context, domain, proxyAddr string, viaProxy bool, timeout time.Duration) (bool, string) {
		return probe.CheckDomainWithPolicy(ctx, domain, proxyAddr, viaProxy, timeout,
			func(host string, via bool) bool { return allow(ctx, host, "", via, false) },
			func(host, addr string, via bool) bool { return allow(ctx, host, addr, via, true) })
	})
}

func (s *Server) auditHostAllowed(ctx context.Context, host string, via bool) bool {
	if ctx.Err() != nil || s.stopping() {
		return false
	}
	_, _, hp, _, err := s.auditProbeState(ctx)
	return err == nil && hp.routeAllowedMainOnly(host, via)
}

func (s *Server) auditHostAllowedResolved(ctx context.Context, host, addr string, via bool) bool {
	if ctx.Err() != nil || s.stopping() {
		return false
	}
	_, _, hp, _, err := s.auditProbeState(ctx)
	return err == nil && hp.routeAllowedResolvedMainOnly(host, addr, via)
}

// auditProbeState loads a fresh authorization snapshot without holding any
// daemon operation mutex. Callers use it before every direct/proxy probe so
// concurrent settings changes cannot reuse stale permissions.
func (s *Server) auditProbeState(ctx context.Context) (*storage.State, routing.Settings, healthProbePolicy, string, error) {
	st, err := s.store.Load()
	if err != nil {
		return nil, routing.Settings{}, healthProbePolicy{}, "", err
	}
	proxyAddr := ""
	if normalizeSessionState(connStatus(st)) == SessionRunning {
		if ex := s.currentExecutor(); ex != nil {
			if x := ex.Status(); x.Running && x.Path == "verified" {
				proxyAddr = x.ListenAddr
			}
		}
	}
	settings := routing.SettingsFrom(st.Data)
	zapret := false
	if dpi := s.dpiController(); dpi != nil {
		zapret = dpi.Status(ctx).Observed == "running"
	}
	if settings.ZapretUserOff {
		zapret = false
	}
	return st, settings, s.newHealthProbePolicy(st, settings, zapret), proxyAddr, nil
}

// handleRoutesList — {overrides, effective, last_audit_ms, snapshots}.
func (s *Server) handleRoutesList(params map[string]any) (map[string]any, *protocol.Error) {
	layers := s.loadLayers()
	overrides := []map[string]any{}
	for _, o := range layers.Audit {
		overrides = append(overrides, overrideJSON(o))
	}
	for _, o := range layers.Escalation {
		overrides = append(overrides, overrideJSON(o))
	}
	for _, o := range layers.ZapretOff {
		overrides = append(overrides, overrideJSON(o))
	}
	for domain, path := range layers.User {
		overrides = append(overrides, map[string]any{
			"domain": domain, "path": string(path), "source": string(routing.SourceUser), "at_ms": 0,
		})
	}
	sort.Slice(overrides, func(i, j int) bool {
		return overrides[i]["domain"].(string) < overrides[j]["domain"].(string)
	})
	effective := map[string]any{}
	for domain, path := range layers.Effective() {
		effective[domain] = string(path)
	}
	return map[string]any{
		"overrides":     overrides,
		"effective":     effective,
		"last_audit_ms": s.lastAuditMS(),
		"snapshots":     len(s.loadSnapshots()),
	}, nil
}

func overrideJSON(o routing.Override) map[string]any {
	return map[string]any{
		"domain": o.Domain, "path": string(o.Path), "source": string(o.Source), "at_ms": o.AtMS,
	}
}

// handleRoutesAudit — аудит доменов (длинное задание): для каждого домена
// проба напрямую и через прокси (если сеанс verified); вердикты →
// AuditApply; dry_run — план без записи; иначе снимок + слои +
// reconfigure.
func (s *Server) handleRoutesAudit(params map[string]any) (map[string]any, *protocol.Error) {
	id, _ := params["operation_id"].(string)
	if id == "" {
		return nil, protocol.InvalidParams("нужен operation_id")
	}
	dryRun, _ := params["dry_run"].(bool)
	full, _ := params["full"].(bool)
	s.operationMu.Lock()
	defer s.operationMu.Unlock()
	digest := operations.Fingerprint(params)
	if result, perr := s.checkPriorOperation(id, "routes.audit", digest); perr != nil {
		return nil, perr
	} else if result != nil {
		return result, nil
	}
	entry := map[string]any{"operation_id": id, "method": "routes.audit", "digest": digest, "status": "pending"}
	jobID, serr := s.jobsQueue.SubmitPrepared("routes", func() error { return s.journal.Append(entry) }, func(ctx context.Context, j *jobs.Job) error {
		result, rerr := s.runRoutesAudit(ctx, id, dryRun, full)
		if rerr != nil {
			return rerr
		}
		j.SetResult(result)
		return nil
	})
	if serr != nil {
		if errors.Is(serr, jobs.ErrBusy) {
			return nil, protocol.NewError(protocol.KindBusy, "очередь заданий переполнена")
		}
		return nil, protocol.InternalError("приём задания")
	}
	result := map[string]any{"operation_id": id, "job_id": jobID, "state": "queued"}
	entry["status"] = "completed"
	entry["result"] = result
	if err := s.journal.Append(entry); err != nil {
		return nil, protocol.NewError(protocol.KindOutcomeUnknown, "итог задания требует сверки")
	}
	return result, nil
}

// runRoutesAudit — тело задания аудита.
func (s *Server) runRoutesAudit(ctx context.Context, id string, dryRun, full bool) (map[string]any, *protocol.Error) {
	domains := routing.DefaultAuditDomains()
	st, err := s.store.Load()
	if err != nil {
		return nil, protocol.InternalError("чтение состояния")
	}
	settings := routing.SettingsFrom(st.Data)
	if strings.HasPrefix(id, "profile-routing-audit-") {
		domains = nil
	}
	seen := map[string]bool{}
	for _, domain := range domains {
		seen[domain] = true
	}
	for _, domain := range settings.Selection.AuditTargets(settings.Reachability.Mode != "off") {
		if !seen[domain] {
			domains = append(domains, domain)
			seen[domain] = true
		}
	}
	verdicts := make([]routing.Verdict, 0, len(domains))
	prober := s.domainProberWithLivePolicy()
	for _, domain := range domains {
		if ctx.Err() != nil || s.stopping() {
			return nil, protocol.InternalError("аудит прерван")
		}
		_, settingsNow, hp, proxyAddr, lerr := s.auditProbeState(ctx)
		if lerr != nil {
			return nil, protocol.InternalError("чтение состояния")
		}
		if a := s.liveReach.Load(); a != nil && a.match(domain, "", 0) == "adaptive" {
			continue
		}
		if _, explicit := settingsNow.UserRoutes[domain]; explicit {
			continue
		}
		directAllowed, proxyAllowed := hp.permissionsMainOnly(domain)
		if !directAllowed && (proxyAddr == "" || !proxyAllowed) {
			continue
		}
		v := routing.Verdict{Domain: domain}
		directOK := false
		directDetail := ""
		if directAllowed {
			// Refresh authorization immediately before the direct probe; a
			// previous probe may have blocked while settings changed.
			_, settingsDirect, hpDirect, _, lerr := s.auditProbeState(ctx)
			if lerr != nil {
				return nil, protocol.InternalError("чтение состояния")
			}
			if ctx.Err() != nil || s.stopping() {
				return nil, protocol.InternalError("аудит прерван")
			}
			if a := s.liveReach.Load(); a == nil || a.match(domain, "", 0) != "adaptive" {
				if _, explicit := settingsDirect.UserRoutes[domain]; !explicit {
					if allowed, _ := hpDirect.permissionsMainOnly(domain); allowed {
						directOK, directDetail = prober.Check(ctx, domain, "", false, auditProbeTimeout)
						v.DirectOK, v.DirectChecked = directOK, true
					}
				}
			}
		}
		if ctx.Err() != nil || s.stopping() {
			return nil, protocol.InternalError("аудит прерван")
		}
		// Refresh authorization again before the proxy probe (including
		// when the direct probe above was allowed or skipped).
		_, settingsProxy, hpProxy, proxyAddrNow, lerr := s.auditProbeState(ctx)
		if lerr != nil {
			return nil, protocol.InternalError("чтение состояния")
		}
		proxyAllowedNow := false
		if a := s.liveReach.Load(); a == nil || a.match(domain, "", 0) != "adaptive" {
			if _, explicit := settingsProxy.UserRoutes[domain]; !explicit {
				_, proxyAllowedNow = hpProxy.permissionsMainOnly(domain)
			}
		}
		if proxyAddrNow != "" && proxyAllowedNow {
			proxyOK, _ := prober.Check(ctx, domain, proxyAddrNow, true, auditProbeTimeout)
			v.ProxyOK, v.ProxyChecked = proxyOK, true
		}
		if !v.DirectChecked && !v.ProxyChecked {
			continue
		}
		verdicts = append(verdicts, v)
		s.bus.Publish("routes.audit.progress", map[string]any{
			"domain": domain, "direct_ok": directOK, "direct_detail": directDetail,
		})
	}
	layers := s.loadLayers()
	// Пользовательские маршруты (xray_routes) — часть user-слоя для аудита;
	// слияние временное, в хранилище сохраняется исходный user-слой.
	userLayer := layers.User
	if len(settings.UserRoutes) > 0 {
		user := map[string]routing.Path{}
		for domain, path := range layers.User {
			user[domain] = path
		}
		for domain, route := range settings.UserRoutes {
			switch route {
			case "direct":
				user[domain] = routing.PathDirect
			case "proxy":
				user[domain] = routing.PathProxy
			}
		}
		layers.User = user
	}
	before := layers.Effective()
	applied := routing.AuditApply(layers, verdicts, settings.Mode, s.nowFunc().UnixMilli(), full)
	applied.User = layers.User // diff по слитому user-слою
	after := applied.Effective()
	applied.User = userLayer // в хранилище — исходный user-слой
	changed := []string{}
	for domain, path := range after {
		if before[domain] != path {
			changed = append(changed, domain)
		}
	}
	for domain := range before {
		if _, exists := after[domain]; !exists {
			changed = append(changed, domain)
		}
	}
	sort.Strings(changed)
	if ctx.Err() != nil || s.stopping() {
		return nil, protocol.InternalError("аудит прерван")
	}
	current, err := s.store.Load()
	if err != nil || current.Revision != st.Revision {
		return nil, protocol.NewError(protocol.KindStaleRevision, "состояние изменилось во время аудита")
	}
	if dryRun {
		return map[string]any{"applied": false, "changed": changed, "verdicts": verdicts}, nil
	}
	if len(changed) == 0 && !full {
		s.setLastAuditMS(s.nowFunc().UnixMilli())
		return map[string]any{"applied": false, "changed": changed, "verdicts": verdicts}, nil
	}
	layers.User = userLayer
	snapshots := routing.PushSnapshot(s.loadSnapshots(), routing.Snapshot{
		AtMS: s.nowFunc().UnixMilli(), Layers: layers, Reason: "routes.audit",
	}, 3)
	s.saveSnapshots(snapshots)
	s.saveLayers(applied)
	s.setLastAuditMS(s.nowFunc().UnixMilli())
	rev := st.Revision
	if _, perr := s.restartSession(map[string]any{
		"operation_id":        id + "-restart",
		"expected_config_rev": json.Number(strconv.Itoa(rev)),
	}); perr != nil {
		return map[string]any{"applied": false, "changed": changed, "verdicts": verdicts, "reason": perr.Message}, nil
	}
	s.bus.Publish("routing.changed", map[string]any{"reason": "routes.audit", "changed": changed})
	return map[string]any{"applied": len(changed) > 0, "changed": changed, "verdicts": verdicts}, nil
}

// handleRoutesRollback — откат слоёв к последнему снимку + reconfigure.
func (s *Server) handleRoutesRollback(params map[string]any) (map[string]any, *protocol.Error) {
	id, _ := params["operation_id"].(string)
	if id == "" {
		return nil, protocol.InvalidParams("нужен operation_id")
	}
	layers, rest, ok := routing.RollbackLast(s.loadSnapshots())
	if !ok {
		return nil, protocol.InvalidRequest("нет снимков для отката")
	}
	s.saveLayers(layers)
	s.saveSnapshots(rest)
	st, err := s.store.Load()
	if err != nil {
		return nil, protocol.InternalError("чтение состояния")
	}
	if _, perr := s.restartSession(map[string]any{
		"operation_id":        id + "-rollback",
		"expected_config_rev": json.Number(strconv.Itoa(st.Revision)),
	}); perr != nil {
		return nil, perr
	}
	return map[string]any{"rolled_back": true, "snapshots_left": len(rest)}, nil
}

// restartSession — reconfigure сеанса: шов тестов (routingRestartFn),
// по умолчанию connection.restart.
func (s *Server) restartSession(params map[string]any) (map[string]any, *protocol.Error) {
	if s.routingRestartFn != nil {
		return s.routingRestartFn(params)
	}
	return s.handleConnectionRestart(params)
}

// handleRoutesApply — принудительный reconfigure по текущим слоям.
func (s *Server) handleRoutesApply(params map[string]any) (map[string]any, *protocol.Error) {
	if id, _ := params["operation_id"].(string); id == "" {
		return nil, protocol.InvalidParams("нужен operation_id")
	}
	if _, ok := intParam(params, "expected_config_rev"); !ok {
		return nil, protocol.InvalidParams("нужен expected_config_rev")
	}
	return s.restartSession(params)
}

// Слои/снимки/время аудита — routing-хранилище.

func (s *Server) loadLayers() routing.Layers {
	saved, err := s.routingStore().Load()
	if err != nil {
		return routing.Layers{}
	}
	raw, ok := saved.Data["layers"].(string)
	if !ok || raw == "" {
		return routing.Layers{}
	}
	var l routing.Layers
	if json.Unmarshal([]byte(raw), &l) != nil {
		return routing.Layers{}
	}
	return l
}

func (s *Server) saveLayers(l routing.Layers) {
	raw, err := json.Marshal(l)
	if err != nil {
		return
	}
	_, _ = s.routingStore().Save(func(st *storage.State) { st.Data["layers"] = string(raw) })
}

func (s *Server) loadSnapshots() []routing.Snapshot {
	saved, err := s.routingStore().Load()
	if err != nil {
		return nil
	}
	raw, ok := saved.Data["snapshots"].(string)
	if !ok || raw == "" {
		return nil
	}
	var list []routing.Snapshot
	if json.Unmarshal([]byte(raw), &list) != nil {
		return nil
	}
	return list
}

func (s *Server) saveSnapshots(list []routing.Snapshot) {
	raw, err := json.Marshal(list)
	if err != nil {
		return
	}
	db := s.routingStore()
	if len(list) == 0 {
		_, _ = db.Save(func(st *storage.State) { delete(st.Data, "snapshots") })
		return
	}
	_, _ = db.Save(func(st *storage.State) { st.Data["snapshots"] = string(raw) })
}

func (s *Server) lastAuditMS() int64 {
	saved, err := s.routingStore().Load()
	if err != nil {
		return 0
	}
	raw, ok := saved.Data["last_audit_ms"].(string)
	if !ok {
		return 0
	}
	n, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return 0
	}
	return n
}

func (s *Server) setLastAuditMS(ms int64) {
	_, _ = s.routingStore().Save(func(st *storage.State) {
		st.Data["last_audit_ms"] = strconv.FormatInt(ms, 10)
	})
}
