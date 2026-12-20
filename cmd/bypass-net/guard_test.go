package main

import (
	"errors"
	"github.com/Blazeeers/bypass-manager/internal/guardipc"
	"strings"
	"testing"
)

const example = `{"nftables":[{"metainfo":{"json_schema_version":1}},
{"table":{"family":"ip","name":"bm_guard_v1","handle":23}},
{"chain":{"family":"ip","table":"bm_guard_v1","name":"outbound","type":"filter","hook":"output","prio":-150,"policy":"accept","handle":1}},
{"rule":{"family":"ip","table":"bm_guard_v1","chain":"outbound","handle":2,"comment":"bypass-manager-guard-v1","expr":[{"match":{"op":"==","left":{"payload":{"protocol":"ip","field":"daddr"}},"right":"192.0.2.1"}},{"match":{"op":"!=","left":{"meta":{"key":"oifname"}},"right":"bypass-tun-bm"}},{"drop":null}]}}]}`

func TestGuard(t *testing.T) {
	var calls []string
	g := guard{host: "192.0.2.1", nft: func(input string, args ...string) ([]byte, error) {
		if args[len(args)-1] == "tables" {
			return []byte(`{"nftables":[]}`), nil
		}
		calls = append(calls, strings.Join(args, " ")+input)
		return []byte(example), nil
	}}
	if err := g.arm(); err != nil {
		t.Fatal(err)
	}
	if len(calls) != 2 || !strings.Contains(calls[0], `ip daddr 192.0.2.1 oifname != "bypass-tun-bm" drop`) || !strings.Contains(calls[0], "create table") {
		t.Fatal(calls)
	}
	if g.release(22) == nil || len(calls) != 3 {
		t.Fatal("stale handle")
	}
	if err := g.release(23); err != nil || calls[len(calls)-1] != "delete table ip handle 23" {
		t.Fatal(calls, err)
	}
}
func TestGuardRefusesForeignRules(t *testing.T) {
	for _, pair := range [][2]string{{"192.0.2.1", "192.0.2.2"}, {"drop", "accept"}, {"!=", "=="}, {"outbound", "other"}, {"bypass-tun-bm", "eth0"}, {"-150", "100"}, {"bypass-manager-guard-v1", "foreign"}, {"metainfo", "set"}} {
		raw := strings.Replace(example, pair[0], pair[1], 1)
		g := guard{host: "192.0.2.1", nft: func(input string, args ...string) ([]byte, error) {
			if args[0] != "-j" {
				t.Fatal("unexpected mutation")
			}
			return []byte(raw), nil
		}}
		if !errors.Is(g.release(23), conflict) {
			t.Fatal(pair)
		}
	}
}
func TestGuardScope(t *testing.T) {
	for _, host := range []string{"0.0.0.0/0", "127.0.0.1", "192.168.1.1", "::1", "224.0.0.2", "192.0.2.1;flush ruleset", "example.org"} {
		if validHost(host) {
			t.Fatal(host)
		}
	}
	for _, name := range []string{"", "host", "bypass-../test", "../bypass-a"} {
		if validNS.MatchString(name) {
			t.Fatal(name)
		}
	}
	for _, dev := range []string{"eth0", device} {
		err := checkRoute(func(_ string, _ ...string) ([]byte, error) { return []byte(`[{"dev":"` + dev + `"}]`), nil }, "192.0.2.1")
		if (err == nil) != (dev == device) {
			t.Fatal(dev)
		}
	}
}

func TestInterfaceStats(t *testing.T) {
	raw := "lo: 987 0 0 0 0 0 0 0 6 0 0 0 0 0 0 0\n bypass-tun-bm: 101 0 0 0 0 0 0 0 250 0 0 0 0 0 0 0"
	v, err := parseStats(strings.NewReader(raw))
	if err != nil || v.RX != 101 || v.TX != 250 {
		t.Fatal(v, err)
	}
	for _, bad := range []string{"", device + ": 2", strings.Replace(raw, "101", "bad", 1), strings.Replace(raw, device, "other", 1)} {
		if _, err := parseStats(strings.NewReader(bad)); err == nil {
			t.Fatal("unavailable counters reported as zero")
		}
	}
}
func TestServerScope(t *testing.T) {
	calls := 0
	s := service{id: "1234567890abcdef1234567890abcdef", g: guard{host: "192.0.2.1", nft: func(input string, args ...string) ([]byte, error) { calls++; return nil, conflict }}}
	for _, a := range []string{"release", "bridge", "arm", "invalid"} {
		if _, err := s.execute(guardipc.Request{Action: a, Instance: s.id}); err == nil {
			t.Fatal(a)
		}
	}
	s.allow = true
	if _, err := s.execute(guardipc.Request{Action: "arm", Instance: "old"}); err == nil || calls != 0 {
		t.Fatal(err, calls)
	}
	if r := s.read(); r.State != "unknown" || r.CanArm {
		t.Fatal(r)
	}
}

func TestStrictGuardOwnership(t *testing.T) {
	const raw = `{"nftables":[
 {"table":{"family":"inet","name":"bm_guard_v1","handle":42}},
 {"chain":{"family":"inet","table":"bm_guard_v1","name":"outbound","type":"filter","hook":"output","prio":-150,"policy":"drop"}},
 {"rule":{"family":"inet","table":"bm_guard_v1","chain":"outbound","comment":"bm-v2-local","expr":[{"match":{"op":"==","left":{"meta":{"key":"oifname"}},"right":"lo"}},{"accept":null}]}},
 {"rule":{"family":"inet","table":"bm_guard_v1","chain":"outbound","comment":"bm-v2-tunnel","expr":[{"match":{"op":"==","left":{"payload":{"protocol":"ip","field":"daddr"}},"right":"192.0.2.1"}},{"match":{"op":"==","left":{"meta":{"key":"oifname"}},"right":"bypass-tun-bm"}},{"accept":null}]}}]}`
	for _, change := range [][2]string{{"", ""}, {"drop", "accept"}, {"192.0.2.1", "192.0.2.2"}, {"bypass-tun-bm", "eth0"}, {"bm-v2-local", "other"}} {
		g := guard{host: "192.0.2.1", strict: true, nft: func(_ string, args ...string) ([]byte, error) {
			if strings.Join(args, " ") != "-j -a list table inet bm_guard_v1" {
				t.Fatal(args)
			}
			return []byte(strings.Replace(raw, change[0], change[1], 1)), nil
		}}
		if _, err := g.inspect(); (err == nil) != (change[0] == "") {
			t.Fatal(change, err)
		}
	}
}
