//go:build integration

// Вертикальный сценарий §3.1: ссылка → preview → commit → select → start →
// трафик через локальный прокси → stop → новый демон на том же data-dir →
// start. Реальный xray.exe (песочница p6real\data\core-components или
// BM_VERTICAL_XRAY); тестовый VLESS-сервер поднимается тем же бинарником,
// цель трафика — локальный HTTP-сервер (маркер), внешних запросов нет.
package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/client"
	"github.com/Blazeeers/bypass-manager/internal/component"
	"github.com/Blazeeers/bypass-manager/internal/protocol"
	"github.com/Blazeeers/bypass-manager/internal/supervisor"
)

const verticalMarker = "VERTICAL-OK"

// verticalXrayPath — путь к реальному xray.exe: BM_VERTICAL_XRAY либо
// песочница p6real; если файла нет — тест пропускается (CI без движка).
func verticalXrayPath(t *testing.T) string {
	t.Helper()
	path := os.Getenv("BM_VERTICAL_XRAY")
	if path == "" {
		path = `C:\Users\Egor Egorov\bypass-stand\p6real\data\core-components\xray.exe`
	}
	if _, err := os.Stat(path); err != nil {
		t.Skipf("нет xray.exe (%s): %v", path, err)
	}
	return path
}

func verticalFreePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	return port
}

// verticalStartXray запускает xray с конфигом через stdin (как component.Start,
// но без сверки хеша: бинарник тестовый/песочничный). Возвращает функцию
// остановки и канал ошибки выхода.
func verticalStartXray(t *testing.T, xrayPath string, cfg any) (*exec.Cmd, chan error) {
	t.Helper()
	payload, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(xrayPath, "run", "-c", "stdin:")
	cmd.Stdin = bytes.NewReader(payload)
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	errCh := make(chan error, 1)
	go func() { errCh <- cmd.Wait() }()
	return cmd, errCh
}

func verticalWaitPort(t *testing.T, port int, errCh chan error, what string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		conn, err := net.DialTimeout("tcp4", fmt.Sprintf("127.0.0.1:%d", port), 300*time.Millisecond)
		if err == nil {
			conn.Close()
			return
		}
		select {
		case e := <-errCh:
			t.Fatalf("%s: xray вышел до готовности: %v", what, e)
		default:
		}
		time.Sleep(150 * time.Millisecond)
	}
	t.Fatalf("%s: xray не открыл порт %d за 10с", what, port)
}

// verticalTestServer — тестовый VLESS-сервер (xray): inbound vless на
// свободном порту, freedom-выход (назначение приходит из CONNECT клиента).
func verticalTestServer(t *testing.T, xrayPath string) (string, int) {
	t.Helper()
	uuid := "11111111-2222-3333-4444-555555555555"
	port := verticalFreePort(t)
	cfg := map[string]any{
		"inbounds": []any{map[string]any{
			"listen": "127.0.0.1", "port": port, "protocol": "vless",
			"settings":     map[string]any{"clients": []any{map[string]any{"id": uuid}}, "decryption": "none"},
			"streamSettings": map[string]any{"network": "tcp", "security": "none"},
		}},
		// xray 26.11.9 freedom по умолчанию блокирует loopback-цели
		// (finalrule); тестовый сервер ходит на локальный mock — разрешаем явно.
		"outbounds": []any{map[string]any{
			"protocol": "freedom",
			"settings": map[string]any{"finalRules": []any{map[string]any{"action": "allow"}}},
		}},
		"log": map[string]any{"loglevel": "warning"},
	}
	cmd, errCh := verticalStartXray(t, xrayPath, cfg)
	t.Cleanup(func() { _ = cmd.Process.Kill(); <-errCh })
	verticalWaitPort(t, port, errCh, "vless-сервер")
	return uuid, port
}

// verticalExecutor — минимальный исполнитель сеанса для теста: запускает
// реальный xray как SOCKS-клиент к тестовому VLESS-серверу. Outbound берётся
// из импортированного узла (nodes.json приватного набора) — цепочка проверяет
// и содержимое импорта.
type verticalExecutor struct {
	xrayPath      string
	componentsDir string
	mu            sync.Mutex
	cmd           *exec.Cmd
	errCh         chan error
	listenAddr    string
	running       bool
	gen           int64
}

func (e *verticalExecutor) Start(ctx context.Context, cand ExecutorCandidate) (ExecutorStatus, error) {
	node, err := component.Load(e.componentsDir, cand.NodeID)
	if err != nil {
		return ExecutorStatus{}, err
	}
	var ob struct {
		Settings struct {
			VNext []struct {
				Address string `json:"address"`
				Port    int    `json:"port"`
				Users   []struct {
					ID string `json:"id"`
				} `json:"users"`
			} `json:"vnext"`
		} `json:"settings"`
	}
	if err := json.Unmarshal(node.Outbound, &ob); err != nil || len(ob.Settings.VNext) == 0 || len(ob.Settings.VNext[0].Users) == 0 {
		return ExecutorStatus{}, fmt.Errorf("узел %s нет vless-выхода", cand.NodeID)
	}
	server := ob.Settings.VNext[0]
	port := verticalFreePortForTest()
	cfg := map[string]any{
		"inbounds": []any{map[string]any{
			"listen": "127.0.0.1", "port": port, "protocol": "socks",
			"settings": map[string]any{"auth": "noauth", "udp": false},
		}},
		"outbounds": []any{map[string]any{
			"protocol": "vless",
			"settings": map[string]any{"vnext": []any{map[string]any{
				"address": server.Address, "port": server.Port,
				"users": []any{map[string]any{"id": server.Users[0].ID, "encryption": "none"}},
			}}},
			"streamSettings": map[string]any{"network": "tcp", "security": "none"},
		}},
		"log": map[string]any{"loglevel": "warning"},
	}
	cmd, errCh := verticalStartXrayRaw(e.xrayPath, cfg)
	verticalWaitPortRaw(port, errCh)
	e.mu.Lock()
	e.cmd, e.errCh = cmd, errCh
	e.listenAddr = fmt.Sprintf("127.0.0.1:%d", port)
	e.running = true
	e.gen = cand.Generation
	e.mu.Unlock()
	return ExecutorStatus{
		Running: true, Engine: "xray", Path: "verified", PathMeasuredAt: time.Now(),
		Generation: cand.Generation, ListenAddr: e.listenAddr, PID: cmd.Process.Pid,
	}, nil
}

func (e *verticalExecutor) Stop(ctx context.Context) (ExecutorStatus, error) {
	e.mu.Lock()
	cmd, errCh := e.cmd, e.errCh
	e.cmd, e.errCh = nil, nil
	e.running = false
	e.mu.Unlock()
	if cmd != nil {
		_ = cmd.Process.Kill()
		<-errCh
	}
	return ExecutorStatus{Engine: "xray"}, nil
}

func (e *verticalExecutor) Status() ExecutorStatus {
	e.mu.Lock()
	defer e.mu.Unlock()
	if !e.running {
		return ExecutorStatus{Engine: "xray"}
	}
	return ExecutorStatus{
		Running: true, Engine: "xray", Path: "verified", PathMeasuredAt: time.Now(),
		Generation: e.gen, ListenAddr: e.listenAddr,
	}
}

func verticalFreePortForTest() int {
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		panic(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	return port
}

func verticalStartXrayRaw(xrayPath string, cfg any) (*exec.Cmd, chan error) {
	payload, err := json.Marshal(cfg)
	if err != nil {
		panic(err)
	}
	cmd := exec.Command(xrayPath, "run", "-c", "stdin:")
	cmd.Stdin = bytes.NewReader(payload)
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		panic(err)
	}
	errCh := make(chan error, 1)
	go func() { errCh <- cmd.Wait() }()
	return cmd, errCh
}

func verticalWaitPortRaw(port int, errCh chan error) {
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		conn, err := net.DialTimeout("tcp4", fmt.Sprintf("127.0.0.1:%d", port), 300*time.Millisecond)
		if err == nil {
			conn.Close()
			return
		}
		select {
		case <-errCh:
			panic("xray вышел до готовности")
		default:
		}
		time.Sleep(150 * time.Millisecond)
	}
	panic("xray не открыл порт за 10с")
}

// verticalFakeSpawn — помощник надзора: готов сразу (как в интеграционных
// тестах демона). Kill разблокирует Wait — иначе перезапуск worker'а висит.
type verticalFakeHandle struct {
	ready    chan struct{}
	done     chan error
	killOnce sync.Once
}

func (h *verticalFakeHandle) Ready() <-chan struct{} { return h.ready }
func (h *verticalFakeHandle) Wait() error            { return <-h.done }
func (h *verticalFakeHandle) Kill() error {
	h.killOnce.Do(func() { h.done <- nil })
	return nil
}

func verticalFakeSpawn(context.Context) (supervisor.Handle, error) {
	h := &verticalFakeHandle{ready: make(chan struct{}), done: make(chan error, 1)}
	close(h.ready)
	return h, nil
}

// verticalSOCKSDialer — SOCKS5 CONNECT через прокси (без аутентификации).
func verticalSOCKSDialer(proxyAddr string) func(context.Context, string, string) (net.Conn, error) {
	return func(ctx context.Context, network, address string) (net.Conn, error) {
		conn, err := net.DialTimeout("tcp4", proxyAddr, 3*time.Second)
		if err != nil {
			return nil, err
		}
		deadline := time.Now().Add(10 * time.Second)
		_ = conn.SetDeadline(deadline)
		if _, err := conn.Write([]byte{5, 1, 0}); err != nil {
			conn.Close()
			return nil, err
		}
		if _, err := readFull(conn, 2); err != nil {
			conn.Close()
			return nil, err
		}
		host, portStr, err := net.SplitHostPort(address)
		if err != nil {
			conn.Close()
			return nil, err
		}
		var portNum int
		fmt.Sscanf(portStr, "%d", &portNum)
		// Цель — IPv4-литерал: atype=1 (домен ушёл бы в DNS-резолв движка).
		ip := net.ParseIP(host)
		if ip == nil || ip.To4() == nil {
			conn.Close()
			return nil, fmt.Errorf("socks5: тестовая цель должна быть IPv4: %s", host)
		}
		v4 := ip.To4()
		req := []byte{5, 1, 0, 1, v4[0], v4[1], v4[2], v4[3]}
		req = append(req, byte(portNum>>8), byte(portNum&0xff))
		if _, err := conn.Write(req); err != nil {
			conn.Close()
			return nil, err
		}
		head, err := readFull(conn, 4)
		if err != nil || head[1] != 0 {
			conn.Close()
			return nil, fmt.Errorf("socks5: ответ %v %v", head, err)
		}
		// Bound-адрес ответа: ATYP ответа (не запроса): 1=IPv4, 3=домен, 4=IPv6.
		switch head[3] {
		case 1:
			if _, err := readFull(conn, 6); err != nil {
				conn.Close()
				return nil, err
			}
		case 3:
			n, err := readFull(conn, 1)
			if err != nil {
				conn.Close()
				return nil, err
			}
			if _, err := readFull(conn, int(n[0])+2); err != nil {
				conn.Close()
				return nil, err
			}
		case 4:
			if _, err := readFull(conn, 18); err != nil {
				conn.Close()
				return nil, err
			}
		}
		_ = conn.SetDeadline(time.Time{})
		return conn, nil
	}
}

func readFull(conn net.Conn, n int) ([]byte, error) {
	buf := make([]byte, n)
	_, err := readFullInto(conn, buf)
	return buf, err
}

func readFullInto(conn net.Conn, buf []byte) (int, error) {
	total := 0
	for total < len(buf) {
		n, err := conn.Read(buf[total:])
		total += n
		if err != nil {
			return total, err
		}
	}
	return total, nil
}

// verticalCall — вызов метода с обязательным результатом.
func verticalCall(t *testing.T, c *client.Client, method string, params map[string]any) map[string]any {
	t.Helper()
	res, perr := c.Call(method, params)
	if perr != nil {
		t.Fatalf("%s: %v", method, perr)
	}
	return res
}

func verticalInt(v any) int {
	n, _ := v.(json.Number)
	i, _ := n.Int64()
	return int(i)
}

func verticalStateRev(t *testing.T, c *client.Client) int {
	t.Helper()
	st := verticalCall(t, c, "state.get", nil)
	return verticalInt(st["revision"])
}

func verticalWaitJob(t *testing.T, c *client.Client, jobID string) map[string]any {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		job := verticalCall(t, c, "jobs.get", map[string]any{"job_id": jobID})
		switch state, _ := job["state"].(string); state {
		case "succeeded":
			res, _ := job["result"].(map[string]any)
			if res == nil {
				res = map[string]any{}
			}
			return res
		case "failed", "cancelled":
			t.Fatalf("задание %s: state=%s error=%v", jobID, state, job["error"])
		}
		time.Sleep(150 * time.Millisecond)
	}
	t.Fatalf("задание %s не завершилось за 30с", jobID)
	return nil
}

// verticalTraffic — HTTP GET через SOCKS5 прокси на цель; возвращает тело.
func verticalTraffic(t *testing.T, proxyAddr, target string) string {
	t.Helper()
	tr := &http.Transport{
		DialContext:     verticalSOCKSDialer(proxyAddr),
		DisableKeepAlives: true,
	}
	client := &http.Client{Transport: tr, Timeout: 15 * time.Second}
	resp, err := client.Get(target)
	if err != nil {
		t.Fatalf("трафик через прокси %s: %v", target, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("трафик: HTTP %d", resp.StatusCode)
	}
	var buf bytes.Buffer
	buf.ReadFrom(resp.Body)
	return buf.String()
}

func TestVertical(t *testing.T) {
	xrayPath := verticalXrayPath(t)

	// Контрольная цель: локальный HTTP-сервер с маркером.
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, verticalMarker)
	}))
	defer mock.Close()
	mockAddr := mock.Listener.Addr().String()

	// Тестовый VLESS-сервер (реальный xray).
	uuid, serverPort := verticalTestServer(t, xrayPath)
	link := fmt.Sprintf("vless://%s@127.0.0.1:%d?encryption=none&security=none&type=tcp#vertical-test", uuid, serverPort)

	dataDir := t.TempDir()
	componentsDir := t.TempDir()

	startDaemon := func() (*Server, *verticalExecutor) {
		srv, err := NewServer(dataDir)
		if err != nil {
			t.Fatal(err)
		}
		srv.SetWorkerSpawn(verticalFakeSpawn)
		srv.SetComponentsDir(componentsDir)
		ex := &verticalExecutor{xrayPath: xrayPath, componentsDir: componentsDir}
		srv.SetSessionExecutor(ex)
		if err := srv.Start(); err != nil {
			t.Fatal(err)
		}
		return srv, ex
	}
	dialDaemon := func(t *testing.T) *client.Client {
		c, err := client.Dial(dataDir)
		if err != nil {
			t.Fatal(err)
		}
		if _, perr := c.Hello("vertical-test", "1.0", protocol.ChannelCommands, c.Token(dataDir)); perr != nil {
			t.Fatalf("hello: %v", perr)
		}
		return c
	}

	nodesPath := filepath.Join(componentsDir, "nodes.json")
	statePath := filepath.Join(dataDir, "state.json")

	// --- Экземпляр 1: полный цикл ---
	srv1, _ := startDaemon()
	c1 := dialDaemon(t)

	// Настройка профиля: режим + профиль.
	patch := verticalCall(t, c1, "settings.patch", map[string]any{
		"operation_id":        "vertical-setup",
		"expected_config_rev": 0,
		"patch": map[string]any{
			"mode":     "all",
			"profiles": []any{map[string]any{"id": "default", "name": "Default"}},
		},
	})
	rev := verticalInt(patch["config_rev"])

	// Шаг 1: preview — кандидат, файлы не изменены.
	nodesBefore := readVerticalFile(t, nodesPath)
	stateBefore := readVerticalFile(t, statePath)
	prev := verticalCall(t, c1, "connection.import.preview", map[string]any{"input": link})
	if added, _ := prev["added"].(json.Number); fmt.Sprint(added) != "1" {
		t.Fatalf("preview added=%v", prev["added"])
	}
	entries, _ := prev["entries"].([]any)
	if len(entries) == 0 {
		t.Fatal("preview: нет записей")
	}
	entry, _ := entries[0].(map[string]any)
	nodeID, _ := entry["id"].(string)
	if action, _ := entry["action"].(string); action != "add" {
		t.Fatalf("preview action=%v", entry["action"])
	}
	if readVerticalFile(t, nodesPath) != nodesBefore || readVerticalFile(t, statePath) != stateBefore {
		t.Fatal("preview изменил nodes.json/state.json")
	}
	t.Logf("preview: id=%s protocol=%v action=add", nodeID, entry["protocol"])

	// Шаг 2: commit — узел в nodes.json и каталоге; id стабилен.
	commit := verticalCall(t, c1, "connection.import.commit", map[string]any{
		"operation_id":        "vertical-commit",
		"expected_config_rev": prev["config_rev"],
		"input":               link,
		"digest":              prev["digest"],
	})
	jobRes := verticalWaitJob(t, c1, commit["job_id"].(string))
	if added, _ := jobRes["added"].(json.Number); fmt.Sprint(added) != "1" {
		t.Fatalf("commit added=%v", jobRes["added"])
	}
	nodesAfter := readVerticalFile(t, nodesPath)
	if nodesAfter == nodesBefore {
		t.Fatal("commit не записал nodes.json")
	}
	if _, err := os.Stat(statePath); err != nil {
		t.Fatalf("commit не создал state.json: %v", err)
	}
	catalog := verticalCall(t, c1, "connection.nodes", nil)
	catNodes, _ := catalog["nodes"].([]any)
	found := false
	for _, item := range catNodes {
		if obj, _ := item.(map[string]any); obj["id"] == nodeID {
			found = true
		}
	}
	if !found {
		t.Fatalf("узел %s не в каталоге: %v", nodeID, catalog["nodes"])
	}
	prev2 := verticalCall(t, c1, "connection.import.preview", map[string]any{"input": link})
	entries2, _ := prev2["entries"].([]any)
	entry2, _ := entries2[0].(map[string]any)
	if entry2["id"] != nodeID || entry2["action"] != "unchanged" {
		t.Fatalf("повторный preview: id=%v action=%v", entry2["id"], entry2["action"])
	}
	t.Logf("commit: узел %s в nodes.json и каталоге; повтор unchanged", nodeID)

	// Шаг 3: select — active_node изменился.
	catRev := verticalInt(catalog["catalog_rev"])
	rev = verticalInt(jobRes["config_rev"])
	sel := verticalCall(t, c1, "connection.select", map[string]any{
		"operation_id":        "vertical-select",
		"node_id":             nodeID,
		"expected_config_rev": rev,
		"catalog_rev":         catRev,
	})
	if sel["applied_node"] != nodeID {
		t.Fatalf("select applied=%v", sel["applied_node"])
	}
	rev = verticalInt(sel["config_rev"])

	// Профиль.
	prof := verticalCall(t, c1, "profiles.apply", map[string]any{
		"operation_id":        "vertical-profile",
		"profile_id":          "default",
		"expected_config_rev": rev,
	})
	rev = verticalInt(prof["config_rev"])

	// Шаг 4: start — сеанс, трафик через прокси, маршрут.
	start := verticalCall(t, c1, "connection.start", map[string]any{
		"operation_id":        "vertical-start-1",
		"expected_config_rev": rev,
	})
	if start["status"] != "running" {
		t.Fatalf("start status=%v", start["status"])
	}
	health := verticalCall(t, c1, "core.health", nil)
	exState, _ := health["executor"].(map[string]any)
	listen, _ := exState["listen"].(string)
	if listen == "" || exState["ready"] != true {
		t.Fatalf("health executor=%v", health["executor"])
	}
	routing := verticalCall(t, c1, "routing.state", nil)
	if routing["mode"] != "all" {
		t.Fatalf("routing mode=%v", routing["mode"])
	}
	body := verticalTraffic(t, listen, "http://"+mockAddr+"/probe")
	if body != verticalMarker {
		t.Fatalf("трафик: тело %q", body)
	}
	t.Logf("start: сеанс running, трафик через прокси %s → маркер получен", listen)

	// Шаг 5: stop — сеанс остановлен, порт закрыт.
	rev = verticalStateRev(t, c1)
	stop := verticalCall(t, c1, "connection.stop", map[string]any{
		"operation_id":        "vertical-stop-1",
		"expected_config_rev": rev,
	})
	if stop["status"] != "stopped" {
		t.Fatalf("stop status=%v", stop["status"])
	}
	if conn, err := net.DialTimeout("tcp4", listen, time.Second); err == nil {
		conn.Close()
		t.Fatal("порт исполнителя открыт после stop")
	}
	t.Cleanup(func() { srv1.Stop() })

	// Шаг 6: новый демон на том же data-dir — состояние на месте.
	srv1.Stop()
	srv2, _ := startDaemon()
	defer srv2.Stop()
	c2 := dialDaemon(t)
	if readVerticalFile(t, nodesPath) != nodesAfter {
		t.Fatal("nodes.json изменился после перезапуска")
	}
	st2 := verticalCall(t, c2, "state.get", nil)
	data2, _ := st2["data"].(map[string]any)
	if data2["active_node"] != nodeID || data2["applied_node"] != nodeID {
		t.Fatalf("после перезапуска active=%v applied=%v", data2["active_node"], data2["applied_node"])
	}
	if data2["mode"] != "all" {
		t.Fatalf("после перезапуска mode=%v", data2["mode"])
	}
	catalog2 := verticalCall(t, c2, "connection.nodes", nil)
	if catalog2["active_node"] != nodeID {
		t.Fatalf("каталог после перезапуска: %v", catalog2)
	}
	t.Logf("перезапуск: узел %s, active_node и настройки на месте", nodeID)

	// Шаг 7: start повторно — трафик снова через VPN.
	rev = verticalStateRev(t, c2)
	start2 := verticalCall(t, c2, "connection.start", map[string]any{
		"operation_id":        "vertical-start-2",
		"expected_config_rev": rev,
	})
	if start2["status"] != "running" {
		t.Fatalf("повторный start status=%v", start2["status"])
	}
	health2 := verticalCall(t, c2, "core.health", nil)
	exState2, _ := health2["executor"].(map[string]any)
	listen2, _ := exState2["listen"].(string)
	if listen2 == "" {
		t.Fatalf("health executor=%v", health2["executor"])
	}
	body2 := verticalTraffic(t, listen2, "http://"+mockAddr+"/probe")
	if body2 != verticalMarker {
		t.Fatalf("повторный трафик: тело %q", body2)
	}
	rev = verticalStateRev(t, c2)
	stop2 := verticalCall(t, c2, "connection.stop", map[string]any{
		"operation_id":        "vertical-stop-2",
		"expected_config_rev": rev,
	})
	if stop2["status"] != "stopped" {
		t.Fatalf("повторный stop status=%v", stop2["status"])
	}
	t.Log("PASS: вертикальный сценарий §3.1 пройден (preview→commit→select→start→трафик→stop→перезапуск→start→трафик)")
}

func readVerticalFile(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return ""
		}
		t.Fatal(err)
	}
	return string(raw)
}
