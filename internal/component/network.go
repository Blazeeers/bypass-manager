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
	"strconv"
	"strings"
	"time"
)

// Node is operator-owned local configuration. Only the alias is sent via IPC.
//
// Probe — основная контрольная цель (HEAD). Probe2 — опциональная вторая
// независимая цель (отдельный хост): две цели позволяют различать отказ
// отдельной цели и общий отказ пути (INC-0001-A). DataProbe — опциональная
// потоковая проба данных (GET с чтением ожидаемых данных): детерминированный
// спрос для критерия данных (INC-0001-B).
type Node struct {
	Policy    *Policy         `json:"policy,omitempty"`
	Engine    string          `json:"engine"`
	Outbound  json.RawMessage `json:"outbound"`
	Probe     string          `json:"probe"`
	Probe2    string          `json:"probe2,omitempty"`
	DataProbe string          `json:"data_probe,omitempty"`
	Routes    []string        `json:"routes,omitempty"`
	TUN       bool            `json:"tun"`
}

// validProbeURL — валидация HTTP(S) URL контрольной цели.
func validProbeURL(s string) (*url.URL, error) {
	u, err := url.Parse(s)
	if err != nil || u.Hostname() == "" || u.User != nil || u.Fragment != "" || u.Scheme != "http" && u.Scheme != "https" {
		return nil, errors.New("нужен HTTP(S) URL проверки")
	}
	return u, nil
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
	u, err := validProbeURL(n.Probe)
	if err != nil {
		return Node{}, err
	}
	if n.TUN && !ValidTarget(u.Hostname()) {
		return Node{}, errors.New("для TUN укажите IPv4 назначения в URL проверки")
	}
	// Probe2 — вторая независимая цель: отдельный хост (независимость целей
	// для различения отказа цели и общего отказа пути).
	if n.Probe2 != "" {
		u2, err := validProbeURL(n.Probe2)
		if err != nil {
			return Node{}, err
		}
		if u2.Hostname() == u.Hostname() {
			return Node{}, errors.New("probe2 должен быть независимой целью (отдельный хост)")
		}
		if n.TUN && !ValidTarget(u2.Hostname()) {
			return Node{}, errors.New("для TUN укажите IPv4 назначения в URL проверки")
		}
	}
	// DataProbe — потоковая проба данных (опционально).
	if n.DataProbe != "" {
		if _, err := validProbeURL(n.DataProbe); err != nil {
			return Node{}, err
		}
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
	if n.Policy != nil {
		if _, err := n.Compile(1080); err != nil {
			return Node{}, err
		}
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
		// mixed — SOCKS5 + HTTP на одном порту: порт инбаунда становится
		// системным прокси Windows (HTTP), а проба идёт по SOCKS5 туда же.
		in["type"] = "mixed"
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

// probeTransport builds the probe HTTP transport. SOCKS readiness probes use
// the dedicated 127.0.0.2 source address so engine rules can route them
// through the selected outbound without exempting ordinary client traffic.
func probeTransport(socks string) *http.Transport {
	tr := &http.Transport{DisableKeepAlives: true}
	if socks == "" {
		// Restrict the probe to the owned interface, never the default route.
		d := &net.Dialer{LocalAddr: &net.TCPAddr{IP: net.ParseIP(TunnelIP)}}
		tr.DialContext = d.DialContext
		return tr
	}
	tr.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		d := net.Dialer{LocalAddr: &net.TCPAddr{IP: net.IPv4(127, 0, 0, 2)}}
		conn, err := d.DialContext(ctx, "tcp4", socks)
		if err != nil {
			return nil, err
		}
		deadline := time.Now().Add(2500 * time.Millisecond)
		if d, ok := ctx.Deadline(); ok {
			deadline = d
		}
		_ = conn.SetDeadline(deadline)
		stopCancel := context.AfterFunc(ctx, func() { _ = conn.SetDeadline(time.Now()) })
		herr := probeSOCKS5Connect(conn, addr)
		stopped := stopCancel()
		if herr == nil && (!stopped || ctx.Err() != nil) {
			herr = ctx.Err()
			if herr == nil {
				herr = context.Canceled
			}
		}
		if herr != nil {
			conn.Close()
			return nil, herr
		}
		if err := conn.SetDeadline(time.Time{}); err != nil {
			conn.Close()
			return nil, err
		}
		return conn, nil
	}
	return tr
}

// probeSOCKS5Connect performs a no-auth SOCKS5 CONNECT handshake.
func probeSOCKS5Connect(conn net.Conn, addr string) error {
	if _, err := conn.Write([]byte{0x05, 0x01, 0x00}); err != nil {
		return err
	}
	hello := make([]byte, 2)
	if _, err := io.ReadFull(conn, hello); err != nil {
		return err
	}
	if hello[0] != 0x05 || hello[1] != 0x00 {
		return fmt.Errorf("socks5: handshake version=%#x method=%#x", hello[0], hello[1])
	}
	host, portStr, err := net.SplitHostPort(addr)
	if err != nil {
		return err
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port < 0 || port > 65535 {
		return fmt.Errorf("socks5: port %q", portStr)
	}
	req := []byte{0x05, 0x01, 0x00}
	if ip := net.ParseIP(host); ip != nil && ip.To4() != nil {
		req = append(req, 0x01)
		req = append(req, ip.To4()...)
	} else if ip != nil && ip.To16() != nil {
		req = append(req, 0x04)
		req = append(req, ip.To16()...)
	} else {
		if len(host) == 0 || len(host) > 255 {
			return fmt.Errorf("socks5: host %q", host)
		}
		req = append(req, 0x03, byte(len(host)))
		req = append(req, host...)
	}
	req = append(req, byte(port>>8), byte(port))
	if _, err := conn.Write(req); err != nil {
		return err
	}
	head := make([]byte, 4)
	if _, err := io.ReadFull(conn, head); err != nil {
		return err
	}
	if head[0] != 0x05 || head[1] != 0x00 {
		return fmt.Errorf("socks5: connect rejected: %#x", head[1])
	}
	switch head[3] {
	case 0x01:
		_, err = io.ReadFull(conn, make([]byte, 6))
	case 0x03:
		n := make([]byte, 1)
		if _, err = io.ReadFull(conn, n); err == nil {
			_, err = io.ReadFull(conn, make([]byte, int(n[0])+2))
		}
	case 0x04:
		_, err = io.ReadFull(conn, make([]byte, 18))
	default:
		return fmt.Errorf("socks5: atyp=%#x", head[3])
	}
	return err
}

// headPath — HEAD-проба произвольного URL через выбранный путь (SOCKS или
// TUN-интерфейс).
func headPath(ctx context.Context, rawURL, socks string) error {
	ctx, cancel := context.WithTimeout(ctx, 2500*time.Millisecond)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, rawURL, nil)
	if err != nil {
		return errors.New("invalid probe")
	}
	tr := probeTransport(socks)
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

func (n Node) ProbePath(ctx context.Context, socks string) error {
	return headPath(ctx, n.Probe, socks)
}

// Probe2Path — HEAD-проба второй независимой цели (INC-0001-A).
func (n Node) Probe2Path(ctx context.Context, socks string) error {
	return headPath(ctx, n.Probe2, socks)
}

// DataProbePath — потоковая проба данных (INC-0001-B): GET DataProbe через
// выбранный путь и чтение ожидаемых данных. Пустое тело или обрыв потока в
// дедлайне — ошибка (передача остановлена при подтверждённом спросе).
func (n Node) DataProbePath(ctx context.Context, socks string) error {
	ctx, cancel := context.WithTimeout(ctx, 2500*time.Millisecond)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, n.DataProbe, nil)
	if err != nil {
		return errors.New("invalid data probe")
	}
	tr := probeTransport(socks)
	resp, err := tr.RoundTrip(req)
	if err != nil {
		return errors.New("нет ответа через выбранный сетевой путь")
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("проверка вернула HTTP %d", resp.StatusCode)
	}
	return readExpectedData(resp)
}

// readExpectedData — чтение ожидаемых данных из тела ответа: непустое тело,
// прочитанное в дедлайн запроса. Пустое тело или обрыв потока (ошибка чтения
// по context.DeadlineExceeded) — ошибка (передача остановлена).
func readExpectedData(resp *http.Response) error {
	count, err := io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return errors.New("поток не получил ожидаемые данные")
	}
	if count == 0 {
		return errors.New("поток не вернул ожидаемые данные")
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
