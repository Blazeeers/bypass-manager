package main

import (
	"strconv"
	"strings"
)

// Linux policy routing left behind by the sing-box TUN bridge. sing-tun
// installs its auto_route rules at priorities [9000, 9010] (the default
// iproute2_rule_index + 10) and uses table 2022 (iproute2_table_index).
// On SIGTERM sing-box removes them itself; on SIGKILL the rules stay in the
// kernel, so the bridge release removes the ones that appeared after startup.
const (
	bridgeRuleTable       = "2022"
	singBoxRuleIndexStart = 9000
	singBoxRuleIndexEnd   = 9010
)

type ipRule struct {
	Family   string // "-4" or "-6"
	Priority int
	Spec     string // selector tokens as printed by `ip rule show` (without pref)
	Table    string // value after lookup/table, empty for goto/nop rules
}

func (r ipRule) key() string {
	return r.Family + "|" + strconv.Itoa(r.Priority) + "|" + r.Spec
}

// parseIPRules parses `ip -4|-6 rule show` output. Lines without a numeric
// priority are ignored.
func parseIPRules(family, output string) []ipRule {
	var rules []ipRule
	for _, raw := range strings.Split(output, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		prefText, rest, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		pref, err := strconv.Atoi(strings.TrimSpace(prefText))
		if err != nil {
			continue
		}
		fields := strings.Fields(rest)
		if len(fields) == 0 {
			continue
		}
		table := ""
		for i := 0; i+1 < len(fields); i++ {
			if fields[i] == "lookup" || fields[i] == "table" {
				table = fields[i+1]
				break
			}
		}
		rules = append(rules, ipRule{Family: family, Priority: pref, Spec: strings.Join(fields, " "), Table: table})
	}
	return rules
}

// bridgeOwnedRule reports whether a rule belongs to the sing-box auto_route
// rule block used by the bridge.
func bridgeOwnedRule(r ipRule) bool {
	if r.Table == bridgeRuleTable {
		return true
	}
	return r.Priority >= singBoxRuleIndexStart && r.Priority <= singBoxRuleIndexEnd
}

// addedBridgeRules returns rules present in after but not in before (multiset
// difference) that belong to the bridge's auto_route block.
func addedBridgeRules(before, after []ipRule) []ipRule {
	seen := make(map[string]int, len(before))
	for _, rule := range before {
		seen[rule.key()]++
	}
	var added []ipRule
	for _, rule := range after {
		key := rule.key()
		if seen[key] > 0 {
			seen[key]--
			continue
		}
		if bridgeOwnedRule(rule) {
			added = append(added, rule)
		}
	}
	return added
}

// hasRuleAtPriority reports whether the pre-start snapshot already contained
// a rule with this family and priority.
func hasRuleAtPriority(rules []ipRule, family string, priority int) bool {
	for _, rule := range rules {
		if rule.Family == family && rule.Priority == priority {
			return true
		}
	}
	return false
}

func bridgeRuleDeleteArgs(rule ipRule) []string {
	args := []string{rule.Family, "rule", "del", "pref", strconv.Itoa(rule.Priority)}
	return append(args, strings.Fields(rule.Spec)...)
}

func formatIPRules(rules []ipRule) string {
	parts := make([]string, 0, len(rules))
	for _, rule := range rules {
		parts = append(parts, rule.Family+" "+strconv.Itoa(rule.Priority)+": "+rule.Spec)
	}
	return strings.Join(parts, "; ")
}
