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

type pair [2]uint64

func (p pair) String() string { return fmt.Sprintf("%d-%d", p[0], p[1]) }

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
var openGuard = func(string) (backend, error) { return nil, unsupported }

func inspect(b backend) (pair, error) {
	var p pair
	for i := range p {
		v, e := b.read(i)
		if e != nil {
			return pair{}, e
		}
		p[i] = v
	}
	return p, nil
}

// One WFP transaction covers both families. Never silently adopt, replace
// or remove an unrelated filter. An incomplete pair is not protected.
func apply(b backend, action, confirm string) (pair, error) {
	if e := b.begin(); e != nil {
		return pair{}, e
	}
	committed := false
	defer func() {
		if !committed {
			b.abort()
		}
	}()
	before, e := inspect(b)
	if e != nil {
		return pair{}, e
	}
	if action == "status" {
		return before, nil
	}
	switch action {
	case "arm":
		if confirm != "local-proxy-only" || before != (pair{}) {
			return pair{}, errors.New("explicit confirmation and unused filter keys required")
		}
		for i := range before {
			if e = b.add(i); e != nil {
				return pair{}, e
			}
		}
	case "release":
		if before == (pair{}) || confirm != before.String() {
			return pair{}, errors.New("confirm current filter handles")
		}
		for i, id := range before {
			if id != 0 {
				if e = b.remove(i); e != nil {
					return pair{}, e
				}
			}
		}
	default:
		return pair{}, errors.New("unknown action")
	}
	after, e := inspect(b)
	if e != nil {
		return pair{}, e
	}
	if action == "arm" && (after[0] == 0 || after[1] == 0) || action == "release" && after != (pair{}) {
		return pair{}, errors.New("filter readback mismatch")
	}
	if e = b.commit(); e != nil {
		return pair{}, e
	}
	committed = true
	return after, nil
}
func run(args []string, out io.Writer) error {
	usage := errors.New("bypass-appguard status|arm|release -app <absolute .exe> [-confirm local-proxy-only|<handles>]")
	if len(args) == 0 {
		return usage
	}
	f := flag.NewFlagSet("appguard", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	app := f.String("app", "", "")
	confirm := f.String("confirm", "", "")
	if f.Parse(args[1:]) != nil || f.NArg() != 0 || *app == "" || !strings.EqualFold(filepath.Ext(*app), ".exe") {
		return usage
	}
	switch args[0] {
	case "status", "release", "arm":
	default:
		return usage
	}
	b, e := openGuard(*app)
	if e != nil {
		return e
	}
	defer b.close()
	p, e := apply(b, args[0], *confirm)
	if e != nil {
		return e
	}
	state := "partial"
	if p == (pair{}) {
		state = "unarmed"
	} else if p[0] != 0 && p[1] != 0 {
		state = "armed"
	}
	fmt.Fprintf(out, "scope=application-local-proxy state=%s handles=%s\n", state, p)
	return nil
}
func main() {
	if e := run(os.Args[1:], os.Stdout); e != nil {
		fmt.Fprintln(os.Stderr, e)
		os.Exit(1)
	}
}
