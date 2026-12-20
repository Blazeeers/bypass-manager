// Command bypass-appguard is an optional local owner tool. No IPC client can
// supply a program path or grant itself authority over Windows filtering.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

type handles [5]uint64

func (p handles) format(n int) string {
	var ids []string
	for _, id := range p[:n] {
		ids = append(ids, fmt.Sprint(id))
	}
	return strings.Join(ids, "-")
}
func (p handles) complete(n int) bool {
	for _, id := range p[:n] {
		if id == 0 {
			return false
		}
	}
	return true
}

type backend interface {
	begin() error
	read(int) (uint64, error)
	add(int) error
	remove(int) error
	commit() error
	abort()
	close()
}

var unsupported = errors.New("requires Windows amd64 and access to Windows Filtering Platform")
var openGuard = func(string, policy) (backend, error) { return nil, unsupported }

func inspect(b backend, n int) (handles, error) {
	var p handles
	for i := range n {
		v, e := b.read(i)
		if e != nil {
			return handles{}, e
		}
		p[i] = v
	}
	return p, nil
}

// One WFP transaction covers both families. Never silently adopt, replace
// or remove an unrelated filter. An incomplete set is not protected.
func apply(b backend, plan policy, action, confirm string) (handles, error) {
	n := len(plan.rules)
	if n == 0 || n > len(handles{}) {
		return handles{}, errors.New("empty or oversized policy")
	}
	if e := b.begin(); e != nil {
		return handles{}, e
	}
	committed := false
	defer func() {
		if !committed {
			b.abort()
		}
	}()
	before, e := inspect(b, n)
	if e != nil {
		return handles{}, e
	}
	if action == "status" {
		return before, nil
	}
	switch action {
	case "arm":
		if confirm != plan.confirmation || before != (handles{}) {
			return handles{}, errors.New("explicit confirmation and unused filter keys required")
		}
		for i := range before[:n] {
			if e = b.add(i); e != nil {
				return handles{}, e
			}
		}
	case "release":
		if before == (handles{}) || confirm != before.format(n) {
			return handles{}, errors.New("confirm current filter handles")
		}
		for i, id := range before[:n] {
			if id != 0 {
				if e = b.remove(i); e != nil {
					return handles{}, e
				}
			}
		}
	default:
		return handles{}, errors.New("unknown action")
	}
	after, e := inspect(b, n)
	if e != nil {
		return handles{}, e
	}
	if action == "arm" && !after.complete(n) || action == "release" && after != (handles{}) {
		return handles{}, errors.New("filter readback mismatch")
	}
	if e = b.commit(); e != nil {
		return handles{}, e
	}
	committed = true
	return after, nil
}
func run(args []string, out io.Writer) error {
	usage := errors.New("bypass-appguard preview|status|arm|release -app <absolute .exe> [-confirm local-proxy-only|<handles>]")
	if len(args) == 0 {
		return usage
	}
	f := flag.NewFlagSet("appguard", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	app := f.String("app", "", "")
	system := f.String("system-endpoint", "", "IPv4:port of the only TCP connector")
	confirm := f.String("confirm", "", "")
	if f.Parse(args[1:]) != nil || f.NArg() != 0 || *app == "" || !strings.EqualFold(filepath.Ext(*app), ".exe") {
		return usage
	}
	switch args[0] {
	case "preview", "status", "release", "arm":
	default:
		return usage
	}
	plan := appPolicy()
	if *system != "" {
		var err error
		plan, err = systemPolicy(*system)
		if err != nil {
			return err
		}
		if args[0] == "arm" && !qualifiedSystemGuard {
			return errors.New("system guard unavailable: WFP qualification required")
		}
	}
	if args[0] == "preview" {
		fmt.Fprintf(out, "scope=%s filters=%d activation=%t\n", plan.scope, len(plan.rules), *system == "" || qualifiedSystemGuard)
		return nil
	}
	b, e := openGuard(*app, plan)
	if e != nil {
		return e
	}
	defer b.close()
	p, e := apply(b, plan, args[0], *confirm)
	if e != nil {
		return e
	}
	state := "partial"
	if p == (handles{}) {
		state = "unarmed"
	} else if p.complete(len(plan.rules)) {
		state = "armed"
	}
	fmt.Fprintf(out, "scope=%s state=%s handles=%s\n", plan.scope, state, p.format(len(plan.rules)))
	return nil
}
func main() {
	if e := run(os.Args[1:], os.Stdout); e != nil {
		fmt.Fprintln(os.Stderr, e)
		os.Exit(1)
	}
}
