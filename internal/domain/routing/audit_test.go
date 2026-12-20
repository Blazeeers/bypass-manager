package routing

import "testing"

func TestDecideRoute(t *testing.T) {
	tests := []struct {
		name string
		v    Verdict
		want RouteKind
	}{
		{"direct ok", Verdict{DirectOK: true}, RouteDirect},
		{"direct ok + proxy ok", Verdict{DirectOK: true, ProxyOK: true, ProxyChecked: true}, RouteDirect},
		{"proxy unchecked", Verdict{ProxyChecked: false}, RouteUnknown},
		{"proxy ok", Verdict{ProxyChecked: true, ProxyOK: true}, RouteProxy},
		{"proxy broken", Verdict{ProxyChecked: true, ProxyOK: false}, RouteBroken},
		{"nothing checked", Verdict{}, RouteUnknown},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := DecideRoute(tt.v); got != tt.want {
				t.Errorf("DecideRoute(%+v) = %q, хотим %q", tt.v, got, tt.want)
			}
		})
	}
}

func TestAuditApply(t *testing.T) {
	verdicts := []Verdict{
		{Domain: "direct.com", DirectOK: true, DirectChecked: true},
		{Domain: "proxy.com", ProxyChecked: true, ProxyOK: true},
		{Domain: "unknown.com"},
		{Domain: "broken.com", ProxyChecked: true, ProxyOK: false},
	}
	l := Layers{
		User: map[string]Path{"user.com": PathProxy, "direct.com": PathDirect},
		Audit: []Override{
			{Domain: "unknown.com", Path: PathProxy, Source: SourceAudit, AtMS: 1},
			{Domain: "broken.com", Path: PathProxy, Source: SourceAudit, AtMS: 1},
		},
		Escalation: []Override{{Domain: "esc.com", Path: PathDirect, Source: SourceEscalation}},
	}
	got := AuditApply(l, verdicts, "blocked", 100, false)
	eff := got.Effective()
	if eff["direct.com"] != PathDirect {
		t.Errorf("user-домен перезаписан аудитом: %v", eff["direct.com"])
	}
	if eff["proxy.com"] != PathProxy {
		t.Errorf("proxy-домен: %v", eff["proxy.com"])
	}
	if eff["unknown.com"] != PathProxy {
		t.Errorf("unknown затёр прежнюю запись: %v", eff["unknown.com"])
	}
	if eff["broken.com"] != PathProxy {
		t.Errorf("broken затёр прежнюю запись: %v", eff["broken.com"])
	}
	if eff["esc.com"] != PathDirect {
		t.Errorf("escalation-запись тронута: %v", eff["esc.com"])
	}
	// mode=all: direct не пишется.
	all := AuditApply(Layers{}, []Verdict{{Domain: "direct.com", DirectOK: true, DirectChecked: true}}, "all", 100, false)
	if len(all.Audit) != 0 {
		t.Errorf("mode=all: audit не пуст: %v", all.Audit)
	}
	// full=true: выпавшие домены удаляются.
	full := AuditApply(Layers{Audit: []Override{
		{Domain: "gone.com", Path: PathProxy, Source: SourceAudit},
		{Domain: "direct.com", Path: PathDirect, Source: SourceAudit},
	}}, []Verdict{{Domain: "direct.com", DirectOK: true, DirectChecked: true}}, "blocked", 100, true)
	if len(full.Audit) != 1 || full.Audit[0].Domain != "direct.com" {
		t.Errorf("full-аудит: %v", full.Audit)
	}
	// full=false: выпавшие сохраняются.
	keep := AuditApply(Layers{Audit: []Override{
		{Domain: "gone.com", Path: PathProxy, Source: SourceAudit},
	}}, []Verdict{{Domain: "other.com", ProxyChecked: true, ProxyOK: true}}, "blocked", 100, false)
	if len(keep.Audit) != 2 {
		t.Errorf("partial-аудит: %v", keep.Audit)
	}
}
