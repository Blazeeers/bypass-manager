package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/Blazeeers/bypass-manager/internal/component"
	"github.com/Blazeeers/bypass-manager/internal/domain/config"
	"github.com/Blazeeers/bypass-manager/internal/domain/routes"
)

// engineConfig — конфигурация Xray для внешнего исполнителя (P0.3.2):
// routing != nil — полная сборка BuildConfig(Input) (маршрутизация ядра);
// routing == nil — старое поведение (компиляция узла, совместимость с
// тестами и откат). Порт и сервер заполняются здесь: узел даёт outbound,
// alias — имя сервера в конфиге.
func engineConfig(node component.Node, alias string, port int, routing *config.Input) (any, error) {
	return engineConfigFromDir("", node, alias, port, routing)
}

func effectiveFinalBlock(in *config.Input, directOnly bool) bool {
	if in == nil {
		return false
	}
	if !in.UnknownPolicyEligible {
		return in.FinalBlock
	}
	if !in.UnknownPolicyVPN {
		return true
	}
	return directOnly
}

// prepareEngineRoutingInput applies the actually selected outbound transport to
// compiled profile restrictions and full-tunnel unknown-policy exhaustion.
func prepareEngineRoutingInput(dir, alias string, node component.Node, port int, routing *config.Input) *config.Input {
	if routing == nil {
		return nil
	}
	directOnly := nodeOutboundDirectOnly(node)
	finalBlock := effectiveFinalBlock(routing, directOnly)
	profileRoutes := append([]config.ProfileRoute(nil), routing.ProfileRoutes...)
	routesChanged := false
	transformedRaw := map[string]bool{}
	for i := range profileRoutes {
		r := &profileRoutes[i]
		proxyTransform := r.Path == "proxy" && (r.RequiresVPN || r.FallbackDirect)
		policyVPNFallback := r.Path == "direct" && r.PolicyVPNFallback
		if !proxyTransform && !policyVPNFallback {
			continue
		}
		selectedDirect := directOnly
		if r.Server != "" && r.Server != alias {
			other, err := component.Load(dir, r.Server)
			if err != nil || other.Engine != node.Engine {
				// Preserve the compiler's existing missing/incompatible server
				// error path; only known transports are rewritten here.
				continue
			}
			selectedDirect = nodeOutboundDirectOnly(other)
		}
		if policyVPNFallback {
			if selectedDirect {
				// Keep the eligibility bit for native-intersection handling, but
				// disable it when the selected outbound cannot provide a real VPN.
				r.PolicyVPNFallback = false
				routesChanged = true
			}
			continue
		}
		if !selectedDirect {
			continue
		}
		switch {
		case r.RequiresVPN:
			if r.Raw && r.Target != "" {
				transformedRaw[strings.ToLower(strings.TrimSuffix(strings.TrimSpace(r.Target), "."))] = true
			}
			r.Path = "block"
			r.Server = ""
			routesChanged = true
		case r.FallbackDirect:
			if r.Raw && r.Target != "" {
				transformedRaw[strings.ToLower(strings.TrimSuffix(strings.TrimSpace(r.Target), "."))] = true
			}
			r.Path = "direct"
			r.Server = ""
			routesChanged = true
		}
	}
	if finalBlock == routing.FinalBlock && !routesChanged {
		return routing
	}
	copyIn := *routing
	copyIn.FinalBlock = finalBlock
	if routesChanged {
		copyIn.ProfileRoutes = profileRoutes
	}
	if len(transformedRaw) > 0 && len(routing.UserRoutes) > 0 {
		userRoutes := make(map[string]any, len(routing.UserRoutes))
		for key, value := range routing.UserRoutes {
			if transformedRaw[normalizedRawRouteTarget(key)] && rawUserRouteIsProxy(value) {
				continue
			}
			userRoutes[key] = value
		}
		copyIn.UserRoutes = userRoutes
	}
	return &copyIn
}

func normalizedRawRouteTarget(raw string) string {
	return strings.ToLower(strings.TrimPrefix(strings.TrimSuffix(strings.TrimSpace(raw), "."), "www."))
}

func rawUserRouteIsProxy(value any) bool {
	switch v := value.(type) {
	case string:
		return strings.EqualFold(strings.TrimSpace(v), "proxy")
	case map[string]any:
		route, _ := v["route"].(string)
		return strings.EqualFold(strings.TrimSpace(route), "proxy")
	default:
		return false
	}
}

func engineConfigFromDir(dir string, node component.Node, alias string, port int, routing *config.Input) (any, error) {
	routing = prepareEngineRoutingInput(dir, alias, node, port, routing)
	if node.TUN && routing != nil && (len(routing.ProfileRoutes) > 0 || routing.FinalBlock) {
		return nil, fmt.Errorf("host-route TUN cannot apply a routing profile")
	}
	if routing != nil && !node.TUN && node.Engine == "sing-box" {
		return singConfig(dir, node, alias, port, routing)
	}
	if routing == nil || node.Engine != "xray" || node.TUN {
		return node.Compile(port)
	}
	var out map[string]any
	if err := json.Unmarshal(node.Outbound, &out); err != nil {
		return nil, err
	}
	out["tag"] = "proxy"
	in := *routing
	if len(in.ProfileRoutes) > 0 && !in.ProfilePreserveOrder && (in.ProfileOrdered || config.ProfileNeedsOrder(in.ProfileRoutes)) {
		in.ProfileRoutes = append([]config.ProfileRoute(nil), in.ProfileRoutes...)
		config.OrderProfile(in.ProfileRoutes)
	}
	in.Port = port
	srv := config.Server{Name: alias, Link: "node:" + alias, Outbound: out}
	in.Server, in.Servers, in.CurrentServer = srv, []config.Server{srv}, &srv
	seen := map[string]bool{alias: true}
	entries := routes.NormaliseRoutes(in.UserRoutes)
	for _, r := range in.ProfileRoutes {
		if r.Server != "" {
			entries = append(entries, routes.RouteEntry{Server: r.Server, Domain: r.Target})
		}
	}
	for _, rule := range entries {
		name := rule.Server
		if name == "" || seen[name] {
			continue
		}
		other, err := component.Load(dir, name)
		if err != nil || other.Engine != "xray" {
			return nil, fmt.Errorf("недоступен узел Xray для %s", rule.Domain)
		}
		var outbound map[string]any
		if err := json.Unmarshal(other.Outbound, &outbound); err != nil || len(outbound) == 0 {
			return nil, fmt.Errorf("некорректный outbound для %s", rule.Domain)
		}
		in.Servers = append(in.Servers, config.Server{Name: name, Link: "node:" + name, Outbound: outbound})
		seen[name] = true
	}
	built, err := config.BuildConfig(in)
	if err != nil {
		return nil, err
	}
	if auditRules := xrayAuditProbeRules(routing, nodeOutboundDirectOnly(node)); len(auditRules) > 0 {
		routingSection := built.Config["routing"].(map[string]any)
		rules := routingSection["rules"].([]map[string]any)
		if len(rules) > 0 {
			combined := make([]map[string]any, 0, len(rules)+len(auditRules))
			combined = append(combined, rules[0])
			combined = append(combined, auditRules...)
			combined = append(combined, rules[1:]...)
			routingSection["rules"] = combined
		}
	}
	return built.Config, nil
}

func nativeRouteName(v any) string {
	switch t := v.(type) {
	case string:
		return t
	case routes.Route:
		return string(t)
	default:
		return ""
	}
}

// Runtime distributions may contain only the executable. Retain explicit
// domains, and never turn an empty geodata match into a catch-all rule.
func xrayConfigModeAll(cfg map[string]any) bool {
	outbounds, _ := cfg["outbounds"].([]map[string]any)
	if len(outbounds) == 0 {
		return false
	}
	tag, _ := outbounds[0]["tag"].(string)
	return tag == "proxy"
}

func prepareXrayRuntime(cfg map[string]any, dir string, node component.Node, port int, routingInput ...*config.Input) error {
	available := map[string]bool{}
	for _, name := range []string{"geoip", "geosite"} {
		info, err := os.Stat(filepath.Join(dir, name+".dat"))
		available[name] = err == nil && info.Mode().IsRegular()
	}
	filter := func(row map[string]any, key string) bool {
		values, ok := row[key].([]string)
		if !ok {
			return true
		}
		kept := make([]string, 0, len(values))
		for _, value := range values {
			prefix, _, _ := strings.Cut(value, ":")
			if present, known := available[prefix]; known && !present {
				continue
			}
			kept = append(kept, value)
		}
		if len(kept) == 0 {
			delete(row, key)
			return false
		}
		row[key] = kept
		return true
	}
	for _, server := range cfg["dns"].(map[string]any)["servers"].([]map[string]any) {
		filter(server, "domains")
	}
	routing := cfg["routing"].(map[string]any)
	rules := routing["rules"].([]map[string]any)
	generated := make([]map[string]any, 0, len(rules)-1)
	for _, rule := range rules[1:] {
		if filter(rule, "domain") && filter(rule, "ip") {
			generated = append(generated, rule)
		}
	}
	// Intersect native node restrictions with generated profile/catalog
	// restrictions while preserving native rule priority and generated order.
	var nativeRules []map[string]any
	if node.Policy != nil {
		native, err := node.Compile(port)
		if err != nil {
			return err
		}
		nativeRules = native.(map[string]any)["routing"].(map[string]any)["rules"].([]map[string]any)
	}
	constrainNativeDirect := false
	if len(routingInput) > 0 && routingInput[0] != nil {
		constrainNativeDirect = routingInput[0].UnknownPolicyEligible
	} else {
		constrainNativeDirect = xrayConfigModeAll(cfg)
	}
	if constrainNativeDirect {
		nativeRules = filterNativeDirectRules(nativeRules, "xray")
	}
	var intersectionOptions []nativeIntersectionOptions
	if len(routingInput) > 0 && routingInput[0] != nil {
		if matchers := profileFallbackMatcherKeys(dir, node, routingInput[0], "xray"); len(matchers) > 0 {
			intersectionOptions = append(intersectionOptions, nativeIntersectionOptions{fallbackMatchers: matchers})
		}
	}
	generated = applyNativeIntersections(generated, nativeRules, "xray", intersectionOptions...)
	probeRules, err := xrayProbeRules(node)
	if err != nil {
		return err
	}
	generatedBefore := generated
	var generatedOpaque []map[string]any
	if len(nativeRules) > 0 {
		generatedBefore = make([]map[string]any, 0, len(generated))
		for _, rule := range generated {
			if ruleMatcherOf(rule, "xray").opaque {
				generatedOpaque = append(generatedOpaque, rule)
				continue
			}
			generatedBefore = append(generatedBefore, rule)
		}
	}
	endpoints, eerr := nodeProbeEndpoints(node)
	if eerr != nil {
		return eerr
	}
	forcedForbidden := make([]bool, len(endpoints))
	for i, ep := range endpoints {
		if len(routingInput) > 0 && routingInput[0] != nil {
			forcedForbidden[i] = explicitReadinessBlocked(routingInput[0], ep.host)
		}
		if !forcedForbidden[i] && nativeBlockedReadiness(nativeRules, "xray", ep) {
			forcedForbidden[i] = true
		}
	}
	if nodeOutboundDirectOnly(node) {
		scan := make([]map[string]any, 0, len(generatedBefore)+len(nativeRules)+len(generatedOpaque))
		scan = append(scan, generatedBefore...)
		scan = append(scan, nativeRules...)
		scan = append(scan, generatedOpaque...)
		probeRules = filterReadinessProbeRules(probeRules, endpoints, scan, "xray", true, forcedForbidden)
	} else {
		probeRules = filterReadinessProbeRules(probeRules, endpoints, nil, "xray", false, forcedForbidden)
	}
	result := make([]map[string]any, 0, 1+len(probeRules)+len(generatedBefore)+len(nativeRules)+len(generatedOpaque))
	result = append(result, rules[0])
	// Readiness exceptions are scoped to configured probe hosts/ports so a
	// local source-address shortcut cannot override client blocks/exhaustion.
	result = append(result, probeRules...)
	result = append(result, generatedBefore...)
	// Native restrictions stay ahead of opaque geodata defaults whose matcher
	// cannot be statically intersected with a specific native rule.
	result = append(result, nativeRules...)
	result = append(result, generatedOpaque...)
	routing["rules"] = result
	return nil
}
