//go:build windows && integration && components

package integration

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/labstat"
)

// TestSection6TunSteady — WILL RUN на одноразовой Windows VM с правами
// администратора и Wintun (локально BLOCKED: нет админа/TUN, менять
// маршруты рабочей машины нельзя). Реальный tun_split и tun_full через
// продукт (bypass-manager serve + helper + реальный движок xray/sing-box),
// с теми же §6 требованиями: разные режимы (split/full) и движки, сценарии
// idle/mixed/long, сэмплинг раз в sample (по умолчанию 5 с) по PID:
// ядро (daemon), helper (привилегированный helper продукта), движок и
// TUN-мост (sing-box), окна покоя одинаковой длины до и после нагрузки,
// рост RSS/handles/threads >10% (при значимой абсолютной дельте) — FAIL.
//
// ВАЖНО: нагрузка §6-TUN НЕ идентична стендовой `mixed` (tools/lab/bench):
// TCP — та же частота 10 соединений/с, но это короткие HTTP GET к цели
// стенда 203.0.113.20:80 (ответ-маркер X-BM-Lab-Exit: vpn / BM-LAB-VPN, без
// 16 КиБ тела); UDP — 50 датаграмм/с (интервал 20 мс) короткими
// нумерованными пакетами BM-S6-<n> вместо 60/с × 256 Б. Совпадают seed,
// сэмплинг (-sample 5 с), окна покоя, роли (daemon/helper/движок/мост) и
// пороги роста; частоты/размеры нагрузки отличаются и не выдаются за
// стендовые mixed-замеры.
//
// Запуск (disposable elevated VM, BM_COMPONENTS с xray.exe/sing-box.exe/wintun.dll):
//
//	$env:BM_SECTION6_TUN='1'; $env:BM_COMPONENTS='C:\components'
//	$env:BM_SECTION6_PRESET='steady'   # idle 600 с, mixed 900 с (TCP+UDP), long 3600 с
//	$env:BM_SECTION6_MODES='split,full'; $env:BM_SECTION6_ENGINES='xray,sing-box'
//	go test -v -count=1 -tags 'integration components' -run '^TestSection6TunSteady$' -timeout 5h ./tests/integration
//
// Короткая проверка механики: BM_SECTION6_PRESET=” (по умолчанию),
// BM_SECTION6_SCENARIOS='mixed', BM_SECTION6_SECONDS=60.
// Это НЕ заменяет существующий TestWindowsSplitLab; PASS здесь — только
// после реального прогона на VM, локально тест не выполнялся (WILL RUN).
func TestSection6TunSteady(t *testing.T) {
	if os.Getenv("BM_SECTION6_TUN") != "1" {
		t.Skip("WILL RUN: нужна одноразовая Windows VM с админом/Wintun; установите BM_SECTION6_TUN=1 и BM_COMPONENTS")
	}
	base := os.Getenv("BM_COMPONENTS")
	if !filepath.IsAbs(base) {
		t.Fatal("BM_COMPONENTS must be an absolute path")
	}
	for _, name := range []string{"xray.exe", "sing-box.exe", "wintun.dll"} {
		if st, err := os.Stat(filepath.Join(base, name)); err != nil || !st.Mode().IsRegular() {
			t.Fatalf("BM_COMPONENTS missing %s", name)
		}
	}
	if !labIsElevated(t) {
		t.Fatal("BM_SECTION6_TUN requires an elevated disposable Windows host (TUN/routes)")
	}
	// Клиент без proxy-переменных: обычные сокеты, трафик уходит в TUN.
	for _, k := range []string{"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "NO_PROXY", "http_proxy", "https_proxy", "all_proxy", "no_proxy"} {
		t.Setenv(k, "")
		_ = os.Unsetenv(k)
	}
	manager := buildManager(t)
	ctl := buildCtl(t)
	ctlPathForTests = ctl
	components := filepath.Dir(manager)
	for _, name := range []string{"xray.exe", "sing-box.exe", "wintun.dll"} {
		raw, err := os.ReadFile(filepath.Join(base, name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(components, name), raw, 0755); err != nil {
			t.Fatal(err)
		}
	}
	hostIP := labHostIP(t)
	journalPath := os.Getenv("BM_SECTION6_JOURNAL")
	if journalPath == "" {
		journalPath = filepath.Join(t.TempDir(), "section6-journal.jsonl")
	}
	vpn := newLabVRExit(t, hostIP, journalPath)
	defer vpn.close()
	direct := newLabDirectExit(t, hostIP, journalPath)
	defer direct.close()
	baseSnap := labSnapshotNow(t)

	outDir := os.Getenv("BM_SECTION6_OUT")
	if outDir == "" {
		outDir = t.TempDir()
	}
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		t.Fatal(err)
	}
	seed := int64(20261221)
	if v := os.Getenv("BM_SECTION6_SEED"); v != "" {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil {
			seed = n
		}
	}
	sample := 5 * time.Second
	rest := 60 * time.Second
	if v, err := strconv.Atoi(os.Getenv("BM_SECTION6_SAMPLE_SEC")); err == nil && v > 0 {
		sample = time.Duration(v) * time.Second
	}
	if v, err := strconv.Atoi(os.Getenv("BM_SECTION6_REST_SEC")); err == nil && v > 0 {
		rest = time.Duration(v) * time.Second
	}
	preset := os.Getenv("BM_SECTION6_PRESET")
	scenarios := []string{"mixed"}
	durations := map[string]time.Duration{}
	if preset == "steady" {
		scenarios = []string{"idle", "mixed", "long"}
		durations["idle"] = 600 * time.Second
		durations["mixed"] = 900 * time.Second
		durations["long"] = 3600 * time.Second
	} else {
		sec := 60
		if v, err := strconv.Atoi(os.Getenv("BM_SECTION6_SECONDS")); err == nil && v > 0 {
			sec = v
		}
		durations["idle"] = time.Duration(sec) * time.Second
		durations["mixed"] = time.Duration(sec) * time.Second
		durations["long"] = time.Duration(sec) * time.Second
	}
	if v := strings.TrimSpace(os.Getenv("BM_SECTION6_SCENARIOS")); v != "" {
		scenarios = nil
		for _, s := range strings.Split(v, ",") {
			if s = strings.TrimSpace(s); s != "" {
				scenarios = append(scenarios, s)
			}
		}
	}
	modes := []string{"split", "full"}
	if v := strings.TrimSpace(os.Getenv("BM_SECTION6_MODES")); v != "" {
		modes = splitList(v)
	}
	engines := splitList(strings.TrimSpace(os.Getenv("BM_SECTION6_ENGINES")))
	if len(engines) == 0 {
		engines = []string{"xray", "sing-box"}
	}

	for _, mode := range modes {
		mode := mode
		for _, engine := range engines {
			engine := engine
			for _, scenario := range scenarios {
				scenario := scenario
				dur := durations[scenario]
				if dur <= 0 {
					t.Fatalf("неизвестный сценарий %q", scenario)
				}
				t.Run(mode+"/"+engine+"/"+scenario, func(t *testing.T) {
					s6RunTunCase(t, ctl, manager, components, mode, engine, scenario, hostIP, vpn, direct, dur, sample, rest, seed, outDir)
				})
			}
		}
	}
	labAssertBaseline(t, baseSnap, "after section6", 20*time.Second)
	raw, _ := os.ReadFile(journalPath)
	t.Logf("SECTION6 journal (%s): %d байт", journalPath, len(raw))
}

func splitList(v string) []string {
	var out []string
	for _, s := range strings.Split(v, ",") {
		if s = strings.TrimSpace(s); s != "" {
			out = append(out, s)
		}
	}
	return out
}

type s6Sample struct {
	AtMs     int64   `json:"atMs"`
	CPUPct   float64 `json:"cpuPct"`
	RSSBytes uint64  `json:"rssBytes"`
	Handles  int     `json:"handles"`
	Threads  int     `json:"threads"`
}

type s6Growth struct {
	Role   string  `json:"role"`
	Metric string  `json:"metric"`
	First  float64 `json:"first"`
	Last   float64 `json:"last"`
	Abs    float64 `json:"abs"`
	Pct    float64 `json:"pct"`
	Pass   string  `json:"pass"`
}

type s6Check struct {
	Name     string `json:"name"`
	Target   string `json:"target"`
	Measured string `json:"measured"`
	Pass     string `json:"pass"`
}

type s6Report struct {
	Mode         string                `json:"mode"`
	Engine       string                `json:"engine"`
	Scenario     string                `json:"scenario"`
	Seed         int64                 `json:"seed"`
	SampleMs     int64                 `json:"sampleMs"`
	RestMs       int64                 `json:"restMs"`
	LoadMs       int64                 `json:"loadMs"`
	TotalMs      int64                 `json:"totalMs"`
	DaemonPID    int                   `json:"daemonPid"`
	HelperPID    int                   `json:"helperPid"`
	EnginePID    int                   `json:"enginePid"`
	BridgePID    int                   `json:"bridgePid"`
	Samples      map[string][]s6Sample `json:"samples"`
	Growth       []s6Growth            `json:"growth"`
	HTTPRequests int64                 `json:"httpRequests"`
	HTTPOK       int64                 `json:"httpOk"`
	HTTPBad      int64                 `json:"httpBad"`
	UDPRequests  int64                 `json:"udpRequests"`
	UDPOK        int64                 `json:"udpOk"`
	UDPBad       int64                 `json:"udpBad"`
	Checks       []s6Check             `json:"checks"`
	JSONPath     string                `json:"jsonPath,omitempty"`
}

type s6Role struct {
	name    string
	pid     int
	prev    labstat.Counter
	have    bool
	samples []s6Sample
}

func s6RunTunCase(t *testing.T, ctl, manager, components, mode, engine, scenario, hostIP string, vpn *labVRExit, direct *labDirectExit, dur, sample, rest time.Duration, seed int64, outDir string) {
	t.Helper()
	label := mode + "/" + engine + "/" + scenario
	labWriteNode(t, components, engine, hostIP, vpn.port(), false)
	dataDir := t.TempDir()
	d := labStartDaemon(t, manager, components, dataDir)
	defer labCloseDaemon(d)
	capture := "tun_split"
	if mode == "full" {
		capture = "tun_full"
	} else if mode != "split" {
		t.Fatalf("unknown mode %q", mode)
	}
	rev := labConfigureCapture(t, ctl, dataDir, capture)
	rev, _ = labStartSession(t, ctl, dataDir, rev, "s6-"+mode+"-"+engine+"-"+scenario+"-start")
	// Готовность TUN mode-aware: split — bypass-tun-<4hex> + IPv4 и IPv6;
	// full на Windows — bypass-tun-<12 hex> и только IPv4 198.18.0.1/30
	// (FullBridgeConfig); общий labWaitTun ждёт split-имя/оба адреса.
	labWaitTunForMode(t, mode, true, 15*time.Second)
	ex := labExecutor(ctl, dataDir)
	if ex == nil || ex["tun"] != true || ex["engine"] != engine {
		t.Fatalf("%s: исполнитель не подтвердил TUN: %v", label, ex)
	}
	helperPID, enginePID := labCheckSessionProcesses(t, engine, d.cmd.Process.Pid, label)
	procs := labProcs(t)
	bridges := labBridgePIDs(procs, labHelperPIDs(procs))
	bridgePID := 0
	if len(bridges) == 1 {
		bridgePID = bridges[0]
	}
	t.Logf("%s: daemonPID=%d helperPID=%d enginePID=%d bridgePID=%d listen=%v", label, d.cmd.Process.Pid, helperPID, enginePID, bridgePID, ex["listen"])

	roles := []*s6Role{
		{name: "core", pid: d.cmd.Process.Pid},
		{name: "helper", pid: helperPID},
		{name: "engine", pid: enginePID},
		{name: "bridge", pid: bridgePID},
	}
	for _, r := range roles {
		if r.pid > 0 {
			if c, err := labstat.Read(r.pid); err == nil {
				r.prev, r.have = c, true
			}
		}
	}
	t0 := time.Now()
	tick := func() {
		atMs := time.Since(t0).Milliseconds()
		for _, r := range roles {
			if r.pid <= 0 {
				continue
			}
			c, err := labstat.Read(r.pid)
			if err != nil {
				continue
			}
			var dlt labstat.Delta
			if r.have {
				dlt = labstat.Diff(r.prev, c)
			}
			r.prev, r.have = c, true
			r.samples = append(r.samples, s6Sample{AtMs: atMs, CPUPct: dlt.CPUPct, RSSBytes: c.RSSBytes, Handles: c.Handles, Threads: c.Threads})
		}
	}
	stopSampler := make(chan struct{})
	samplerDone := make(chan struct{})
	go func() {
		defer close(samplerDone)
		tk := time.NewTicker(sample)
		defer tk.Stop()
		for {
			select {
			case <-stopSampler:
				tick()
				return
			case <-tk.C:
				tick()
			}
		}
	}()

	// Нагрузка: обычные сокеты без proxy-переменных; в split/full трафик к
	// 203.0.113.20 уходит через TUN и должен вернуться с маркера VPN-выхода.
	// НЕ идентична стендовой mixed: TCP 10/с — короткие HTTP GET (без 16 КиБ
	// тела, маркер BM-LAB-VPN), UDP 50/с — короткие BM-S6-<n> вместо 60/с ×
	// 256 Б; seed/сэмплинг/окна/пороги совпадают (см. шапку файла).
	var httpReq, httpOK, httpBad, udpReq, udpOK, udpBad atomic.Int64
	httpClient := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
	udpAddr := net.JoinHostPort(labTargetB, "19120")
	httpURL := "http://" + labTargetB + "/"
	loadMixed := func(d time.Duration) {
		stop := make(chan struct{})
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			seq := 0
			interval := 100 * time.Millisecond // 10 TCP-соединений/с
			for {
				select {
				case <-stop:
					return
				default:
				}
				seq++
				httpReq.Add(1)
				resp, err := httpClient.Get(httpURL)
				if err != nil {
					httpBad.Add(1)
					t.Logf("%s HTTP err: %v", label, err)
				} else {
					body, _ := io.ReadAll(io.LimitReader(resp.Body, 256))
					resp.Body.Close()
					if resp.StatusCode == http.StatusOK && resp.Header.Get("X-BM-Lab-Exit") == "vpn" && strings.Contains(string(body), "BM-LAB-VPN") {
						httpOK.Add(1)
					} else {
						httpBad.Add(1)
						t.Logf("%s HTTP bad: code=%d exit=%q body=%q", label, resp.StatusCode, resp.Header.Get("X-BM-Lab-Exit"), body)
					}
				}
				select {
				case <-stop:
					return
				case <-time.After(interval):
				}
			}
		}()
		go func() {
			defer wg.Done()
			seq := 0
			interval := 20 * time.Millisecond // 50 UDP-датаграмм/с
			for {
				select {
				case <-stop:
					return
				default:
				}
				seq++
				udpReq.Add(1)
				conn, err := net.DialTimeout("udp4", udpAddr, 2*time.Second)
				if err != nil {
					udpBad.Add(1)
					t.Logf("%s UDP dial err: %v", label, err)
				} else {
					payload := fmt.Sprintf("BM-S6-%d", seq)
					_ = conn.SetDeadline(time.Now().Add(2 * time.Second))
					_, werr := conn.Write([]byte(payload))
					if werr != nil {
						udpBad.Add(1)
					} else {
						buf := make([]byte, 2048)
						n, rerr := conn.Read(buf)
						if rerr == nil && string(buf[:n]) == "BM-LAB-VPN:"+payload {
							udpOK.Add(1)
						} else {
							udpBad.Add(1)
							if rerr != nil {
								t.Logf("%s UDP err: %v", label, rerr)
							} else {
								t.Logf("%s UDP bad reply: %q", label, string(buf[:n]))
							}
						}
					}
					conn.Close()
				}
				select {
				case <-stop:
					return
				case <-time.After(interval):
				}
			}
		}()
		time.Sleep(d)
		close(stop)
		wg.Wait()
	}

	restEff := rest
	if restEff > dur/2 {
		restEff = dur / 2
	}
	if restEff < 3*sample {
		restEff = 3 * sample
	}
	// Окно сравнения «начало» — покой до нагрузки после прогрева TUN.
	time.Sleep(restEff)
	if scenario == "idle" {
		time.Sleep(dur)
	} else {
		if scenario == "long" {
			remaining := dur
			for remaining > 0 {
				chunk := 60 * time.Second
				if chunk > remaining {
					chunk = remaining
				}
				loadMixed(chunk)
				remaining -= chunk
				if remaining > 5*time.Second {
					time.Sleep(5 * time.Second)
					remaining -= 5 * time.Second
				}
			}
		} else {
			loadMixed(dur)
		}
	}
	// Покой после нагрузки.
	time.Sleep(restEff)
	close(stopSampler)
	<-samplerDone
	total := time.Since(t0)

	rep := &s6Report{
		Mode: mode, Engine: engine, Scenario: scenario, Seed: seed,
		SampleMs: sample.Milliseconds(), RestMs: restEff.Milliseconds(), LoadMs: dur.Milliseconds(), TotalMs: total.Milliseconds(),
		DaemonPID: d.cmd.Process.Pid, HelperPID: helperPID, EnginePID: enginePID, BridgePID: bridgePID,
		Samples: map[string][]s6Sample{}, HTTPRequests: httpReq.Load(), HTTPOK: httpOK.Load(), HTTPBad: httpBad.Load(),
		UDPRequests: udpReq.Load(), UDPOK: udpOK.Load(), UDPBad: udpBad.Load(),
	}
	for _, r := range roles {
		rep.Samples[r.name] = r.samples
	}
	// Окна сравнения: [0..restEff] и [total-restEff..total].
	winA0, winA1 := int64(0), restEff.Milliseconds()
	winB0, winB1 := total.Milliseconds()-restEff.Milliseconds(), total.Milliseconds()
	check := func(name, target, measured string, ok bool) {
		p := "нет"
		if ok {
			p = "да"
		}
		rep.Checks = append(rep.Checks, s6Check{name, target, measured, p})
		t.Logf("%s CHECK %s [%s]: %s -> %s", label, name, p, measured, target)
	}
	for _, r := range roles {
		if len(r.samples) == 0 {
			if r.name == "bridge" && r.pid == 0 {
				check("роль "+r.name, "PID есть", "PID не найден (пропуск)", true)
			} else {
				check("роль "+r.name, "сэмплы есть", fmt.Sprintf("pid=%d сэмплов=0", r.pid), false)
			}
			continue
		}
		window := func(from, to int64) []s6Sample {
			var out []s6Sample
			for _, s := range r.samples {
				if s.AtMs >= from && s.AtMs <= to {
					out = append(out, s)
				}
			}
			return out
		}
		a, b := window(winA0, winA1), window(winB0, winB1)
		med := func(v []float64) float64 {
			if len(v) == 0 {
				return 0
			}
			for i := 1; i < len(v); i++ {
				for j := i; j > 0 && v[j] < v[j-1]; j-- {
					v[j], v[j-1] = v[j-1], v[j]
				}
			}
			return v[len(v)/2]
		}
		vals := func(ss []s6Sample, f func(s6Sample) float64) []float64 {
			out := make([]float64, 0, len(ss))
			for _, s := range ss {
				out = append(out, f(s))
			}
			return out
		}
		growth := func(metric string, f func(s6Sample) float64, floor float64) {
			g := s6Growth{Role: r.name, Metric: metric}
			if len(a) == 0 || len(b) == 0 {
				g.Pass = "нет"
				rep.Growth = append(rep.Growth, g)
				check(fmt.Sprintf("рост %s/%s", r.name, metric), "окна непусты", fmt.Sprintf("начало=%d конец=%d", len(a), len(b)), false)
				return
			}
			g.First, g.Last = med(vals(a, f)), med(vals(b, f))
			g.Abs = g.Last - g.First
			if g.First > 0 {
				g.Pct = g.Abs / g.First * 100
			} else if g.Last > 0 {
				g.Pct = 100
			}
			ok := g.Pct <= 10 || g.Abs <= floor
			g.Pass = "нет"
			if ok {
				g.Pass = "да"
			}
			rep.Growth = append(rep.Growth, g)
			check(fmt.Sprintf("рост %s/%s ≤ +10%% (пол %.0f)", r.name, metric, floor), "≤ +10%",
				fmt.Sprintf("%.2f → %.2f; Δ %+.2f (%+.1f%%)", g.First, g.Last, g.Abs, g.Pct), ok)
		}
		growth("RSS МиБ", func(s s6Sample) float64 { return float64(s.RSSBytes) / 1048576 }, 1.0)
		growth("handles", func(s s6Sample) float64 { return float64(s.Handles) }, 8)
		growth("threads", func(s s6Sample) float64 { return float64(s.Threads) }, 2)
	}
	if scenario == "idle" {
		check("простой без трафика", "HTTP=0 UDP=0", fmt.Sprintf("http=%d udp=%d", rep.HTTPRequests, rep.UDPRequests), rep.HTTPRequests == 0 && rep.UDPRequests == 0)
	} else {
		check("TCP через TUN (HTTP к VPN-выходу)", "ok>0, bad=0", fmt.Sprintf("req=%d ok=%d bad=%d", rep.HTTPRequests, rep.HTTPOK, rep.HTTPBad), rep.HTTPOK > 0 && rep.HTTPBad == 0)
		check("UDP через TUN (нумерованные датаграммы)", "ok>0, потери ≤2%", fmt.Sprintf("req=%d ok=%d bad=%d", rep.UDPRequests, rep.UDPOK, rep.UDPBad), rep.UDPOK > 0 && rep.UDPBad*50 <= rep.UDPRequests)
	}
	exEnd := labExecutor(ctl, dataDir)
	check("исполнитель и TUN живы в конце", "Running/verified, tun=true", fmt.Sprintf("executor=%v", exEnd), exEnd != nil && exEnd["tun"] == true && exEnd["engine"] == engine)
	// Сохранение артефакта и останов.
	file := filepath.Join(outDir, "section6-tun-"+mode+"-"+engine+"-"+scenario+".json")
	if raw, err := json.MarshalIndent(rep, "", "  "); err == nil {
		if werr := os.WriteFile(file, raw, 0o600); werr == nil {
			rep.JSONPath = file
			t.Logf("%s JSON: %s", label, file)
		}
	}
	labStopSession(t, ctl, dataDir, rev, "s6-"+mode+"-"+engine+"-"+scenario+"-stop")
	labWaitTun(t, false, 15*time.Second)
	failed := 0
	for _, c := range rep.Checks {
		if c.Pass == "нет" {
			failed++
		}
	}
	if failed > 0 {
		t.Errorf("%s: провалено проверок: %d", label, failed)
	}
}
