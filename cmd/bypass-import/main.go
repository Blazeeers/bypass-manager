// Command bypass-import previews a private link list from stdin. Only -out
// writes a new candidate. It never mutates the running daemon or its profile.
package main

import (
	"context"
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
	"github.com/Blazeeers/bypass-manager/internal/nodeimport"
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
	from := fs.String("from", "", "existing candidate directory used as base")
	probe := fs.String("probe", "", "HTTP verification URL")
	rev := fs.Int("rev", 1, "catalog revision")
	profile := fs.String("data-dir", "", "profile containing a migrated subscription")
	ref := fs.String("secret-ref", "", "local subscription reference")
	remote := fs.Bool("fetch", false, "read HTTPS URL from stdin")
	if fs.Parse(args) != nil || fs.NArg() != 0 || *rev < 0 {
		return rejected
	}
	revExplicit := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "rev" {
			revExplicit = true
		}
	})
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
	base, err := loadBase(*from)
	if err != nil {
		return rejected
	}
	base.Probe = *probe
	res, err := nodeimport.Build(string(raw), base)
	if err != nil || res.Invalid > 0 || res.Conflict > 0 {
		return rejected
	}
	counts := map[string]int{}
	for _, entry := range res.Entries {
		if entry.Action == nodeimport.ActionAdd || entry.Action == nodeimport.ActionUnchanged {
			counts[entry.Protocol]++
		}
	}
	catalogRev := uint64(*rev)
	if *from != "" && !revExplicit {
		catalogRev = base.Rev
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
		for name, value := range map[string]any{"nodes.json": res.Nodes, "catalog.json": map[string]any{"rev": catalogRev, "nodes": res.Catalog}} {
			b, err := json.Marshal(value)
			if err != nil || len(b) > 1<<20 || os.WriteFile(filepath.Join(tmp, name), b, 0600) != nil {
				return rejected
			}
		}
		for id := range res.Nodes {
			if _, err := component.Load(tmp, id); err != nil {
				return rejected
			}
		}
		if err = os.Rename(tmp, *dst); err != nil {
			return rejected
		}
	}
	return json.NewEncoder(out).Encode(map[string]any{"count": len(res.Nodes), "protocols": counts, "written": *dst != ""})
}

// loadBase читает существующий набор (nodes.json + catalog.json) из dir;
// пустой dir — пустой base. Формат строже всего: неизвестные поля и хвост
// после JSON отвергаются.
func loadBase(dir string) (nodeimport.Base, error) {
	if dir == "" {
		return nodeimport.Base{Nodes: map[string]component.Node{}}, nil
	}
	nodes := map[string]component.Node{}
	nf, err := os.Open(filepath.Join(dir, "nodes.json"))
	if err != nil {
		return nodeimport.Base{}, err
	}
	defer nf.Close()
	if info, err := nf.Stat(); err != nil || !info.Mode().IsRegular() || info.Size() > 1<<20 {
		return nodeimport.Base{}, errors.New("invalid nodes.json file or size")
	}
	dec := json.NewDecoder(nf)
	dec.DisallowUnknownFields()
	if dec.Decode(&nodes) != nil || dec.Decode(new(any)) != io.EOF {
		return nodeimport.Base{}, errors.New("неверный nodes.json")
	}
	var catalog struct {
		Rev   uint64                   `json:"rev"`
		Nodes []nodeimport.CatalogNode `json:"nodes"`
	}
	cf, err := os.Open(filepath.Join(dir, "catalog.json"))
	if err != nil {
		return nodeimport.Base{}, err
	}
	defer cf.Close()
	if info, err := cf.Stat(); err != nil || !info.Mode().IsRegular() || info.Size() > 1<<20 {
		return nodeimport.Base{}, errors.New("invalid catalog.json file or size")
	}
	dec = json.NewDecoder(cf)
	dec.DisallowUnknownFields()
	if dec.Decode(&catalog) != nil || dec.Decode(new(any)) != io.EOF {
		return nodeimport.Base{}, errors.New("неверный catalog.json")
	}
	return nodeimport.Base{Rev: catalog.Rev, Nodes: nodes, Catalog: catalog.Nodes}, nil
}
func main() {
	if run(os.Args[1:], os.Stdin, os.Stdout) != nil {
		fmt.Fprintln(os.Stderr, "Import rejected. Usage: bypass-import [-fetch] [-from DIR] [-out NEW_DIR -rev N -probe URL] < input")
		os.Exit(1)
	}
}
