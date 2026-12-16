package component

import (
	"context"
	"encoding/json"
	"errors"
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
)

// Node is operator-owned local configuration. Only the alias is sent via IPC.
type Node struct {
	Engine   string          `json:"engine"`
	Outbound json.RawMessage `json:"outbound"`
	Probe    string          `json:"probe"`
	Routes   []string        `json:"routes,omitempty"`
	TUN      bool            `json:"tun"`
}

func Load(dir, alias string) (Node, error) {
	var nodes map[string]Node
	if dir == "" || alias == "" {
		return Node{}, errors.New("укажите -components и имя узла")
	}
	f, err := os.Open(filepath.Join(dir, "nodes.json"))
	if err != nil {
		return Node{}, err
	}
	defer f.Close()
	if info, err := f.Stat(); err != nil || !info.Mode().IsRegular() || info.Size() > 1<<20 {
		return Node{}, errors.New("invalid nodes.json file or size")
	}
	dec := json.NewDecoder(f)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&nodes); err != nil || dec.Decode(new(any)) != io.EOF {
		return Node{}, errors.New("неверный nodes.json")
	}
	n, ok := nodes[alias]
	if !ok || n.Engine != "xray" && n.Engine != "sing-box" {
		return Node{}, errors.New("нет узла или движок не поддерживается")
	}
	u, err := url.Parse(n.Probe)
	if err != nil || u.Hostname() == "" || u.User != nil || u.Fragment != "" || u.Scheme != "http" && u.Scheme != "https" {
		return Node{}, errors.New("нужен HTTP(S) URL проверки")
	}
	if n.TUN && !ValidTarget(u.Hostname()) {
		return Node{}, errors.New("для TUN укажите IPv4 назначения в URL проверки")
	}
	if !n.TUN && len(n.Routes) > 0 {
		return Node{}, errors.New("routes require tun=true")
	}
	if n.TUN {
		if _, err := hostRoutes(n.Target(), n.Routes); err != nil {
			return Node{}, err
		}
	}
	var out map[string]any
	if json.Unmarshal(n.Outbound, &out) != nil || len(out) == 0 {
		return Node{}, errors.New("нужен объект outbound")
	}
	return n, nil
}

func (n Node) Config(port int) any {
	in := map[string]any{"listen": "127.0.0.1"}
	if n.Engine == "xray" {
		in["protocol"] = "socks"
		in["port"] = port
		in["settings"] = map[string]any{"auth": "noauth", "udp": true}
	} else {
		in["type"] = "socks"
		in["listen_port"] = port
	}
	return map[string]any{"inbounds": []any{in}, "outbounds": []any{n.Outbound}}
}

func (n Node) Target() string {
	u, err := url.Parse(n.Probe)
	if err != nil {
		return ""
	}
	return u.Hostname()
}

func (n Node) ProbePath(ctx context.Context, socks string) error {
	ctx, cancel := context.WithTimeout(ctx, 2500*time.Millisecond)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, n.Probe, nil)
	if err != nil {
		return errors.New("invalid probe")
	}
	tr := &http.Transport{DisableKeepAlives: true}
	if socks != "" {
		tr.Proxy = http.ProxyURL(&url.URL{Scheme: "socks5", Host: socks})
	} else {
		// Restrict the probe to the owned interface, never the default route.
		d := &net.Dialer{LocalAddr: &net.TCPAddr{IP: net.ParseIP(TunnelIP)}}
		tr.DialContext = d.DialContext
	}
	resp, err := tr.RoundTrip(req)
	if err != nil {
		return errors.New("нет ответа через выбранный сетевой путь")
	}
	resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("проверка вернула HTTP %d", resp.StatusCode)
	}
	return nil
}

const TunnelIP = "198.18.0.1"

func ValidTarget(s string) bool {
	ip, err := netip.ParseAddr(s)
	return err == nil && ip.Is4() && ip.IsGlobalUnicast() && !strings.HasPrefix(s, "198.18.0.") && !strings.HasPrefix(s, "0.")
}

func hostRoutes(target string, extra []string) ([]string, error) {
	if len(extra) > 63 {
		return nil, errors.New("too many TUN hosts")
	}
	seen := map[string]bool{}
	var routes []string
	for _, host := range append([]string{target}, extra...) {
		if !ValidTarget(host) {
			return nil, errors.New("invalid TUN destination")
		}
		if seen[host] {
			continue
		}
		seen[host] = true
		routes = append(routes, host+"/32")
	}
	return routes, nil
}

// BridgeConfig is the only configuration accepted by the elevated TUN bridge.
// Only explicit host routes. Do not change the default route.
func BridgeConfig(name, target string, port int, extra []string) (any, error) {
	routes, err := hostRoutes(target, extra)
	if err != nil {
		return nil, err
	}
	if !ValidTarget(target) || port < 1024 || port > 65535 || !strings.HasPrefix(name, "bypass-tun-") || len(name) > 40 || strings.Trim(name, "abcdefghijklmnopqrstuvwxyz0123456789-") != "" {
		return nil, errors.New("invalid TUN parameters")
	}
	return map[string]any{
		"inbounds":  []any{map[string]any{"type": "tun", "interface_name": name, "address": []string{TunnelIP + "/30"}, "mtu": 1400, "stack": "gvisor", "auto_route": true, "route_address": routes}},
		"outbounds": []any{map[string]any{"type": "socks", "tag": "local", "server": "127.0.0.1", "server_port": port, "version": "5"}},
		"route":     map[string]any{"final": "local"},
	}, nil
}
