//go:build linux && components

package main

import (
	"bufio"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

type labHelperInfo struct {
	TCPPort   int `json:"tcp_port"`
	UDPPort   int `json:"udp_port"`
	UDPPort2  int `json:"udp_port2"`
	DNSPort   int `json:"dns_port"`
	ProxyPort int `json:"proxy_port"`
}

type labStats struct {
	TCPProxied int64 `json:"tcp_proxied"`
	TCPDirect  int64 `json:"tcp_direct"`
	UDPProxied int64 `json:"udp_proxied"`
	UDPDirect  int64 `json:"udp_direct"`
	DNSProxied int64 `json:"dns_proxied"`
	DNSDirect  int64 `json:"dns_direct"`
	ProxyUp    bool  `json:"proxy_up"`
}

type labRequest struct {
	Cmd   string `json:"cmd"`
	Value string `json:"value,omitempty"`
}

type labResponse struct {
	OK    bool     `json:"ok"`
	Error string   `json:"error,omitempty"`
	Stats labStats `json:"stats"`
}

type labHelper struct {
	clientIP   netip.Addr
	externalIP netip.Addr
	dir        string

	mu       sync.Mutex
	stats    labStats
	dnsIP    netip.Addr
	shutdown chan struct{}
	once     sync.Once

	proxyMu    sync.Mutex
	proxyLn    net.Listener
	proxyAddr  string
	proxyConns map[net.Conn]struct{}
}

func TestFullTunnelExternalHelper(t *testing.T) {
	if os.Getenv("BM_LIVE_FULL_HELPER") != "1" {
		t.Skip("external namespace helper process only")
	}
	if err := runLabHelper(); err != nil {
		t.Fatal(err)
	}
}

func runLabHelper() error {
	dir := os.Getenv("BM_LIVE_FULL_DIR")
	clientIP, err := netip.ParseAddr(os.Getenv("BM_LIVE_FULL_CLIENT_IP"))
	if err != nil {
		return fmt.Errorf("client ip: %w", err)
	}
	externalIP, err := netip.ParseAddr(os.Getenv("BM_LIVE_FULL_EXTERNAL_IP"))
	if err != nil {
		return fmt.Errorf("external ip: %w", err)
	}
	altIP, err := netip.ParseAddr(os.Getenv("BM_LIVE_FULL_ALT1"))
	if err != nil {
		return fmt.Errorf("alt ip: %w", err)
	}
	if !clientIP.Is4() || !externalIP.Is4() || !altIP.Is4() {
		return errors.New("lab helper requires IPv4 addresses")
	}
	if dir == "" {
		return errors.New("missing helper directory")
	}
	h := &labHelper{
		clientIP: clientIP, externalIP: externalIP, dir: dir, dnsIP: altIP,
		shutdown: make(chan struct{}), proxyConns: map[net.Conn]struct{}{},
	}
	tcpLn, err := net.Listen("tcp4", "0.0.0.0:0")
	if err != nil {
		return err
	}
	udpConn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4zero, Port: 0})
	if err != nil {
		tcpLn.Close()
		return err
	}
	// Второй управляемый UDP-ответчик (§3): отдельный порт и журнал/счётчик.
	udpConn2, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4zero, Port: 0})
	if err != nil {
		tcpLn.Close()
		udpConn.Close()
		return err
	}
	// Port 53 lets an engine resolv.conf point at the lab DNS in the domain
	// server subtest; the external namespace is disposable and root-owned.
	dnsConn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4zero, Port: 53})
	if err != nil {
		tcpLn.Close()
		udpConn.Close()
		udpConn2.Close()
		return err
	}
	if err := h.startProxy(); err != nil {
		tcpLn.Close()
		udpConn.Close()
		udpConn2.Close()
		dnsConn.Close()
		return err
	}
	sockPath := filepath.Join(dir, "control.sock")
	_ = os.Remove(sockPath)
	unixLn, err := net.Listen("unix", sockPath)
	if err != nil {
		tcpLn.Close()
		udpConn.Close()
		udpConn2.Close()
		dnsConn.Close()
		h.stopProxy()
		return err
	}
	go h.serveTCP(tcpLn)
	go h.serveUDP(udpConn)
	go h.serveUDP(udpConn2)
	go h.serveDNS(dnsConn)
	go h.serveControl(unixLn)

	info := labHelperInfo{
		TCPPort: tcpLn.Addr().(*net.TCPAddr).Port, UDPPort: udpConn.LocalAddr().(*net.UDPAddr).Port,
		UDPPort2: udpConn2.LocalAddr().(*net.UDPAddr).Port,
		DNSPort:  dnsConn.LocalAddr().(*net.UDPAddr).Port, ProxyPort: h.proxyPort(),
	}
	if err := writeLabJSONAtomic(filepath.Join(dir, "helper.json"), info); err != nil {
		tcpLn.Close()
		udpConn.Close()
		udpConn2.Close()
		dnsConn.Close()
		unixLn.Close()
		h.stopProxy()
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	stdinDone := make(chan struct{})
	go func() {
		_, _ = io.Copy(io.Discard, os.Stdin)
		close(stdinDone)
	}()
	select {
	case <-ctx.Done():
	case <-stdinDone:
	case <-h.shutdown:
	}
	tcpLn.Close()
	udpConn.Close()
	udpConn2.Close()
	dnsConn.Close()
	unixLn.Close()
	h.stopProxy()
	return nil
}

func writeLabJSONAtomic(path string, value any) error {
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func (h *labHelper) snapshot() labStats {
	h.mu.Lock()
	st := h.stats
	h.mu.Unlock()
	h.proxyMu.Lock()
	st.ProxyUp = h.proxyLn != nil
	h.proxyMu.Unlock()
	return st
}

func (h *labHelper) reset() {
	h.mu.Lock()
	h.stats = labStats{}
	h.mu.Unlock()
}

func (h *labHelper) addTCP(direct bool) {
	h.mu.Lock()
	if direct {
		h.stats.TCPDirect++
	} else {
		h.stats.TCPProxied++
	}
	h.mu.Unlock()
}

func (h *labHelper) addUDP(direct bool) {
	h.mu.Lock()
	if direct {
		h.stats.UDPDirect++
	} else {
		h.stats.UDPProxied++
	}
	h.mu.Unlock()
}

func (h *labHelper) addDNS(direct bool) {
	h.mu.Lock()
	if direct {
		h.stats.DNSDirect++
	} else {
		h.stats.DNSProxied++
	}
	h.mu.Unlock()
}

func (h *labHelper) setDNS(ip netip.Addr) {
	h.mu.Lock()
	h.dnsIP = ip
	h.mu.Unlock()
}

func (h *labHelper) getDNS() netip.Addr {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.dnsIP
}

func (h *labHelper) isDirect(addr net.IP) bool {
	seen, ok := netip.AddrFromSlice(addr)
	return ok && seen.Unmap() == h.clientIP.Unmap()
}

func (h *labHelper) serveTCP(ln net.Listener) {
	for {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		go h.handleTCP(conn)
	}
}

func (h *labHelper) handleTCP(conn net.Conn) {
	defer conn.Close()
	h.addTCP(h.isDirect(conn.RemoteAddr().(*net.TCPAddr).IP))
	_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
	buf := make([]byte, 4096)
	n, err := conn.Read(buf)
	if err != nil && n == 0 {
		return
	}
	req := string(buf[:n])
	if strings.HasPrefix(req, "HEAD ") || strings.HasPrefix(req, "GET ") {
		_, _ = io.WriteString(conn, "HTTP/1.1 200 OK\r\nContent-Length: 2\r\nConnection: close\r\n\r\nok")
		return
	}
	prefix := "PROXIED:"
	if h.isDirect(conn.RemoteAddr().(*net.TCPAddr).IP) {
		prefix = "DIRECT:"
	}
	_, _ = io.WriteString(conn, prefix+req)
}

func (h *labHelper) serveUDP(conn *net.UDPConn) {
	buf := make([]byte, 4096)
	for {
		n, addr, err := conn.ReadFromUDP(buf)
		if err != nil {
			return
		}
		direct := h.isDirect(addr.IP)
		h.addUDP(direct)
		prefix := "PROXIED:"
		if direct {
			prefix = "DIRECT:"
		}
		_, _ = conn.WriteToUDP([]byte(prefix+string(buf[:n])), addr)
	}
}

func (h *labHelper) serveDNS(conn *net.UDPConn) {
	buf := make([]byte, 4096)
	for {
		n, addr, err := conn.ReadFromUDP(buf)
		if err != nil {
			return
		}
		direct := h.isDirect(addr.IP)
		h.addDNS(direct)
		ip := h.getDNS().As4()
		if resp := labDNSResponse(buf[:n], ip); resp != nil {
			_, _ = conn.WriteToUDP(resp, addr)
		}
	}
}

func labDNSResponse(query []byte, ip [4]byte) []byte {
	if len(query) < 12 {
		return nil
	}
	i := 12
	for i < len(query) {
		l := int(query[i])
		if l == 0 {
			i++
			break
		}
		if l&0xc0 != 0 {
			return nil
		}
		i += 1 + l
		if i > len(query) {
			return nil
		}
	}
	if i+4 > len(query) {
		return nil
	}
	qtype := binary.BigEndian.Uint16(query[i : i+2])
	qclass := binary.BigEndian.Uint16(query[i+2 : i+4])
	qend := i + 4
	var ancount uint16
	if qtype == 1 && qclass == 1 {
		ancount = 1
	}
	resp := make([]byte, 0, qend+16)
	resp = append(resp, query[:2]...)
	resp = append(resp, 0x81, 0x80, 0, 1, byte(ancount>>8), byte(ancount), 0, 0, 0, 0)
	resp = append(resp, query[12:qend]...)
	if ancount == 1 {
		resp = append(resp, 0xc0, 0x0c, 0, 1, 0, 1, 0, 0, 0, 0, 0, 4)
		resp = append(resp, ip[:]...)
	}
	return resp
}

func (h *labHelper) startProxy() error {
	h.proxyMu.Lock()
	defer h.proxyMu.Unlock()
	if h.proxyLn != nil {
		return nil
	}
	addr := h.proxyAddr
	if addr == "" {
		addr = net.JoinHostPort(h.externalIP.String(), "0")
	}
	ln, err := net.Listen("tcp4", addr)
	if err != nil {
		return err
	}
	h.proxyLn = ln
	h.proxyAddr = ln.Addr().String()
	go h.serveProxy(ln)
	return nil
}

func (h *labHelper) stopProxy() {
	h.proxyMu.Lock()
	ln := h.proxyLn
	h.proxyLn = nil
	conns := make([]net.Conn, 0, len(h.proxyConns))
	for c := range h.proxyConns {
		conns = append(conns, c)
	}
	h.proxyConns = map[net.Conn]struct{}{}
	h.proxyMu.Unlock()
	if ln != nil {
		_ = ln.Close()
	}
	for _, c := range conns {
		_ = c.Close()
	}
}

func (h *labHelper) proxyPort() int {
	h.proxyMu.Lock()
	defer h.proxyMu.Unlock()
	if h.proxyLn == nil {
		return 0
	}
	return h.proxyLn.Addr().(*net.TCPAddr).Port
}

func (h *labHelper) trackProxyConn(ln net.Listener, conn net.Conn) bool {
	h.proxyMu.Lock()
	defer h.proxyMu.Unlock()
	if h.proxyLn != ln {
		return false
	}
	h.proxyConns[conn] = struct{}{}
	return true
}

func (h *labHelper) untrackProxyConn(conn net.Conn) {
	h.proxyMu.Lock()
	delete(h.proxyConns, conn)
	h.proxyMu.Unlock()
}

func (h *labHelper) serveProxy(ln net.Listener) {
	for {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		if !h.trackProxyConn(ln, conn) {
			_ = conn.Close()
			continue
		}
		go func() {
			defer h.untrackProxyConn(conn)
			h.handleSOCKS(conn)
		}()
	}
}

func (h *labHelper) handleSOCKS(conn net.Conn) {
	defer conn.Close()
	br := bufio.NewReader(conn)
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	head := make([]byte, 2)
	if _, err := io.ReadFull(br, head); err != nil || head[0] != 5 {
		return
	}
	methods := make([]byte, int(head[1]))
	if _, err := io.ReadFull(br, methods); err != nil {
		return
	}
	if _, err := conn.Write([]byte{5, 0}); err != nil {
		return
	}
	req := make([]byte, 4)
	if _, err := io.ReadFull(br, req); err != nil || req[0] != 5 {
		return
	}
	host, port, err := readSocksAddr(br, req[3])
	if err != nil {
		return
	}
	_ = conn.SetDeadline(time.Time{})
	switch req[1] {
	case 1:
		// Documentation-only IPv6 endpoint terminates at the controlled VPN exit.
		if host == "2001:db8:abcd::42" && port == 14443 {
			conn.SetDeadline(time.Now().Add(5 * time.Second))
			if _, err := conn.Write([]byte{5, 0, 0, 1, 0, 0, 0, 0, 0, 0}); err != nil {
				return
			}
			msg := make([]byte, len("v6-tcp"))
			if _, err := io.ReadFull(br, msg); err == nil {
				conn.Write(append([]byte("EXIT:"), msg...))
			}
			return
		}
		target, err := net.DialTimeout("tcp4", net.JoinHostPort(host, strconv.Itoa(int(port))), 3*time.Second)
		if err != nil {
			_, _ = conn.Write([]byte{5, 5, 0, 1, 0, 0, 0, 0, 0, 0})
			return
		}
		defer target.Close()
		if _, err := conn.Write([]byte{5, 0, 0, 1, 0, 0, 0, 0, 0, 0}); err != nil {
			return
		}
		go func() {
			_, _ = io.Copy(target, br)
			if tcp, ok := target.(*net.TCPConn); ok {
				_ = tcp.CloseWrite()
			}
		}()
		_, _ = io.Copy(conn, target)
	case 3:
		relay, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IP(h.externalIP.AsSlice()), Port: 0})
		if err != nil {
			_, _ = conn.Write([]byte{5, 1, 0, 1, 0, 0, 0, 0, 0, 0})
			return
		}
		defer relay.Close()
		ip4 := h.externalIP.As4()
		relayPort := relay.LocalAddr().(*net.UDPAddr).Port
		reply := []byte{5, 0, 0, 1, ip4[0], ip4[1], ip4[2], ip4[3], byte(relayPort >> 8), byte(relayPort)}
		if _, err := conn.Write(reply); err != nil {
			return
		}
		go func() {
			_, _ = io.Copy(io.Discard, br)
			_ = relay.Close()
		}()
		buf := make([]byte, 65535)
		for {
			n, from, err := relay.ReadFromUDP(buf)
			if err != nil {
				return
			}
			datagram := append([]byte(nil), buf[:n]...)
			go h.forwardSocksUDP(relay, from, datagram)
		}
	default:
		_, _ = conn.Write([]byte{5, 7, 0, 1, 0, 0, 0, 0, 0, 0})
	}
}

func readSocksAddr(r io.Reader, atyp byte) (string, uint16, error) {
	var host string
	switch atyp {
	case 1:
		b := make([]byte, 4)
		if _, err := io.ReadFull(r, b); err != nil {
			return "", 0, err
		}
		host = net.IP(b).String()
	case 3:
		l := make([]byte, 1)
		if _, err := io.ReadFull(r, l); err != nil {
			return "", 0, err
		}
		b := make([]byte, int(l[0]))
		if _, err := io.ReadFull(r, b); err != nil {
			return "", 0, err
		}
		host = string(b)
	case 4:
		b := make([]byte, 16)
		if _, err := io.ReadFull(r, b); err != nil {
			return "", 0, err
		}
		host = net.IP(b).String()
	default:
		return "", 0, errors.New("unsupported socks address type")
	}
	port := make([]byte, 2)
	if _, err := io.ReadFull(r, port); err != nil {
		return "", 0, err
	}
	return host, binary.BigEndian.Uint16(port), nil
}

func parseSocksUDPAt(data []byte, atypIndex int) (string, uint16, []byte, error) {
	atyp := data[atypIndex]
	i := atypIndex + 1
	var host string
	switch atyp {
	case 1:
		if len(data) < i+4+2 {
			return "", 0, nil, errors.New("short socks udp ipv4")
		}
		host = net.IP(data[i : i+4]).String()
		i += 4
	case 3:
		if len(data) < i+1 {
			return "", 0, nil, errors.New("short socks udp domain")
		}
		l := int(data[i])
		i++
		if len(data) < i+l+2 {
			return "", 0, nil, errors.New("short socks udp domain body")
		}
		host = string(data[i : i+l])
		i += l
	case 4:
		if len(data) < i+16+2 {
			return "", 0, nil, errors.New("short socks udp ipv6")
		}
		host = net.IP(data[i : i+16]).String()
		i += 16
	default:
		return "", 0, nil, errors.New("unsupported socks udp address type")
	}
	port := binary.BigEndian.Uint16(data[i : i+2])
	i += 2
	return host, port, data[i:], nil
}

func (h *labHelper) forwardSocksUDP(relay *net.UDPConn, client *net.UDPAddr, datagram []byte) {
	if len(datagram) < 4 || datagram[0] != 0 || datagram[1] != 0 || datagram[2] != 0 {
		return
	}
	host, port, payload, err := parseSocksUDPAt(datagram, 3)
	if err != nil {
		return
	}
	if host == "2001:db8:abcd::42" && port == 14443 {
		reply := append([]byte(nil), datagram[:len(datagram)-len(payload)]...)
		reply = append(reply, "EXIT:"...)
		relay.WriteToUDP(append(reply, payload...), client)
		return
	}
	target, err := net.ResolveUDPAddr("udp4", net.JoinHostPort(host, strconv.Itoa(int(port))))
	if err != nil {
		return
	}
	upstream, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IP(h.externalIP.AsSlice()), Port: 0})
	if err != nil {
		return
	}
	defer upstream.Close()
	_ = upstream.SetDeadline(time.Now().Add(4 * time.Second))
	if _, err := upstream.WriteToUDP(payload, target); err != nil {
		return
	}
	buf := make([]byte, 65535)
	n, from, err := upstream.ReadFromUDP(buf)
	if err != nil {
		return
	}
	var header []byte
	if ip4 := from.IP.To4(); ip4 != nil {
		header = []byte{0, 0, 0, 1, ip4[0], ip4[1], ip4[2], ip4[3]}
	} else {
		ip6 := from.IP.To16()
		header = append([]byte{0, 0, 0, 4}, ip6...)
	}
	header = append(header, byte(from.Port>>8), byte(from.Port))
	out := append(header, buf[:n]...)
	_, _ = relay.WriteToUDP(out, client)
}

func (h *labHelper) serveControl(ln net.Listener) {
	for {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		go h.handleControl(conn)
	}
}

func (h *labHelper) handleControl(conn net.Conn) {
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
	var req labRequest
	if err := json.NewDecoder(bufio.NewReader(conn)).Decode(&req); err != nil {
		return
	}
	resp := labResponse{OK: true}
	switch req.Cmd {
	case "stats":
	case "reset":
		h.reset()
	case "dns":
		ip, err := netip.ParseAddr(req.Value)
		if err != nil || !ip.Is4() {
			resp.OK, resp.Error = false, "dns requires an IPv4 address"
		} else {
			h.setDNS(ip)
		}
	case "proxy":
		switch req.Value {
		case "down":
			h.stopProxy()
		case "up":
			if err := h.startProxy(); err != nil {
				resp.OK, resp.Error = false, err.Error()
			}
		default:
			resp.OK, resp.Error = false, "proxy requires up or down"
		}
	case "shutdown":
		h.once.Do(func() { close(h.shutdown) })
	default:
		resp.OK, resp.Error = false, "unknown command"
	}
	resp.Stats = h.snapshot()
	_ = json.NewEncoder(conn).Encode(resp)
}
