package nodeimport

import (
	"strings"
	"testing"
)

const (
	uuidA = "11111111-1111-1111-1111-111111111111"
	uuidB = "22222222-2222-2222-2222-222222222222"
)

func vless(uuid, fragment string) string {
	return "vless://" + uuid + "@example.com:443?security=tls&sni=example.com&type=ws&path=%2F#" + fragment
}

func toBase(res Result, probe string) Base {
	return Base{Rev: res.Rev, Nodes: res.Nodes, Catalog: res.Catalog, Probe: probe}
}

func TestCollisionDifferentIDs(t *testing.T) {
	raw := vless(uuidA, "A") + "\n" + vless(uuidB, "B")
	res, err := Build(raw, Base{})
	if err != nil {
		t.Fatal(err)
	}
	if res.Added != 2 || res.Unchanged != 0 || res.Conflict != 0 || res.Invalid != 0 {
		t.Fatalf("counters: %+v", res)
	}
	if len(res.Nodes) != 2 || len(res.Catalog) != 2 {
		t.Fatalf("nodes=%d catalog=%d", len(res.Nodes), len(res.Catalog))
	}
	ids := map[string]bool{}
	for id := range res.Nodes {
		ids[id] = true
	}
	if len(ids) != 2 {
		t.Fatalf("IDs collide: %v", ids)
	}
	for _, entry := range res.Entries {
		if entry.Action != ActionAdd {
			t.Fatalf("action %q", entry.Action)
		}
		if !ids[entry.ID] {
			t.Fatalf("entry ID %q not in nodes", entry.ID)
		}
	}
	for _, c := range res.Catalog {
		if !ids[c.ID] || c.Endpoint != "external:"+c.ID {
			t.Fatalf("catalog entry %+v", c)
		}
	}
}

func TestExactRepeatUnchanged(t *testing.T) {
	raw := vless(uuidA, "A") + "\n" + vless(uuidB, "B")
	first, err := Build(raw, Base{})
	if err != nil {
		t.Fatal(err)
	}
	second, err := Build(raw, toBase(first, ""))
	if err != nil {
		t.Fatal(err)
	}
	if second.Added != 0 || second.Unchanged != 2 || second.Conflict != 0 {
		t.Fatalf("counters: %+v", second)
	}
	for _, entry := range second.Entries {
		if entry.Action != ActionUnchanged {
			t.Fatalf("action %q", entry.Action)
		}
	}
	if len(second.Nodes) != len(first.Nodes) || len(second.Catalog) != len(first.Catalog) {
		t.Fatal("set grew on repeat")
	}
	for id, node := range first.Nodes {
		got, ok := second.Nodes[id]
		if !ok || string(got.Outbound) != string(node.Outbound) {
			t.Fatalf("node %q changed on repeat", id)
		}
	}
}

func TestAddToExistingBase(t *testing.T) {
	other := "trojan://password@example.org:8443#Second"
	baseRes, err := Build(vless(uuidA, "A"), Base{})
	if err != nil {
		t.Fatal(err)
	}
	base := toBase(baseRes, "")
	res, err := Build(other, base)
	if err != nil {
		t.Fatal(err)
	}
	if res.Added != 1 || res.Unchanged != 0 {
		t.Fatalf("counters: %+v", res)
	}
	if len(res.Nodes) != 2 || len(res.Catalog) != 2 {
		t.Fatalf("nodes=%d catalog=%d", len(res.Nodes), len(res.Catalog))
	}
	for id, node := range baseRes.Nodes {
		got, ok := res.Nodes[id]
		if !ok || string(got.Outbound) != string(node.Outbound) || got.Engine != node.Engine || got.Probe != node.Probe {
			t.Fatalf("base node %q not preserved", id)
		}
	}
	for _, c := range baseRes.Catalog {
		found := false
		for _, got := range res.Catalog {
			if got == c {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("base catalog entry %+v lost", c)
		}
	}
}

func TestInvalidLineNotFatal(t *testing.T) {
	const uuid = "33333333-4444-5555-6666-777777777777"
	raw := "мусорная строка\n" + vless(uuid, "Valid")
	res, err := Build(raw, Base{})
	if err != nil {
		t.Fatal(err)
	}
	if res.Invalid != 1 || res.Added != 1 {
		t.Fatalf("counters: %+v", res)
	}
	joined := strings.Join(res.Warnings, "\n")
	if strings.Contains(joined, uuid) || strings.Contains(joined, "мусорная строка") {
		t.Fatalf("warning leaks input: %q", joined)
	}
	if len(res.Nodes) != 1 {
		t.Fatalf("valid link not added: %+v", res.Nodes)
	}
}

func TestEmptyInputError(t *testing.T) {
	for _, raw := range []string{"", "   ", "\n\t\n"} {
		if _, err := Build(raw, Base{}); err == nil {
			t.Fatalf("empty input accepted: %q", raw)
		}
	}
}

func TestProbeFromBase(t *testing.T) {
	const probe = "https://probe.example.net/check"
	res, err := Build(vless(uuidA, "A"), Base{Probe: probe})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Nodes) != 1 {
		t.Fatal("node not added")
	}
	for _, node := range res.Nodes {
		if node.Probe != probe {
			t.Fatalf("probe %q", node.Probe)
		}
	}
}

// Пустой probe набора не проходит component.Load: импорт в пустой набор
// обязан подставлять дефолтную контрольную цель.
func TestProbeDefaultForEmptyBase(t *testing.T) {
	res, err := Build(vless(uuidA, "A"), Base{})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Nodes) != 1 {
		t.Fatal("node not added")
	}
	for _, node := range res.Nodes {
		if node.Probe != DefaultProbe {
			t.Fatalf("probe %q, want %q", node.Probe, DefaultProbe)
		}
	}
}
