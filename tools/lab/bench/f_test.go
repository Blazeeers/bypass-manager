//go:build lab

package main

import (
	"bytes"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/daemon"
)

func TestParseVariantsAndScenariosF(t *testing.T) {
	got, err := parseVariants("F,G")
	if err != nil || len(got) != 2 || got[0] != "F" || got[1] != "G" {
		t.Fatalf("F,G -> %v, %v", got, err)
	}
	if _, err := parseVariants("H"); err == nil {
		t.Fatal("неизвестный вариант H не отклонён")
	}
	// mixed доступен только с F/G и не попадает в значения по умолчанию.
	if _, err := selectScenarios("mixed", false, false); err == nil {
		t.Fatal("mixed без F/G должен быть отклонён")
	}
	if _, err := selectScenarios("mixed", false, false, false, false); err == nil {
		t.Fatal("mixed без F/G (явный withF=false) должен быть отклонён")
	}
	names, err := selectScenarios("mixed", false, false, false, true)
	if err != nil || len(names) != 1 || names[0] != "mixed" {
		t.Fatalf("mixed с F: %v %v", names, err)
	}
	def, err := selectScenarios("all", false, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range def {
		if n == "mixed" || n == "lowrate" || n == "failover" || n == "long" {
			t.Fatalf("сценарий %q попал в all без флагов: %v", n, def)
		}
	}
	withF, err := selectScenarios("all", false, false, false, true)
	if err != nil {
		t.Fatal(err)
	}
	hasMixed, hasLong := false, false
	for _, n := range withF {
		if n == "mixed" {
			hasMixed = true
		}
		if n == "long" {
			hasLong = true
		}
	}
	if !hasMixed || hasLong {
		t.Fatalf("all с F без -long: mixed=%v long=%v (%v)", hasMixed, hasLong, withF)
	}
	withFLong, err := selectScenarios("all", true, false, false, true)
	if err != nil {
		t.Fatal(err)
	}
	hasMixed, hasLong = false, false
	for _, n := range withFLong {
		if n == "mixed" {
			hasMixed = true
		}
		if n == "long" {
			hasLong = true
		}
	}
	if !hasMixed || !hasLong {
		t.Fatalf("all с F и -long: mixed=%v long=%v", hasMixed, hasLong)
	}
	if spec, ok := specByName("mixed"); !ok || !spec.FOnly || spec.PlanSec != 900 {
		t.Fatalf("spec mixed: %+v ok=%v", spec, ok)
	}
	// F/G ограничены idle/mixed/long: прочие сценарии (явно и в all)
	// отклоняются, mixed больше не выполняется под чужим именем/планом.
	for _, bad := range []string{"browser", "game", "video", "bulk", "massConnect", "throttle"} {
		if _, err := selectScenarios(bad, false, false, false, true); err == nil {
			t.Fatalf("сценарий %q должен быть отклонён для F/G", bad)
		}
		if _, err := selectScenarios(bad, true, false, false, true); err == nil {
			t.Fatalf("сценарий %q (+ -long) должен быть отклонён для F/G", bad)
		}
	}
	if names, err := selectScenarios("all", false, false, false, true); err != nil || len(names) != 2 || names[0] != "idle" || names[1] != "mixed" {
		t.Fatalf("all с F: %v %v, хотим [idle mixed]", names, err)
	}
	if names, err := selectScenarios("all", true, false, false, true); err != nil || len(names) != 3 || names[0] != "idle" || names[1] != "long" || names[2] != "mixed" {
		t.Fatalf("all с F и -long: %v %v, хотим [idle long mixed]", names, err)
	}
	if names, err := selectScenarios("mixed", false, false, false, true); err != nil || len(names) != 1 || names[0] != "mixed" {
		t.Fatalf("mixed с F: %v %v", names, err)
	}
	// Защита в measureF: неподдерживаемый сценарий — ошибка до запуска движка.
	rc := runConfig{Scale: 1}
	browser, _ := specByName("browser")
	if _, err := measureF(rc, browser, "F", 1, 1, func(string) {}); err == nil || !strings.Contains(err.Error(), "только сценарии idle, mixed, long") {
		t.Fatalf("measureF(browser) = %v, хотим ошибку ограничения сценариев", err)
	}
	if _, err := measureF(rc, browser, "G", 1, 1, func(string) {}); err == nil {
		t.Fatalf("measureF(G, browser) должен вернуть ошибку")
	}
}

func TestSteadyRestWindowAndEmptyWindows(t *testing.T) {
	for _, dur := range []time.Duration{100 * time.Millisecond, 300 * time.Millisecond, 600 * time.Millisecond, 900 * time.Millisecond, time.Second, 3 * time.Second, 10 * time.Second, 60 * time.Second} {
		rest := steadyRestWindow(60*time.Second, dur)
		if rest > dur/2 {
			t.Fatalf("steadyRestWindow(60s, %s) = %s > dur/2 = %s", dur, rest, dur/2)
		}
		if rest < 50*time.Millisecond {
			t.Fatalf("steadyRestWindow(60s, %s) = %s < 50ms", dur, rest)
		}
		// idle-окна: начало не отрицательное, окна не перекрываются, оба внутри [0..dur].
		beforeEnd, afterStart := idleWindowBounds(dur, rest)
		if beforeEnd < 0 || afterStart < 0 || beforeEnd > dur.Milliseconds() || afterStart > dur.Milliseconds() {
			t.Fatalf("idle окна вне [0..%d]: beforeEnd=%d afterStart=%d", dur.Milliseconds(), beforeEnd, afterStart)
		}
		if beforeEnd >= afterStart {
			t.Fatalf("idle окна перекрываются: beforeEnd=%d afterStart=%d (dur=%s rest=%s)", beforeEnd, afterStart, dur, rest)
		}
	}
	if got := steadyRestWindow(60*time.Second, 100*time.Millisecond); got != 50*time.Millisecond {
		t.Fatalf("rest для dur=100ms = %s, хотим 50ms", got)
	}
	if got := steadyRestWindow(60*time.Second, 600*time.Second); got != 60*time.Second {
		t.Fatalf("rest для dur=600s = %s, хотим 60s", got)
	}
	be, as := idleWindowBounds(100*time.Millisecond, 50*time.Millisecond)
	if be != 50 || as != 51 {
		t.Fatalf("idleWindowBounds(100ms,50ms) = (%d,%d), хотим (50,51)", be, as)
	}
	// Пустые окна не считаются сравнением «0→0, да».
	if windowsUsable(nil, nil) || windowsUsable([]CoreSample{{AtMs: 1}}, nil) || windowsUsable(nil, []CoreSample{{AtMs: 1}}) {
		t.Fatal("windowsUsable должен быть false при пустом окне")
	}
	if !windowsUsable([]CoreSample{{AtMs: 1}}, []CoreSample{{AtMs: 2}}) {
		t.Fatal("windowsUsable должен быть true для непустых окон")
	}
	// Окно вне сэмплов даёт пустой результат.
	if got := coreWindow([]CoreSample{{AtMs: 0}, {AtMs: 100}}, 200, 300); len(got) != 0 {
		t.Fatalf("coreWindow вне сэмплов = %d, хотим 0", len(got))
	}
}

func TestExchangeErrorsIncludesGenErrors(t *testing.T) {
	res := Result{ConnErrors: 0, VerifyErrors: 0, PacketsLost: 0}
	if got := exchangeErrors(res, 0); got != 0 {
		t.Fatalf("exchangeErrors(0) = %d", got)
	}
	// Ошибка запуска/работы генератора (незавершённая порция long/mixed)
	// входит в суммарные ошибки обмена и валит проверку «Ошибок обмена нет».
	if got := exchangeErrors(res, 1); got != 1 {
		t.Fatalf("exchangeErrors(genErrors=1) = %d, хотим 1", got)
	}
	res = Result{ConnErrors: 2, VerifyErrors: 3, PacketsLost: 5}
	if got := exchangeErrors(res, 4); got != 14 {
		t.Fatalf("exchangeErrors(2+3+5, genErrors=4) = %d, хотим 14", got)
	}
}

func TestEngineOutputOnlyAfterDone(t *testing.T) {
	e := &engineProc{stderr: bytes.NewBufferString("  diag text \n"), done: make(chan struct{})}
	if got := e.output(); got != "" {
		t.Fatalf("output до завершения cmd.Wait = %q, хотим пусто", got)
	}
	close(e.done)
	if got := e.output(); got != "diag text" {
		t.Fatalf("output после done = %q", got)
	}
	var nilProc *engineProc
	nilProc.stop()
	(&engineProc{}).stop() // без cmd/done — не паникует
}

func TestSteadyDurationsPreset(t *testing.T) {
	idle, _ := specByName("idle")
	mixed, _ := specByName("mixed")
	long, _ := specByName("long")
	// Значения по умолчанию не сломаны.
	rc := runConfig{Scale: 1}
	if got := rc.duration(idle); got != 120*time.Second {
		t.Fatalf("idle по умолчанию = %s, хотим 120s", got)
	}
	if got := rc.duration(long); got != 900*time.Second {
		t.Fatalf("long по умолчанию = %s, хотим 900s", got)
	}
	// Пресет §6.
	rc.Steady = true
	if got := rc.duration(idle); got != 600*time.Second {
		t.Fatalf("steady idle = %s, хотим 600s", got)
	}
	if got := rc.duration(mixed); got != 900*time.Second {
		t.Fatalf("steady mixed = %s, хотим 900s", got)
	}
	if got := rc.duration(long); got != 3600*time.Second {
		t.Fatalf("steady long = %s, хотим 3600s", got)
	}
	// scale применяется и к пресету.
	rc.Scale = 0.1
	if got := rc.duration(idle); got != 60*time.Second {
		t.Fatalf("steady idle scale 0.1 = %s", got)
	}
	// -long-dur переопределяет long.
	rc2 := runConfig{Scale: 1, LongDur: 3600 * time.Second}
	if got := rc2.duration(long); got != 3600*time.Second {
		t.Fatalf("long-dur = %s", got)
	}
	// Минимальная длительность 100 мс.
	rc3 := runConfig{Scale: 0.000001}
	if got := rc3.duration(idle); got != 100*time.Millisecond {
		t.Fatalf("минимум длительности = %s", got)
	}
}

func TestFilterProxyEnv(t *testing.T) {
	env := []string{
		"PATH=C:\\Windows",
		"HTTP_PROXY=http://127.0.0.1:8080",
		"https_proxy=http://127.0.0.1:8080",
		"ALL_PROXY=socks5://127.0.0.1:1080",
		"NO_PROXY=localhost",
		"ftp_proxy=proxy",
		"HOME=C:\\Users\\x",
	}
	names := proxyEnvVars(env)
	if len(names) != 5 {
		t.Fatalf("proxyEnvVars = %v, хотим 5 имён", names)
	}
	filtered := filterProxyEnv(env)
	if len(proxyEnvVars(filtered)) != 0 {
		t.Fatalf("после фильтра остались proxy-переменные: %v", proxyEnvVars(filtered))
	}
	if len(filtered) != 2 || filtered[0] != "PATH=C:\\Windows" || filtered[1] != "HOME=C:\\Users\\x" {
		t.Fatalf("filterProxyEnv = %v", filtered)
	}
	if len(filterProxyEnv(nil)) != 0 {
		t.Fatal("filterProxyEnv(nil) не пуст")
	}
}

func TestBuildEngineConfig(t *testing.T) {
	for _, name := range []string{"xray", "sing-box"} {
		raw, err := buildEngineConfig(name, 18431)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		var cfg map[string]any
		if err := json.Unmarshal(raw, &cfg); err != nil {
			t.Fatalf("%s: невалидный JSON: %v", name, err)
		}
		s := string(raw)
		for _, want := range []string{"127.0.0.1", "18431", upUser, upPass} {
			if !strings.Contains(s, want) {
				t.Fatalf("%s: в конфиге нет %q: %s", name, want, s)
			}
		}
		inbounds, ok := cfg["inbounds"].([]any)
		if !ok || len(inbounds) != 1 {
			t.Fatalf("%s: inbounds = %v", name, cfg["inbounds"])
		}
		ib := inbounds[0].(map[string]any)
		if ib["listen"] != "127.0.0.1" {
			t.Fatalf("%s: listen = %v (движок не должен слушать внешние адреса)", name, ib["listen"])
		}
		if name == "xray" {
			settings := ib["settings"].(map[string]any)
			if settings["auth"] != "password" || settings["udp"] != true {
				t.Fatalf("xray settings: %v", settings)
			}
		} else {
			if ib["type"] != "socks" {
				t.Fatalf("sing-box inbound type: %v", ib["type"])
			}
			users := ib["users"].([]any)
			if len(users) != 1 || users[0].(map[string]any)["username"] != upUser {
				t.Fatalf("sing-box users: %v", users)
			}
		}
		outs := cfg["outbounds"].([]any)
		if len(outs) != 1 {
			t.Fatalf("%s: outbounds = %v", name, outs)
		}
	}
	if _, err := buildEngineConfig("unknown", 1); err == nil {
		t.Fatal("неизвестный движок не отклонён")
	}
	if _, err := findEngineBin("xray", filepath.Join(t.TempDir(), "missing.exe")); err == nil {
		t.Fatal("отсутствующий -engine-bin не отклонён")
	}
}

func TestGrowthAndWindows(t *testing.T) {
	// ≤10% — да; >10% при значимой абсолютной дельте — нет; малая дельта
	// ниже пола — шум (да), но абсолютные значения сохраняются.
	g := growthOf("ядро", "handles", 100, 105, 8)
	if g.Pass != "да" || math.Abs(g.Pct-5) > 1e-9 || g.AbsDelta != 5 {
		t.Fatalf("рост 5%%: %+v", g)
	}
	g = growthOf("ядро", "handles", 100, 115, 8)
	if g.Pass != "нет" || math.Abs(g.Pct-15) > 1e-9 || g.AbsDelta != 15 {
		t.Fatalf("рост 15%%: %+v", g)
	}
	g = growthOf("ядро", "goroutines", 20, 22, 2)
	if g.Pass != "да" || g.AbsDelta != 2 {
		t.Fatalf("малая абсолютная дельта: %+v", g)
	}
	g = growthOf("ядро", "goroutines", 20, 25, 2)
	if g.Pass != "нет" {
		t.Fatalf("+5 горутин при базе 20 (25%%) должно быть нет: %+v", g)
	}
	g = growthOf("ядро", "RSS МиБ", 20, 19, 1.0)
	if g.Pass != "да" || g.Pct >= 0 {
		t.Fatalf("отрицательный рост: %+v", g)
	}
	g = growthOf("ядро", "RSS МиБ", 0, 0.5, 1.0)
	if g.Pass != "да" {
		t.Fatalf("нулевая база и дельта ниже пола: %+v", g)
	}
	g = growthOf("ядро", "RSS МиБ", 0, 2, 1.0)
	if g.Pass != "нет" || g.Pct != 100 {
		t.Fatalf("нулевая база и дельта выше пола: %+v", g)
	}

	cs := []CoreSample{{AtMs: 0}, {AtMs: 500}, {AtMs: 1000}, {AtMs: 1500}}
	if w := coreWindow(cs, 0, 1000); len(w) != 3 {
		t.Fatalf("coreWindow(0..1000) = %d, хотим 3", len(w))
	}
	if w := coreWindow(cs, 600, 1400); len(w) != 1 {
		t.Fatalf("coreWindow(600..1400) = %d, хотим 1", len(w))
	}
	rs := []RoleSample{{AtMs: 100, RSSBytes: 1}, {AtMs: 500, RSSBytes: 3}, {AtMs: 900, RSSBytes: 2}}
	if w := roleWindow(rs, 50, 600); len(w) != 2 {
		t.Fatalf("roleWindow = %d, хотим 2", len(w))
	}
	if got := medianOfSamples([]float64{7, 1, 3, 5}); got != 4 {
		t.Fatalf("medianOfSamples = %v, хотим 4", got)
	}
	if got := medianOfSamples(nil); got != 0 {
		t.Fatalf("medianOfSamples(nil) = %v", got)
	}
	if got := percentileOfSamples([]float64{1, 2, 3, 4, 5}, 0.95); math.Abs(got-4.8) > 1e-9 {
		t.Fatalf("p95 = %v", got)
	}
	if got := maxOf([]float64{1, 9, 3}); got != 9 {
		t.Fatalf("maxOf = %v", got)
	}
	near := roleAt([]RoleSample{{AtMs: 100, RSSBytes: 1}, {AtMs: 600, RSSBytes: 2}}, 500)
	if near == nil || near.AtMs != 600 {
		t.Fatalf("roleAt ближайший: %+v", near)
	}
	if roleAt([]RoleSample{{AtMs: 5000}}, 0) != nil {
		t.Fatal("roleAt должен вернуть nil при разрыве > 1000 мс")
	}
}

func TestSubtractCounters(t *testing.T) {
	a := daemon.LabCounters{
		ScheduledProbes: 1, ScheduledDropped: 2, QualityRequests: 3, QualityRuns: 4,
		Attempts: 5, OK: 6, Failed: 7, Skipped: 8, TCPBytes: 10, UDPBytes: 20, UDPPackets: 30,
		SkipReasons: map[string]int64{"busy": 1},
	}
	b := daemon.LabCounters{
		ScheduledProbes: 3, ScheduledDropped: 13, QualityRequests: 8, QualityRuns: 20,
		Attempts: 11, OK: 14, Failed: 16, Skipped: 12, TCPBytes: 30, UDPBytes: 50, UDPPackets: 51,
		SkipReasons: map[string]int64{"busy": 4, "other": 2},
	}
	d := subtractCounters(a, b)
	if d.ScheduledProbes != 2 || d.ScheduledDropped != 11 || d.QualityRequests != 5 || d.QualityRuns != 16 ||
		d.Attempts != 6 || d.OK != 8 || d.Failed != 9 || d.Skipped != 4 ||
		d.TCPBytes != 20 || d.UDPBytes != 30 || d.UDPPackets != 21 {
		t.Fatalf("дельта счётчиков: %+v", d)
	}
	if d.SkipReasons["busy"] != 3 || d.SkipReasons["other"] != 2 {
		t.Fatalf("дельта причин пропусков: %v", d.SkipReasons)
	}
	zero := subtractCounters(a, a)
	if zero.ScheduledProbes != 0 || zero.Attempts != 0 || zero.TCPBytes != 0 || len(zero.SkipReasons) != 0 {
		t.Fatalf("нулевая дельта: %+v", zero)
	}
}

func TestSteadySamplerSelf(t *testing.T) {
	pid := os.Getpid()
	s := &steadySampler{}
	// helper=0 (нет процесса), engine=свой pid: колонки helper пустые, движок заполнен.
	s.begin(50*time.Millisecond, nil, nil, nil, 0, pid)
	time.Sleep(280 * time.Millisecond)
	core, helper, engine, helperErr, engineErr := s.end()
	if len(core) < 2 {
		t.Fatalf("сэмплов ядра %d, хотим >=2", len(core))
	}
	last := core[len(core)-1]
	if last.RSSBytes == 0 || last.Handles <= 0 || last.Threads <= 0 || last.HeapAllocBytes == 0 || last.Goroutines <= 0 {
		t.Fatalf("счётчики ядра пусты: %+v", last)
	}
	if len(helper) != 0 || helperErr != "" {
		t.Fatalf("helper без PID: samples=%d err=%q", len(helper), helperErr)
	}
	if len(engine) < 2 || engineErr != "" {
		t.Fatalf("движок (self pid): samples=%d err=%q", len(engine), engineErr)
	}
	if engine[len(engine)-1].RSSBytes == 0 || engine[len(engine)-1].Handles <= 0 || engine[len(engine)-1].Threads <= 0 {
		t.Fatalf("счётчики движка пусты: %+v", engine[len(engine)-1])
	}
	// Время сэмплов монотонно и не меньше нуля.
	prev := int64(-1)
	for _, c := range core {
		if c.AtMs < prev {
			t.Fatalf("AtMs не монотонен: %d < %d", c.AtMs, prev)
		}
		if c.CPUPct < 0 {
			t.Fatalf("отрицательный CPU: %+v", c)
		}
		prev = c.AtMs
	}
}

func TestDCollectorDecisionLatencyReservoir(t *testing.T) {
	col := newDCollector(nil, 42)
	if s := col.decisionLatency(); s.N != 0 {
		t.Fatalf("пустой резервуар: %+v", s)
	}
	col.mu.Lock()
	col.decLat.add(1.5)
	col.decLat.add(2.5)
	col.decLat.add(3.5)
	col.mu.Unlock()
	s := col.decisionLatency()
	if s.N != 3 || s.P50Ms != 2.5 || math.Abs(s.P99Ms-3.48) > 0.05 || s.MaxMs != 3.5 {
		t.Fatalf("резервуар задержки решения: %+v", s)
	}
	col.reset(time.Now())
	if s := col.decisionLatency(); s.N != 0 {
		t.Fatalf("reset не очистил резервуар: %+v", s)
	}
}

func TestFStatsJSONShape(t *testing.T) {
	res := Result{
		Scenario: "mixed", Variant: "F", Repeat: 1, Order: 1, DurationMs: 1000,
		F: &FStats{
			Variant: "F", Mode: "auto", Engine: "xray", EngineVersion: "Xray test", EnginePID: 123,
			SampleMs: 5000, RestMs: 60000, WindowMs: 60000, LoadMs: 900000, TotalMs: 1020000,
			GenErrors: 1, Decisions: 10, DecisionsTCP: 8, DecisionsUDP: 2,
			ByPrimary: map[string]int{"proxy": 10}, ByReason: map[string]int{"default_path": 10},
			Checks:  []Verdict{{Check: "x", Target: "y", Measured: "z", Pass: "да"}},
			Growth:  []Growth{{Role: "ядро", Metric: "RSS МиБ", First: 10, Last: 10.2, AbsDelta: 0.2, Pct: 2, AbsFloor: 1, Pass: "да"}},
			Samples: []CoreSample{{AtMs: 5000, CPUPct: 0.5, RSSBytes: 10 << 20, Goroutines: 12, Handles: 100, Threads: 8}},
		},
	}
	raw, err := json.Marshal(res)
	if err != nil {
		t.Fatal(err)
	}
	var back map[string]any
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatal(err)
	}
	f, ok := back["f"].(map[string]any)
	if !ok || f["engine"] != "xray" || f["mode"] != "auto" {
		t.Fatalf("JSON f: %v", back["f"])
	}
	if f["genErrors"] != float64(1) {
		t.Fatalf("JSON f.genErrors = %v, хотим 1", f["genErrors"])
	}
	if _, ok := f["checks"].([]any); !ok {
		t.Fatalf("JSON f.checks: %v", f["checks"])
	}
	// Проверка вердиктов F: buildFVerdicts отдаёт проверки из FStats.
	v := buildFVerdicts([]Result{res})
	if len(v) != 1 || v[0].Check != "x" || v[0].Pass != "да" {
		t.Fatalf("buildFVerdicts = %+v", v)
	}
	if got := buildFVerdicts([]Result{{Scenario: "mixed", Variant: "F"}}); len(got) != 1 || got[0].Pass != "нет" {
		t.Fatalf("buildFVerdicts без F: %+v", got)
	}
}
