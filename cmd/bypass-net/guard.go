// Command bypass-net controls a single protected IPv4 destination in an
// explicitly selected, disposable Linux network namespace.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/component"
)

const device = "bypass-tun-bm"
const table = "bm_guard_v1"

var conflict = errors.New("guard missing, changed or unverifiable")
var validNS = regexp.MustCompile("^bypass-[a-z0-9][a-z0-9-]{0,40}$")

type command func(input string, args ...string) ([]byte, error)
type guard struct {
	host   string
	nft    command
	strict bool
}

// No shell, PATH lookup, ambient configuration or inherited proxy settings.
func binary(path string) command {
	return func(input string, args ...string) ([]byte, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, path, args...)
		cmd.Env = []string{"LC_ALL=C"}
		cmd.Stdin = bytes.NewBufferString(input)
		b, err := cmd.Output()
		if err != nil {
			return nil, fmt.Errorf("%s refused operation: %w", filepath.Base(path), err)
		}
		return b, nil
	}
}

func namespace(name string) error {
	if !validNS.MatchString(name) {
		return errors.New("expected a dedicated bypass-* namespace")
	}
	self, err := os.Stat("/proc/self/ns/net")
	if err != nil {
		return err
	}
	init, err := os.Stat("/proc/1/ns/net")
	if err != nil || os.SameFile(self, init) {
		return errors.New("refusing the initial network namespace")
	}
	named, err := os.Lstat(filepath.Join("/run/netns", name))
	if err != nil || named.Mode()&os.ModeSymlink != 0 || !os.SameFile(self, named) {
		return errors.New("namespace identity mismatch")
	}
	return nil
}

func validHost(host string) bool {
	ip, err := netip.ParseAddr(host)
	return err == nil && component.ValidTarget(host) && ip.String() == host && !ip.IsPrivate() && ip.As4()[0] < 224
}

func (g guard) family() string {
	if g.strict {
		return "inet"
	}
	return "ip"
}
func (g guard) scope() string {
	if g.strict {
		return "namespace"
	}
	return "ipv4-host"
}
func (g guard) policy() string {
	if g.strict {
		return "drop"
	}
	return "accept"
}
func (g guard) arm() error {
	if !validHost(g.host) {
		return errors.New("invalid public IPv4 target")
	}
	// create, not add: an existing table must never be merged or overwritten.
	script := fmt.Sprintf("create table ip %s\nadd chain ip %s outbound { type filter hook output priority -150; policy accept; }\nadd rule ip %s outbound ip daddr %s oifname != \"%s\" drop comment \"bypass-manager-guard-v1\"\n", table, table, table, g.host, device)
	if !g.absent() {
		return conflict
	}
	if g.strict {
		script = fmt.Sprintf(`create table inet %s
add chain inet %s outbound { type filter hook output priority -150; policy drop; }
add rule inet %s outbound oifname "lo" accept comment "bm-v2-local"
add rule inet %s outbound ip daddr %s oifname "%s" accept comment "bm-v2-tunnel"
`, table, table, table, table, g.host, device)
	}
	if _, err := g.nft(script, "-f", "-"); err != nil {
		return err
	}
	_, err := g.inspect()
	if err != nil {
		return fmt.Errorf("guard may remain installed; inspect before retry: %w", err)
	}
	return nil
}

// Validate every object before claiming ownership. Replacement tables have
// different kernel handles. Never flush a table or delete an interface by name.
func (g guard) inspect() (int64, error) {
	raw, err := g.nft("", "-j", "-a", "list", "table", g.family(), table)
	if err != nil {
		return 0, err
	}
	var document struct {
		Objects []map[string]map[string]any `json:"nftables"`
	}
	if json.Unmarshal(raw, &document) != nil || !validHost(g.host) {
		return 0, conflict
	}
	var handle int64
	rules := 0
	seen := map[string]bool{}
	for _, object := range document.Objects {
		if len(object) != 1 {
			return 0, conflict
		}
		for kind, v := range object {
			if seen[kind] && kind != "rule" {
				return 0, conflict
			}
			seen[kind] = true
			if kind == "metainfo" {
				continue
			}
			if v["family"] != g.family() {
				return 0, conflict
			}
			switch kind {
			case "table":
				h, _ := v["handle"].(float64)
				if v["name"] != table || h < 1 || h > 4294967295 || float64(int64(h)) != h || v["flags"] != nil {
					return 0, conflict
				}
				handle = int64(h)
			case "chain":
				if v["table"] != table || v["name"] != "outbound" || v["type"] != "filter" || v["hook"] != "output" || v["prio"] != float64(-150) || v["policy"] != g.policy() {
					return 0, conflict
				}
			case "rule":
				if v["table"] != table || v["chain"] != "outbound" {
					return 0, conflict
				}
				rules++
				dest := match(map[string]any{"payload": map[string]string{"protocol": "ip", "field": "daddr"}}, "==", g.host)
				iface := map[string]any{"meta": map[string]string{"key": "oifname"}}
				var expected []any
				switch {
				case !g.strict && rules == 1 && v["comment"] == "bypass-manager-guard-v1":
					expected = []any{dest, match(iface, "!=", device), map[string]any{"drop": nil}}
				case g.strict && rules == 1 && v["comment"] == "bm-v2-local":
					expected = []any{match(iface, "==", "lo"), map[string]any{"accept": nil}}
				case g.strict && rules == 2 && v["comment"] == "bm-v2-tunnel":
					expected = []any{dest, match(iface, "==", device), map[string]any{"accept": nil}}
				default:
					return 0, conflict
				}
				a, _ := json.Marshal(expected)
				b, _ := json.Marshal(v["expr"])
				if !bytes.Equal(a, b) {
					return 0, conflict
				}
			default:
				return 0, conflict
			}
		}
	}
	if handle == 0 || !seen["chain"] || !seen["rule"] || g.strict && rules != 2 {
		return 0, conflict
	}
	return handle, nil
}
func match(left any, op, right string) any {
	return map[string]any{"match": map[string]any{"left": left, "op": op, "right": right}}
}
func (g guard) release(expected int64) error {
	h, err := g.inspect()
	if err != nil {
		return err
	}
	if expected != h {
		return conflict
	}
	_, err = g.nft("", "delete", "table", g.family(), "handle", strconv.FormatInt(h, 10))
	return err
}
