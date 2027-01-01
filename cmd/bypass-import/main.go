// Command bypass-import previews a private link list from stdin. Only -out
// writes a new candidate. It never mutates the running daemon or its profile.
package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/component"
	"github.com/Blazeeers/bypass-manager/internal/domain/links"
	"github.com/Blazeeers/bypass-manager/internal/kernel/subscriptions"
	"github.com/Blazeeers/bypass-manager/internal/storage"
)

var rejected = errors.New("candidate rejected")

func public(ip netip.Addr) bool {
	ip = ip.Unmap()
	if !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.Zone() != "" {
		return false
	}
	if ip.Is6() && !netip.MustParsePrefix("2000::/3").Contains(ip) {
		return false
	}
	for _, prefix := range []string{"0.0.0.0/8", "100.64.0.0/10", "192.0.0.0/24", "198.18.0.0/15", "240.0.0.0/4", "2002::/16", "2001::/32"} {
		if netip.MustParsePrefix(prefix).Contains(ip) {
			return false
		}
	}
	return true
}
func fetch(raw string) ([]byte, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Fragment != "" || (u.Port() != "" && u.Port() != "443") {
		return nil, rejected
	}
	tr := &http.Transport{DisableKeepAlives: true, MaxResponseHeaderBytes: 32768, DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(addr)
		if err != nil || port != "443" {
			return nil, rejected
		}
		ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
		if err != nil || len(ips) == 0 {
			return nil, rejected
		}
		for _, ip := range ips {
			if !public(ip) {
				return nil, rejected
			}
		}
		var d net.Dialer
		for _, ip := range ips {
			conn, err := d.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
			if err == nil {
				return conn, nil
			}
		}
		return nil, rejected
	}}
	f := subscriptions.HTTPFetcher{MaxBytes: links.MaxInputBytes, Client: &http.Client{Transport: tr, Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
	return f.Fetch(context.Background(), u.String())
}
func run(args []string, in io.Reader, out io.Writer) error {
	fs := flag.NewFlagSet("import", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	dst := fs.String("out", "", "new candidate directory")
	probe := fs.String("probe", "", "HTTP verification URL")
	rev := fs.Int("rev", 1, "catalog revision")
	profile := fs.String("data-dir", "", "profile containing a migrated subscription")
	ref := fs.String("secret-ref", "", "local subscription reference")
	remote := fs.Bool("fetch", false, "read HTTPS URL from stdin")
	if fs.Parse(args) != nil || fs.NArg() != 0 || *rev < 0 {
		return rejected
	}
	if *ref != "" || *profile != "" {
		if *profile == "" || *ref == "" || *remote {
			return rejected
		}
		switch *ref {
		case "xray_links":
		case "subscription", "subscription_url", "xray_subscription":
			*remote = true
		default:
			return rejected
		}
		st, e := storage.NewStore(*profile).Load()
		if e != nil {
			return rejected
		}
		refs, _ := st.Data["sensitive_refs"].([]any)
		found := false
		for _, id := range refs {
			if id == *ref {
				found = true
			}
		}
		if !found {
			return rejected
		}
		value, e := storage.NewFileSecretsStore(filepath.Join(*profile, "secrets")).Get(*ref)
		if e != nil || value == "" {
			return rejected
		}
		in = strings.NewReader(value)
	}
	raw, err := io.ReadAll(io.LimitReader(in, links.MaxInputBytes+1))
	if err != nil || len(raw) > links.MaxInputBytes {
		return rejected
	}
	if *remote {
		raw, err = fetch(string(raw))
		if err != nil {
			return rejected
		}
	}
	r := links.ParseInput(string(raw))
	if *remote && r.Kind == "json" && len(r.Servers) == 0 {
		r = links.ParseInput(profileLinks(raw))
	}
	if !r.OK || len(r.Servers) == 0 || len(r.Warnings) != 0 {
		return rejected
	}
	nodes := map[string]component.Node{}
	var catalog []map[string]string
	counts := map[string]int{}
	for _, server := range r.Servers {
		p, err := links.ParseLink(server.Link)
		if err != nil || p.Host == "" || p.Port < 1 || p.Port > 65535 {
			return rejected
		}
		b, err := json.Marshal(p.Outbound)
		if err != nil {
			return rejected
		}
		key := sha256.Sum256([]byte(fmt.Sprintf("%s/%s/%d", server.Protocol, strings.ToLower(p.Host), p.Port)))
		id := fmt.Sprintf("node-%x", key[:10])
		if _, exists := nodes[id]; exists {
			return rejected
		}
		nodes[id] = component.Node{Engine: "xray", Outbound: b, Probe: *probe}
		catalog = append(catalog, map[string]string{"id": id, "name": id, "endpoint": "external:" + id})
		counts[server.Protocol]++
	}
	if *dst != "" {
		if _, err := os.Lstat(*dst); !os.IsNotExist(err) {
			return rejected
		}
		tmp, err := os.MkdirTemp(filepath.Dir(*dst), ".candidate-")
		if err != nil {
			return rejected
		}
		defer os.RemoveAll(tmp)
		for name, value := range map[string]any{"nodes.json": nodes, "catalog.json": map[string]any{"rev": *rev, "nodes": catalog}} {
			b, err := json.Marshal(value)
			if err != nil || len(b) > 1<<20 || os.WriteFile(filepath.Join(tmp, name), b, 0600) != nil {
				return rejected
			}
		}
		for id := range nodes {
			if _, err := component.Load(tmp, id); err != nil {
				return rejected
			}
		}
		if err = os.Rename(tmp, *dst); err != nil {
			return rejected
		}
	}
	return json.NewEncoder(out).Encode(map[string]any{"count": len(nodes), "protocols": counts, "written": *dst != ""})
}
func main() {
	if run(os.Args[1:], os.Stdin, os.Stdout) != nil {
		fmt.Fprintln(os.Stderr, "Import rejected. Usage: bypass-import [-fetch] [-out NEW_DIR -rev N -probe URL] < input")
		os.Exit(1)
	}
}
