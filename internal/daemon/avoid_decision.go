package daemon

// FilterAvoidDecision removes a confirmed unavailable upstream from a policy
// decision and recomputes the effective primary, allowed list and reason.
// Policy-managed decisions report failover/exhaustion instead of stale
// primary reasons; non-policy decisions preserve their existing behavior.
func FilterAvoidDecision(primary string, allowed []string, reason, avoid string, policyOwned bool) (string, []string, string) {
	if avoid == "" {
		return primary, allowed, reason
	}
	filtered := make([]string, 0, len(allowed))
	for _, tag := range allowed {
		if tag != avoid {
			filtered = append(filtered, tag)
		}
	}
	promoted := false
	if primary == avoid {
		primary = ""
		if len(filtered) > 0 {
			primary = filtered[0]
			promoted = true
		}
	}
	if len(filtered) == 0 {
		if policyOwned {
			return "", filtered, "policy_exhausted"
		}
		if reason == "" || reason == "confirmed_goodput" {
			reason = "avoided_upstream_unavailable"
		}
		return "", filtered, reason
	}
	if promoted && policyOwned {
		reason = "policy_failover"
	}
	return primary, filtered, reason
}

// DecisionStrict reports whether a routing decision reason forbids fallback
// allow-once actions.
func DecisionStrict(reason string) bool {
	return reason == "blocked" || reason == "direct_forbidden" || reason == "proxy_forbidden" ||
		reason == "policy_exhausted" || reason == "policy_exhausted_last"
}
