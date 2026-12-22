//go:build system && (linux || windows)

package system

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/client"
	"github.com/Blazeeers/bypass-manager/internal/migration"
	"github.com/Blazeeers/bypass-manager/internal/protocol"
)

type object = map[string]any

type lab struct {
	t        *testing.T
	bin, dir string
}

func (l lab) exe(name string) string {
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	return filepath.Join(l.bin, "bypass-"+name)
}

func (l lab) launch(name string) (*exec.Cmd, *client.Client) {
	t := l.t
	start := time.Now()
	cmd := exec.Command(l.exe(name), "serve", "-data-dir", l.dir)
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if cmd.ProcessState == nil {
			cmd.Process.Kill()
			cmd.Wait()
		}
	})
	dir := l.dir
	if name == "updater" {
		dir = filepath.Join(dir, "updater")
	}
	for time.Since(start) < 15*time.Second {
		time.Sleep(30 * time.Millisecond)
		c, err := client.Dial(dir)
		if err != nil {
			continue
		}
		c.SetDeadline(time.Now().Add(2 * time.Second))
		if name == "manager" {
			if _, e := c.Hello("system", "1", "commands", c.Token(dir)); e != nil {
				c.Close()
				continue
			}
			h, e := c.Call("core.health", nil)
			if e != nil || h["status"] != "ok" {
				c.Close()
				continue
			}
		} else {
			if _, e := c.Call("updater.hello", object{"client": "system", "client_version": "1", "api_versions": []int{1}, "channel": "commands", "required": []string{}, "token": c.Token(dir)}); e != nil {
				c.Close()
				continue
			}
		}
		t.Cleanup(func() { c.Close() })
		t.Logf("%s ready pid=%d elapsed=%v", name, cmd.Process.Pid, time.Since(start))
		return cmd, c
	}
	t.Fatalf("%s readiness timeout", name)
	return nil, nil
}

func crash(t *testing.T, cmd *exec.Cmd) {
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err == nil {
		t.Fatal("expected abnormal exit")
	}
}

func (l lab) call(c *client.Client, m string, p object) object {
	l.t.Helper()
	c.SetDeadline(time.Now().Add(12 * time.Second))
	r, e := c.Call(m, p)
	if e != nil {
		l.t.Fatalf("%s: %v", m, e.Kind)
	}
	return r
}

// Read only the test daemon and its immediate children. No process names
// or PID values supplied by the RPC service are used for process control.
// observe повторяет замер на транзиентном состоянии: после restart/отказа
// worker'а старый процесс может временно оставаться в списке дочерних
// процессов демона; повтор ждёт его исчезновения.
func observe(t *testing.T, pid int) (worker, rss, handles int) {
	var lastErr error
	for attempt := 0; attempt < 10; attempt++ {
		w, r, h, err := observeOnce(pid)
		if err == nil {
			return w, r, h
		}
		lastErr = err
		time.Sleep(200 * time.Millisecond)
	}
	t.Fatal(lastErr)
	return 0, 0, 0
}

func observeOnce(pid int) (worker, rss, handles int, err error) {
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	if runtime.GOOS == "windows" {
		// Дочерний процесс роли engine (исполнитель сеанса) не является worker:
		// исключается по командной строке, PID из RPC не используется.
		script := fmt.Sprintf("$ErrorActionPreference='Stop'; $p=Get-Process -Id %d; $w=@(Get-CimInstance Win32_Process -Filter 'ParentProcessId=%d' | Where-Object { $_.CommandLine -notmatch 'engine' }); if($w.Count -gt 1){exit 2}; $child=0; if($w.Count){$child=$w[0].ProcessId}; Write-Output \"$child $($p.WorkingSet64) $($p.HandleCount)\"", pid, pid)
		out, err := exec.CommandContext(ctx, "powershell.exe", "-NoProfile", "-NonInteractive", "-Command", script).Output()
		if err != nil {
			return 0, 0, 0, err
		}
		if _, err = fmt.Sscan(string(out), &worker, &rss, &handles); err != nil {
			return 0, 0, 0, err
		}
		return worker, rss, handles, nil
	}
	base := fmt.Sprintf("/proc/%d", pid)
	entries, err := os.ReadDir(base + "/fd")
	if err != nil {
		return 0, 0, 0, err
	}
	handles = len(entries)
	stats, err := os.ReadFile(base + "/statm")
	if err != nil {
		return 0, 0, 0, err
	}
	var pages int
	if _, err = fmt.Sscan(string(stats), &pages, &rss); err != nil {
		return 0, 0, 0, err
	}
	rss *= os.Getpagesize()
	files, err := filepath.Glob("/proc/[0-9]*/stat")
	if err != nil || len(files) == 0 {
		return 0, 0, 0, errors.New("cannot read process tree")
	}
	for _, file := range files {
		b, err := os.ReadFile(file)
		if err != nil {
			continue
		}
		line := string(b)
		end := strings.LastIndexByte(line, ')')
		if end < 0 {
			continue
		}
		fields := strings.Fields(line[end+1:])
		if len(fields) < 2 || fields[1] != strconv.Itoa(pid) || fields[0] == "Z" {
			continue
		}
		// Дочерний процесс роли engine (исполнитель сеанса) не является worker.
		if cmd, cerr := os.ReadFile("/proc/" + filepath.Base(filepath.Dir(file)) + "/cmdline"); cerr == nil && strings.Contains(string(cmd), "engine") {
			continue
		}
		if worker != 0 {
			return 0, 0, 0, errors.New("unexpected additional worker")
		}
		worker, err = strconv.Atoi(filepath.Base(filepath.Dir(file)))
		if err != nil {
			return 0, 0, 0, err
		}
	}
	return worker, rss, handles, nil
}

func TestHosted(t *testing.T) {
	bin := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	build := exec.CommandContext(ctx, "go", "build", "-o", bin+string(os.PathSeparator), "./cmd/bypass-manager", "./cmd/bypass-ctl", "./cmd/bypass-updater")
	build.Dir = "../.."
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	for _, tc := range []struct {
		name string
		run  func(lab)
	}{{"Lifecycle", lifecycle}, {"Recovery", recovery}, {"Updater", updater}, {"Load", load}, {"Resilience", resilience}} {
		t.Run(tc.name, func(t *testing.T) { tc.run(lab{t, bin, t.TempDir()}) })
	}
}

// resilience — F6-01: отказ worker (надзор заменяет), гонка команд
// (сериализация, одна ревизия), устаревший клиент (API_INCOMPATIBLE).
// Наблюдение независимое: PID worker'а — через ОС, не из ответов сервера.
func resilience(l lab) {
	t := l.t
	cmd, c := l.launch("manager")
	first, _, _ := observe(t, cmd.Process.Pid)
	if first <= 0 {
		t.Fatal("missing worker")
	}
	// Отказ worker: убиваем процесс worker'а напрямую (через ОС).
	p, err := os.FindProcess(first)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Kill(); err != nil {
		t.Fatal(err)
	}
	// Надзор заменяет worker: новый PID и готовность ядра.
	deadline := time.Now().Add(10 * time.Second)
	second := 0
	ready := false
	for time.Now().Before(deadline) {
		time.Sleep(100 * time.Millisecond)
		second, _, _ = observe(t, cmd.Process.Pid)
		if second > 0 && second != first && l.call(c, "core.health", nil)["status"] == "ok" {
			ready = true
			break
		}
	}
	if !ready {
		t.Fatalf("отказ worker не привёл к замене: %d -> %d", first, second)
	}
	t.Logf("worker failure: PID %d -> %d (supervisor restart)", first, second)
	// Гонка команд: два клиента, конкурентные патчи одной ревизии.
	c2, err := client.Dial(l.dir)
	if err != nil {
		t.Fatal(err)
	}
	defer c2.Close()
	c2.SetDeadline(time.Now().Add(12 * time.Second))
	if _, e := c2.Hello("system-race", "1", "commands", c2.Token(l.dir)); e != nil {
		t.Fatal(e)
	}
	var wg sync.WaitGroup
	errs := make([]*protocol.Error, 2)
	patches := []object{
		{"operation_id": "race-1", "expected_config_rev": 0, "patch": object{"mode": "all"}},
		{"operation_id": "race-2", "expected_config_rev": 0, "patch": object{"mode": "blocked"}},
	}
	clients := []*client.Client{c, c2}
	for i := range 2 {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			clients[i].SetDeadline(time.Now().Add(12 * time.Second))
			_, errs[i] = clients[i].Call("settings.patch", patches[i])
		}(i)
	}
	wg.Wait()
	wins, stale := 0, 0
	for i := range 2 {
		if errs[i] == nil {
			wins++
		} else if errs[i].Kind == protocol.KindStaleRevision {
			stale++
		}
	}
	if wins != 1 || stale != 1 {
		t.Fatalf("гонка команд: wins=%d stale=%d errs=%v", wins, stale, errs)
	}
	// Устаревший клиент: несовместимая версия API — API_INCOMPATIBLE.
	c3, err := client.Dial(l.dir)
	if err != nil {
		t.Fatal(err)
	}
	defer c3.Close()
	c3.SetDeadline(time.Now().Add(5 * time.Second))
	if _, e := c3.Call("core.hello", object{
		"client": "old", "client_version": "0.1",
		"api_versions": []any{json.Number("999")},
		"required":     []any{}, "channel": "commands", "token": c3.Token(l.dir),
	}); e == nil || e.Kind != protocol.KindAPIIncompatible {
		t.Fatalf("устаревший клиент = %v, хотим API_INCOMPATIBLE", e)
	}
}

func lifecycle(l lab) {
	t := l.t
	cmd, c := l.launch("manager")
	old, _, _ := observe(t, cmd.Process.Pid)
	if old <= 0 {
		t.Fatal("missing worker")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, l.exe("ctl"), "status", "-data-dir", l.dir).Output()
	var status struct{ Health struct{ Status string } }
	if err != nil || json.Unmarshal(out, &status) != nil || status.Health.Status != "ok" {
		t.Fatal("CLI status failed", err)
	}
	duplicate := exec.CommandContext(ctx, l.exe("manager"), "serve", "-data-dir", l.dir)
	if err := duplicate.Run(); err == nil || ctx.Err() != nil || duplicate.ProcessState == nil || duplicate.ProcessState.ExitCode() != 1 {
		t.Fatal("duplicate profile lock", err)
	}
	// DS4-01: запуск сеанса требует настроенного профиля (режим, активный
	// профиль, каталог и выбранный узел). R04: неполный узел (без адреса)
	// отклоняется при старте — адрес задаётся через catalog.update.
	// Ревизии: patch -> 1, apply -> 2, catalog.update -> 3,
	// select -> 4, start -> starting(5) -> running(6), restart -> running(8).
	l.call(c, "settings.patch", object{
		"operation_id": "seed-settings",
		"patch": object{
			"mode":     "all",
			"profiles": []any{object{"id": "default", "name": "Default"}},
			"catalog":  object{"rev": 1, "nodes": []any{object{"id": "node-a", "name": "Node A"}}},
		},
		"expected_config_rev": 0,
	})
	l.call(c, "profiles.apply", object{"operation_id": "seed-profile", "profile_id": "default", "expected_config_rev": 1})
	srcPath := filepath.Join(l.dir, "catalog-src.json")
	point := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) }))
	defer point.Close()
	if err := os.WriteFile(srcPath, []byte(fmt.Sprintf(`{"rev":2,"nodes":[{"id":"node-a","name":"Node A","endpoint":"%s"}]}`, point.Listener.Addr())), 0o600); err != nil {
		t.Fatal(err)
	}
	upd := l.call(c, "catalog.update", object{
		"operation_id": "seed-endpoint", "expected_config_rev": 2, "source": srcPath,
	})
	jobID, _ := upd["job_id"].(string)
	for i := 0; i < 100; i++ {
		j := l.call(c, "jobs.get", object{"job_id": jobID})
		if st, _ := j["state"].(string); st == "succeeded" || st == "failed" {
			if st != "succeeded" {
				t.Fatal("seed catalog.update:", j)
			}
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	l.call(c, "connection.select", object{"operation_id": "seed-node", "node_id": "node-a", "expected_config_rev": 3, "catalog_rev": 2})
	l.call(c, "connection.start", object{"operation_id": "start", "expected_config_rev": 4})
	l.call(c, "connection.restart", object{"operation_id": "restart", "expected_config_rev": 6})
	next, _, _ := observe(t, cmd.Process.Pid)
	if next <= 0 || old == next || l.call(c, "core.health", nil)["status"] != "ok" {
		t.Fatal("worker replacement not confirmed")
	}
	l.call(c, "panic.disable_all", object{"operation_id": "halt"})
	time.Sleep(400 * time.Millisecond)
	final, _, _ := observe(t, cmd.Process.Pid)
	if final != 0 || l.call(c, "core.health", nil)["status"] != "degraded" {
		t.Fatal("worker still running")
	}
	t.Logf("worker PID %d -> %d -> stopped", old, next)
}

func recovery(l lab) {
	t := l.t
	legacy := object{"theme": "dark", "refilter": true}
	converted := migration.ApplyIdempotent(legacy, false)
	if converted["theme_mode"] != "dark" || converted["blocked_list_enabled"] != true || legacy["theme"] != "dark" {
		t.Fatal("fixture migration")
	}
	cmd, c := l.launch("manager")
	p := object{"operation_id": "persist", "expected_config_rev": 0, "patch": object{"mode": "all", "api_key": "temporary-marker"}}
	l.call(c, "settings.patch", p)
	l.call(c, "core.prepare_update", object{"transaction_id": "a"})
	crash(t, cmd)
	_, c = l.launch("manager")
	l.call(c, "settings.patch", p)
	state := l.call(c, "state.get", nil)
	b, _ := json.Marshal(state)
	if fmt.Sprint(state["revision"]) != "2" || !bytes.Contains(b, []byte(`"mode":"all"`)) || bytes.Contains(b, []byte("temporary-marker")) {
		t.Fatal("recovery, replay or masking failed")
	}
	l.call(c, "core.commit_update", object{"transaction_id": "a"})
	l.call(c, "core.prepare_update", object{"transaction_id": "b"})
	l.call(c, "core.abort_update", object{"transaction_id": "b"})
}

func updater(l lab) {
	t := l.t
	cmd, u := l.launch("updater")
	l.call(u, "updater.policy.set", object{"policy": object{"mode": "auto", "interval_hours": 8}})
	if _, e := u.Call("state.get", nil); e == nil || e.Kind != "METHOD_NOT_FOUND" {
		t.Fatal("service isolation")
	}
	m, _ := l.launch("manager")
	crash(t, m)
	l.call(u, "updater.status", nil)
	crash(t, cmd)
	_, u = l.launch("updater")
	p := l.call(u, "updater.policy.get", nil)
	if p["mode"] != "auto" || fmt.Sprint(p["interval_hours"]) != "8" {
		t.Fatal("policy lost")
	}
	if l.call(u, "updater.check", nil)["checked"] != false {
		t.Fatal("missing metadata accepted")
	}
}

// settle ждёт выхода на плато: два замера observe подряд с паузой 300 мс
// расходятся не больше чем на 2 хендла. HandleCount включает хендлы потоков
// Go-рантайма, которые рантайм лениво добавляет под нагрузкой, поэтому после
// нагрузки рост затухает не мгновенно. Попыток — до 12.
func settle(t *testing.T, pid int) (rss, handles int) {
	t.Helper()
	_, rss, handles = observe(t, pid)
	for attempt := 0; attempt < 12; attempt++ {
		time.Sleep(300 * time.Millisecond)
		_, r, again := observe(t, pid)
		if again <= handles+2 {
			if again > handles {
				handles = again
			}
			return r, handles
		}
		rss, handles = r, again
	}
	return rss, handles
}

// healthBrief — минимальный срез ответа core.health для сообщения о сбое.
func healthBrief(resp object) string {
	return fmt.Sprintf("status=%v readiness=%v session=%v", resp["status"], resp["readiness"], resp["session"])
}

func load(l lab) {
	t := l.t
	cmd, c := l.launch("manager")
	pid := cmd.Process.Pid
	_, rss0, h0 := observe(t, pid)
	t.Logf("before warmup RSS_bytes=%d handles_or_fds=%d", rss0, h0)
	// Прогрев: набор потоков рантайма под нагрузкой растёт плавно (HandleCount
	// включает хендлы потоков) и добавляется не мгновенно. Греем не меньше 10 с
	// раундами по 500 вызовов, затем ждём схлопывания: baseline и warm
	// снимаются после выхода на плато (два схлопнутых замера подряд в пределах
	// 2 хендлов), всего до 20 раундов.
	warmStart := time.Now()
	warmRounds, prev := 0, 0
	for round := 1; round <= 20; round++ {
		for i := 0; i < 500; i++ {
			if resp := l.call(c, "core.health", nil); resp["status"] != "ok" {
				t.Fatalf("warmup degraded: %s", healthBrief(resp))
			}
		}
		rss, k := settle(t, pid)
		warmRounds = round
		t.Logf("warmup round=%d n=500 RSS_bytes=%d handles_or_fds=%d elapsed=%v", round, rss, k, time.Since(warmStart))
		if time.Since(warmStart) >= 10*time.Second && round >= 2 && k <= prev+2 {
			break
		}
		prev = k
	}
	before, h := settle(t, pid)
	t.Logf("baseline RSS_bytes=%d handles_or_fds=%d after warmup rounds=%d elapsed=%v", before, h, warmRounds, time.Since(warmStart))
	var warm int
	for batch := 1; batch <= 6; batch++ {
		samples := make([]time.Duration, 500)
		begin := time.Now()
		for i := range samples {
			start := time.Now()
			if resp := l.call(c, "core.health", nil); resp["status"] != "ok" {
				t.Fatalf("batch %d degraded: %s", batch, healthBrief(resp))
			}
			samples[i] = time.Since(start)
		}
		mean := time.Since(begin) / time.Duration(len(samples))
		sort.Slice(samples, func(i, j int) bool { return samples[i] < samples[j] })
		_, rawRSS, rawK := observe(t, pid)
		after, k := settle(t, pid)
		median := samples[249].String()
		if samples[249] == 0 {
			median = "below-timer-resolution"
		}
		t.Logf("batch=%d n=500 mean=%v p50=%s p95=%v p99=%v RSS_bytes=%d handles_or_fds=%d raw_after_batch=(rss=%d handles=%d)", batch, mean, median, samples[474], samples[494], after, k, rawRSS, rawK)
		if batch == 1 {
			warm = k
		}
		if k > h+32 || k > warm+16 {
			t.Fatalf("unexpected handle growth: baseline=%d warm=%d batch=%d handles=%d raw=%d", h, warm, batch, k, rawK)
		}
	}
}
