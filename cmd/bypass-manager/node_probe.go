package main

import (
	"context"
	"errors"
	"net"
	"strconv"
	"syscall"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/component"
	"github.com/Blazeeers/bypass-manager/internal/daemon"
)

// nodeProber реализует daemon.NodeProber: две раздельные проверки узла
// (§3.4). tcp — только TCP-connect до address:port (доступность порта);
// request — реальный запрос через временный одноузловой движок. Проверка
// не трогает текущую сессию: отдельный процесс движка, свободный локальный
// порт, без изменений active_node/applied_node. В Error — только классы:
// никогда адреса, порты, URL, имена узлов и сырой текст ошибок Go.

const (
	nodeProbeBudget    = 15 * time.Second // общий бюджет одной request-проверки
	nodeProbeDialTo    = 3 * time.Second
	nodeProbeReadyWait = 7 * time.Second
	nodeProbeReadyStep = 100 * time.Millisecond
)

type nodeProber struct {
	legacy, registry string
	managed          bool
}

func (p *nodeProber) CheckNode(ctx context.Context, node component.Node, kind string) daemon.NodeCheckResult {
	ctx, cancel := context.WithTimeout(ctx, nodeProbeBudget)
	defer cancel()
	switch kind {
	case "tcp":
		return p.checkTCP(ctx, node)
	case "request":
		return p.checkRequest(ctx, node)
	}
	return daemon.NodeCheckResult{Kind: kind, Error: "probe_failed"}
}

func (p *nodeProber) checkTCP(ctx context.Context, node component.Node) daemon.NodeCheckResult {
	res := daemon.NodeCheckResult{Kind: "tcp"}
	host, port, ok := node.Endpoint()
	if !ok {
		res.Error = "no_endpoint"
		return res
	}
	start := time.Now()
	conn, err := (&net.Dialer{Timeout: nodeProbeDialTo}).DialContext(ctx, "tcp", net.JoinHostPort(host, strconv.Itoa(port)))
	res.LatencyMS = time.Since(start).Milliseconds()
	if err != nil {
		res.Error = probeErrorClass(ctx, err)
		return res
	}
	_ = conn.Close()
	res.OK = true
	return res
}

func (p *nodeProber) checkRequest(ctx context.Context, node component.Node) daemon.NodeCheckResult {
	res := daemon.NodeCheckResult{Kind: "request"}
	dir, err := engineDir(p.legacy, p.registry, node.Engine, p.managed)
	if err != nil {
		res.Error = "engine_start_failed"
		return res
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		res.Error = "engine_start_failed"
		return res
	}
	port := l.Addr().(*net.TCPAddr).Port
	_ = l.Close()
	child, err := component.Start(dir, node.Engine, node.Config(port))
	if err != nil {
		res.Error = "engine_start_failed"
		return res
	}
	defer func() { _ = child.Stop() }()
	addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
	ready, died := waitSOCKSReady(ctx, child, addr)
	if !ready {
		if died {
			res.Error = "engine_start_failed"
		} else {
			res.Error = probeErrorClass(ctx, nil)
		}
		return res
	}
	start := time.Now()
	perr := node.ProbePath(ctx, addr)
	res.LatencyMS = time.Since(start).Milliseconds()
	if perr != nil {
		res.Error = probeErrorClass(ctx, perr)
		return res
	}
	res.OK = true
	return res
}

// waitSOCKSReady ждёт, пока SOCKS-порт откроется (опрос dial с шагом
// nodeProbeReadyStep, не дольше nodeProbeReadyWait), следя за ctx и живым
// ли процесс движка.
func waitSOCKSReady(ctx context.Context, child *component.Child, addr string) (ready, died bool) {
	deadline := time.NewTimer(nodeProbeReadyWait)
	defer deadline.Stop()
	step := time.NewTicker(nodeProbeReadyStep)
	defer step.Stop()
	for {
		c, err := net.DialTimeout("tcp", addr, nodeProbeDialTo)
		if err == nil {
			_ = c.Close()
			return true, false
		}
		if !child.Alive() {
			return false, true
		}
		select {
		case <-ctx.Done():
			return false, false
		case <-deadline.C:
			return false, false
		case <-step.C:
		}
	}
}

// probeErrorClass — класс ошибки проверки; никогда сырой текст.
func probeErrorClass(ctx context.Context, err error) string {
	if cerr := ctx.Err(); cerr != nil {
		if errors.Is(cerr, context.Canceled) {
			return "cancelled"
		}
		return "timeout"
	}
	if err == nil {
		return ""
	}
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) {
		return "dns"
	}
	if errors.Is(err, syscall.ECONNREFUSED) {
		return "refused"
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "timeout"
	}
	return "unreachable"
}
