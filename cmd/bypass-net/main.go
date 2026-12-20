package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"os/signal"
	"runtime"
	"strconv"
	"syscall"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/component"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
func run(args []string) error {
	usage := errors.New("bypass-net arm|status|stats|bridge|release|serve -namespace bypass-NAME -host IPv4 [-strict] [-port SOCKS_PORT] [-confirm-handle ID]")
	if len(args) == 0 {
		return usage
	}
	fs := flag.NewFlagSet("bypass-net", flag.ContinueOnError)
	strict := fs.Bool("strict", false, "block all namespace egress except loopback and selected IPv4 TUN")
	uid := fs.Int("client-uid", -1, "allowed local daemon UID")
	allow := fs.Bool("allow-arm", false, "allow one API activation")
	stats := fs.Bool("stats", false, "include interface counters on request")
	ns := fs.String("namespace", "", "dedicated Linux namespace")
	host := fs.String("host", "", "single IPv4 destination")
	port := fs.Int("port", 0, "local SOCKS port for bridge")
	confirm := fs.Int64("confirm-handle", 0, "guard handle from status for release")
	if fs.Parse(args[1:]) != nil || fs.NArg() != 0 || !validHost(*host) {
		return usage
	}
	if runtime.GOOS != "linux" || runtime.GOARCH != "amd64" {
		return errors.New("requires Linux amd64")
	}
	if err := namespace(*ns); err != nil {
		return err
	}
	g := guard{host: *host, nft: binary("/usr/sbin/nft"), strict: *strict}
	if args[0] == "arm" || args[0] == "release" || args[0] == "bridge" {
		if err := checkIdle(); err != nil {
			return err
		}
	}
	if args[0] == "serve" {
		ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer cancel()
		return serve(ctx, g, *uid, *allow, *stats)
	}
	switch args[0] {
	case "arm":
		if err := g.arm(); err != nil {
			return err
		}
	case "status", "stats":
	case "release":
		if *confirm <= 0 {
			return usage
		}
		if err := g.release(*confirm); err != nil {
			return err
		}
		return json.NewEncoder(os.Stdout).Encode(map[string]any{"state": "released"})
	case "bridge":
		if *port < 1024 || *port > 65535 {
			return usage
		}
		ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer cancel()
		return bridge(ctx, g, *port, binary("/usr/sbin/ip"))
	default:
		return usage
	}
	h, err := g.inspect()
	if err != nil {
		return err
	}
	if args[0] == "stats" {
		stats, err := snapshot(g, h)
		if err != nil {
			return err
		}
		return json.NewEncoder(os.Stdout).Encode(stats)
	}
	return json.NewEncoder(os.Stdout).Encode(map[string]any{"state": "armed", "handle": h, "scope": g.scope(), "host": *host, "interface": device})
}

// Keep network administration separate from the profile daemon. The pinned
// sing-box bridge receives a fixed config, never an arbitrary user profile.
func bridge(ctx context.Context, g guard, port int, ip command) error {
	h, err := g.inspect()
	if err != nil {
		return err
	}
	if _, err := os.Stat("/dev/net/tun"); err != nil {
		return err
	}
	existing, err := ip("", "-4", "route", "show", "exact", g.host+"/32")
	if err != nil || len(existing) != 0 {
		return errors.New("existing host route or unable to verify")
	}
	conn, err := net.DialTimeout("tcp4", "127.0.0.1:"+strconv.Itoa(port), time.Second)
	if err != nil {
		return errors.New("local proxy unavailable")
	}
	defer conn.Close()
	if err = conn.SetDeadline(time.Now().Add(time.Second)); err != nil {
		return err
	}
	if _, err = conn.Write([]byte{5, 1, 0}); err != nil {
		return err
	}
	var answer [2]byte
	if _, err = io.ReadFull(conn, answer[:]); err != nil || answer != [2]byte{5, 0} {
		return errors.New("SOCKS5 negotiation failed")
	}
	conn.Close()
	cfg, err := component.BridgeConfig(device, g.host, port, nil)
	if err != nil {
		return err
	}
	inbound := cfg.(map[string]any)["inbounds"].([]any)[0].(map[string]any)
	inbound["auto_route"] = false
	delete(inbound, "route_address")
	child, err := component.Start("/usr/lib/bypass-manager", "sing-box", cfg)
	if err != nil {
		return err
	}
	defer child.Stop()
	deadline := time.NewTimer(10 * time.Second)
	defer deadline.Stop()
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	index := 0
	reported := false
	for {
		select {
		case <-ctx.Done():
			return child.Stop()
		case <-child.Done:
			return errors.New("bridge exited; protection retained")
		case <-deadline.C:
			return errors.New("TUN readiness timeout")
		case <-tick.C:
			iface, err := net.InterfaceByName(device)
			if index == 0 && (err != nil || iface.Flags&net.FlagUp == 0) {
				continue
			}
			if err != nil || iface.Flags&net.FlagUp == 0 || index != 0 && iface.Index != index {
				return errors.New("interface changed")
			}
			if actual, err := g.inspect(); err != nil || actual != h {
				return conflict
			}
			if index == 0 {
				index = iface.Index
				if _, err := ip("", "-4", "route", "add", g.host+"/32", "dev", device); err != nil {
					return err
				}
				deadline.Stop()
				tick.Reset(2 * time.Second)
			}
			if err := checkRoute(ip, g.host); err != nil {
				return err
			}
			if index > 0 && !reported {
				fmt.Println(`{"state":"routed","guard":"armed"}`)
				reported = true
			}
		}
	}
}

func checkRoute(ip command, host string) error {
	raw, err := ip("", "-j", "-4", "route", "get", host)
	var routes []struct {
		Dev string `json:"dev"`
	}
	if err != nil || json.Unmarshal(raw, &routes) != nil || len(routes) != 1 || routes[0].Dev != device {
		return errors.New("route not through owned TUN")
	}
	return nil
}
