package daemon

import (
	"bytes"
	"crypto/tls"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/domain/automation"
	"github.com/Blazeeers/bypass-manager/internal/protocol"
	"github.com/Blazeeers/bypass-manager/internal/storage"
)

func qAuto(t *testing.T, patch map[string]any) automation.Settings {
	t.Helper()
	a, err := automation.Defaults().ApplyPatch(patch)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func qFixture(t *testing.T, handler http.HandlerFunc) (*httptest.Server, *tls.Config) {
	t.Helper()
	ts := httptest.NewTLSServer(handler)
	t.Cleanup(ts.Close)
	tr, ok := ts.Client().Transport.(*http.Transport)
	if !ok || tr.TLSClientConfig == nil {
		t.Fatal("у фикстуры нет TLS-конфигурации клиента")
	}
	return ts, tr.TLSClientConfig.Clone()
}

func qServer(t *testing.T, dir string, ts *httptest.Server, tlsCfg *tls.Config, auto automation.Settings, adapterPatch func(*QualityTestAdapter), targets ...string) *Server {
	t.Helper()
	if dir == "" {
		dir = t.TempDir()
	}
	s, err := NewServer(dir)
	if err != nil {
		t.Fatal(err)
	}
	adapter := QualityTestAdapter{
		AllowLoopback:   true,
		TLSConfig:       tlsCfg,
		TimeoutSmall:    2 * time.Second,
		TimeoutExtended: 2 * time.Second,
		TimeoutFull:     5 * time.Second,
	}
	if adapterPatch != nil {
		adapterPatch(&adapter)
	}
	s.SetQualityTestAdapter(adapter)
	if ts != nil && len(targets) == 0 {
		targets = []string{ts.URL + "/probe.bin"}
	}
	list := make([]any, len(targets))
	for i, v := range targets {
		list[i] = v
	}
	if _, err := s.store.Save(func(st *storage.State) {
		st.Data["automation"] = auto.ToMap()
		st.Data["quality_test_targets"] = list
	}); err != nil {
		t.Fatal(err)
	}
	return s
}

func qStart(s *Server, opID string, extra map[string]any) (map[string]any, *protocol.Error) {
	p := map[string]any{"operation_id": opID, "action": "start"}
	for k, v := range extra {
		p[k] = v
	}
	return s.dispatch("quality.test", p)
}

func qStatus(t *testing.T, s *Server, opID string) map[string]any {
	t.Helper()
	out, perr := s.dispatch("quality.test", map[string]any{"operation_id": opID, "action": "status"})
	if perr != nil {
		t.Fatalf("status %s: %v", opID, perr)
	}
	return out
}

func qWait(t *testing.T, s *Server, opID string) map[string]any {
	t.Helper()
	deadline := time.Now().Add(8 * time.Second)
	for {
		out := qStatus(t, s, opID)
		if out["state"] != "running" {
			return out
		}
		if time.Now().After(deadline) {
			t.Fatalf("задача %s не завершилась: %#v", opID, out)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func qReasonCode(e *protocol.Error) string {
	m, _ := e.Data.(map[string]any)
	code, _ := m["reason_code"].(string)
	return code
}

func qInt(t *testing.T, out map[string]any, key string) int64 {
	t.Helper()
	v, ok := out[key].(int64)
	if !ok {
		t.Fatalf("%s = %#v, хотим int64", key, out[key])
	}
	return v
}

// TestQualityTestSmallDownload — малая загрузка через TLS-фикстуру: байты,
// TTFB и устойчивая скорость измерены; Range запрошен, cookies не отправлены;
// бюджет списал bytes_read×2; target маскирован.
func TestQualityTestSmallDownload(t *testing.T) {
	body := bytes.Repeat([]byte("a"), 40<<10)
	headers := make(chan http.Header, 4)
	ts, cfg := qFixture(t, func(w http.ResponseWriter, r *http.Request) {
		headers <- r.Header.Clone()
		w.Header().Set("Content-Length", strconv.Itoa(len(body)))
		w.WriteHeader(http.StatusOK)
		fl, _ := w.(http.Flusher)
		for i := 0; i < len(body); i += 8 << 10 {
			end := i + 8<<10
			if end > len(body) {
				end = len(body)
			}
			if _, err := w.Write(body[i:end]); err != nil {
				return
			}
			if fl != nil {
				fl.Flush()
			}
			time.Sleep(time.Millisecond)
		}
	})
	s := qServer(t, "", ts, cfg, automation.Defaults(), nil)

	out, perr := qStart(s, "op-small", nil)
	if perr != nil {
		t.Fatalf("start: %v", perr)
	}
	if out["state"] != "running" && out["state"] != "done" {
		t.Fatalf("start state = %v", out["state"])
	}
	if out["target"] != "127.0.*.*" {
		t.Fatalf("target = %v, хотим маскированный хост", out["target"])
	}
	final := qWait(t, s, "op-small")
	if final["state"] != "done" {
		t.Fatalf("state = %v (%v), хотим done", final["state"], final["error"])
	}
	if final["mode"] != "small" || qInt(t, final, "bytes_limit") != qualityTestSmallDefault {
		t.Fatalf("mode/limit = %v/%v", final["mode"], final["bytes_limit"])
	}
	if qInt(t, final, "bytes_read") != int64(len(body)) {
		t.Fatalf("bytes_read = %v, хотим %d", final["bytes_read"], len(body))
	}
	if qInt(t, final, "bytes_charged") != int64(2*len(body)) || qInt(t, final, "budget_used_bytes") != int64(2*len(body)) {
		t.Fatalf("заряд = %v / used = %v, хотим %d", final["bytes_charged"], final["budget_used_bytes"], 2*len(body))
	}
	if qInt(t, final, "budget_limit_bytes") != 10<<20 {
		t.Fatalf("budget_limit_bytes = %v, хотим balanced 10 МиБ", final["budget_limit_bytes"])
	}
	if final["partial"] != false || final["confidence"] != "high" {
		t.Fatalf("partial/confidence = %v/%v, хотим false/high", final["partial"], final["confidence"])
	}
	if bps, ok := final["steady_bps"].(float64); !ok || bps <= 0 {
		t.Fatalf("steady_bps = %#v, хотим > 0", final["steady_bps"])
	}
	if _, ok := final["ttfb_ms"].(int64); !ok {
		t.Fatalf("ttfb_ms = %#v", final["ttfb_ms"])
	}
	if final["finished_at_ms"].(int64) < final["started_at_ms"].(int64) {
		t.Fatal("finished_at_ms < started_at_ms")
	}
	if _, hasErr := final["error"]; hasErr {
		t.Fatalf("неожиданная ошибка: %v", final["error"])
	}
	raw, _ := json.Marshal(final)
	if strings.Contains(string(raw), "127.0.0.1") {
		t.Fatalf("полный адрес фикстуры попал в ответ: %s", raw)
	}
	hdr := <-headers
	if hdr.Get("Range") != "bytes=0-65535" {
		t.Fatalf("Range = %q", hdr.Get("Range"))
	}
	if hdr.Get("Cookie") != "" {
		t.Fatalf("Cookie отправлены: %q", hdr.Get("Cookie"))
	}
}

// TestQualityTestServerIgnoresRange — сервер шлёт поток больше лимита и
// игнорирует Range: читатель обрывает на лимите, partial=false,
// confidence=medium, в бюджет списывается лимит×2.
func TestQualityTestServerIgnoresRange(t *testing.T) {
	chunk := bytes.Repeat([]byte("b"), 32<<10)
	ts, cfg := qFixture(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", strconv.Itoa(512<<10))
		w.WriteHeader(http.StatusOK)
		for i := 0; i < 16; i++ {
			if _, err := w.Write(chunk); err != nil {
				return
			}
		}
	})
	s := qServer(t, "", ts, cfg, automation.Defaults(), nil)
	const limit = 16 << 10
	if _, perr := qStart(s, "op-ignore-range", map[string]any{"bytes": json.Number(strconv.Itoa(limit))}); perr != nil {
		t.Fatalf("start: %v", perr)
	}
	final := qWait(t, s, "op-ignore-range")
	if final["state"] != "done" {
		t.Fatalf("state = %v (%v)", final["state"], final["error"])
	}
	if qInt(t, final, "bytes_read") != limit || qInt(t, final, "bytes_limit") != limit {
		t.Fatalf("bytes = %v / limit = %v, хотим %d", final["bytes_read"], final["bytes_limit"], limit)
	}
	if final["partial"] != false || final["confidence"] != "medium" {
		t.Fatalf("partial/confidence = %v/%v, хотим false/medium", final["partial"], final["confidence"])
	}
	if qInt(t, final, "bytes_charged") != 2*limit || qInt(t, final, "budget_used_bytes") != 2*limit {
		t.Fatalf("заряд = %v, хотим %d", final["bytes_charged"], 2*limit)
	}
	if bps, ok := final["steady_bps"].(float64); !ok || bps <= 0 {
		t.Fatalf("steady_bps = %#v", final["steady_bps"])
	}

	// Границы bytes по режимам.
	bad := []map[string]any{
		{"mode": "small", "bytes": json.Number(strconv.Itoa(qualityTestSmallMax + 1))},
		{"mode": "extended", "bytes": json.Number(strconv.Itoa(qualityTestExtendedMax + 1))},
		{"mode": "full"},
		{"mode": "full", "bytes": json.Number(strconv.Itoa(qualityTestFullMax + 1))},
	}
	for i, extra := range bad {
		if _, e := qStart(s, "op-bad-"+strconv.Itoa(i), extra); e == nil || e.Kind != protocol.KindInvalidParams {
			t.Errorf("bad bytes %v: %v, хотим INVALID_PARAMS", extra, e)
		}
	}
}

// TestQualityTestBudgetAndGates — passive/исчерпанный бюджет и выключатели
// active_checks/metered отклоняют start без единой загрузки.
func TestQualityTestBudgetAndGates(t *testing.T) {
	var hits atomic.Int64
	body := bytes.Repeat([]byte("c"), 300<<10)
	ts, cfg := qFixture(t, func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Length", strconv.Itoa(len(body)))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(body)
	})

	// passive: бюджет 0 — отказ budget_exhausted, загрузки нет.
	passive := qServer(t, "", ts, cfg, qAuto(t, map[string]any{"budget": "passive"}), nil)
	if _, e := qStart(passive, "op-passive", nil); e == nil || !strings.Contains(e.Message, "budget_exhausted") {
		t.Fatalf("passive: %v, хотим budget_exhausted", e)
	}
	if hits.Load() != 0 {
		t.Fatalf("passive: загрузок %d, хотим 0", hits.Load())
	}
	if st := qStatus(t, passive, "op-passive"); st["state"] != "idle" || qInt(t, st, "budget_used_bytes") != 0 {
		t.Fatalf("passive status: %#v", st)
	}

	// active_checks=off: отказ без загрузки.
	off := qServer(t, "", ts, cfg, qAuto(t, map[string]any{"overrides": map[string]any{"active_checks": "off"}}), nil)
	if _, e := qStart(off, "op-off", nil); e == nil || !strings.Contains(e.Message, "active_checks_disabled") {
		t.Fatalf("active_checks=off: %v, хотим active_checks_disabled", e)
	}
	if hits.Load() != 0 {
		t.Fatalf("active_checks=off: загрузок %d, хотим 0", hits.Load())
	}
	if st := qStatus(t, off, "op-off"); qInt(t, st, "budget_used_bytes") != 0 {
		t.Fatalf("active_checks=off: бюджет %v, хотим 0", st["budget_used_bytes"])
	}

	// metered при respect_metered=true — отказ; при false — разрешено.
	meteredOff := qServer(t, "", ts, cfg, qAuto(t, map[string]any{"overrides": map[string]any{"respect_metered": false}}), nil)
	meteredOff.SetQualityTestMetered(func() bool { return true })
	economy := qServer(t, "", ts, cfg, qAuto(t, map[string]any{"budget": "economy"}), nil)
	economy.SetQualityTestMetered(func() bool { return true })
	if _, e := qStart(economy, "op-metered", nil); e == nil || !strings.Contains(e.Message, "metered") {
		t.Fatalf("metered: %v, хотим metered", e)
	}
	if hits.Load() != 0 {
		t.Fatalf("metered: загрузок %d, хотим 0", hits.Load())
	}
	if _, perr := qStart(meteredOff, "op-unmetered", nil); perr != nil {
		t.Fatalf("respect_metered=false: %v", perr)
	}
	if final := qWait(t, meteredOff, "op-unmetered"); final["state"] != "done" {
		t.Fatalf("respect_metered=false: %v (%v)", final["state"], final["error"])
	}

	// Исчерпанный бюджет: economy 2 МиБ, каждая проверка читает 256 КиБ и
	// списывает 512 КиБ — 4 проходят, пятая отклоняется budget_exhausted.
	exhaust := qServer(t, "", ts, cfg, qAuto(t, map[string]any{"budget": "economy"}), nil)
	before := hits.Load()
	const chunk = 256 << 10
	for i := 0; i < 4; i++ {
		op := "op-ex-" + strconv.Itoa(i)
		if _, e := qStart(exhaust, op, map[string]any{"bytes": json.Number(strconv.Itoa(chunk))}); e != nil {
			t.Fatalf("%s: %v", op, e)
		}
		final := qWait(t, exhaust, op)
		if final["state"] != "done" || qInt(t, final, "bytes_read") != chunk {
			t.Fatalf("%s: state=%v bytes=%v", op, final["state"], final["bytes_read"])
		}
	}
	if hits.Load()-before != 4 {
		t.Fatalf("загрузок %d, хотим 4", hits.Load()-before)
	}
	if st := qStatus(t, exhaust, "noop"); qInt(t, st, "budget_used_bytes") != 2<<20 || qInt(t, st, "budget_limit_bytes") != 2<<20 {
		t.Fatalf("бюджет economy: %#v", st)
	}
	if _, e := qStart(exhaust, "op-ex-5", map[string]any{"bytes": json.Number(strconv.Itoa(chunk))}); e == nil ||
		!strings.Contains(e.Message, "budget_exhausted") || qReasonCode(e) != "budget_exhausted" {
		t.Fatalf("пятая проверка: %v, хотим budget_exhausted", e)
	}
	if hits.Load()-before != 4 {
		t.Fatalf("исчерпание: лишняя загрузка, всего %d", hits.Load()-before)
	}
}

// TestQualityTestCancel — cancel отменяет контекст: состояние cancelled,
// частичные байты учтены в бюджете, горутина и обработчик фикстуры
// завершаются (нет утечки).
func TestQualityTestCancel(t *testing.T) {
	started := make(chan struct{}, 4)
	handlerDone := make(chan struct{}, 4)
	ts, cfg := qFixture(t, func(w http.ResponseWriter, r *http.Request) {
		defer func() { handlerDone <- struct{}{} }()
		w.Header().Set("Content-Length", strconv.Itoa(1<<20))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(bytes.Repeat([]byte("d"), 4096))
		if fl, ok := w.(http.Flusher); ok {
			fl.Flush()
		}
		started <- struct{}{}
		<-r.Context().Done()
	})
	s := qServer(t, "", ts, cfg, automation.Defaults(), nil)
	before := runtime.NumGoroutine()
	for i := 0; i < 3; i++ {
		op := "op-cancel-" + strconv.Itoa(i)
		if _, perr := qStart(s, op, nil); perr != nil {
			t.Fatalf("start: %v", perr)
		}
		<-started
		time.Sleep(30 * time.Millisecond)
		out, perr := s.dispatch("quality.test", map[string]any{"operation_id": op, "action": "cancel"})
		if perr != nil {
			t.Fatalf("cancel: %v", perr)
		}
		if out["state"] != "cancelled" || out["error"] != "cancelled" {
			t.Fatalf("cancel: state=%v error=%v", out["state"], out["error"])
		}
		if qInt(t, out, "bytes_read") != 4096 || out["partial"] != true || out["confidence"] != "low" {
			t.Fatalf("cancel: bytes=%v partial=%v confidence=%v", out["bytes_read"], out["partial"], out["confidence"])
		}
		if qInt(t, out, "bytes_charged") != 8192 || qInt(t, out, "budget_used_bytes") != 8192*int64(i+1) {
			t.Fatalf("cancel: charged=%v used=%v (итерация %d)", out["bytes_charged"], out["budget_used_bytes"], i)
		}
		<-handlerDone
		st := qStatus(t, s, op)
		if st["state"] != "cancelled" {
			t.Fatalf("status после cancel: %v", st["state"])
		}
		// Повторный cancel завершённой задачи — тот же снимок.
		if again, e := s.dispatch("quality.test", map[string]any{"operation_id": op, "action": "cancel"}); e != nil || again["state"] != "cancelled" {
			t.Fatalf("повторный cancel: %v %v", again, e)
		}
		// Задача завершена: объект done закрыт, текущей задачи нет.
		s.qualityTestManager().mu.Lock()
		if s.qualityTestManager().current != nil {
			s.qualityTestManager().mu.Unlock()
			t.Fatal("после cancel осталась текущая задача")
		}
		s.qualityTestManager().mu.Unlock()
	}
	deadline := time.Now().Add(time.Second)
	for runtime.NumGoroutine() > before+2 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if after := runtime.NumGoroutine(); after > before+2 {
		t.Fatalf("утечка горутин: было %d, стало %d", before, after)
	}
}

// TestQualityTestTimeoutPartial — тайм-аут с уже поступившими байтами:
// partial=true, confidence=low, error=timeout, байты учтены в бюджете.
func TestQualityTestTimeoutPartial(t *testing.T) {
	ts, cfg := qFixture(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", strconv.Itoa(1<<20))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(bytes.Repeat([]byte("e"), 8192))
		if fl, ok := w.(http.Flusher); ok {
			fl.Flush()
		}
		<-r.Context().Done()
	})
	s := qServer(t, "", ts, cfg, automation.Defaults(), func(a *QualityTestAdapter) {
		// Сервер отдаёт 8 КиБ и ждёт отмены; окно должно выдерживать
		// заголовки+8192 байта даже под нагрузкой полного прогона пакета.
		a.TimeoutSmall = 2 * time.Second
	})
	if _, perr := qStart(s, "op-timeout", nil); perr != nil {
		t.Fatalf("start: %v", perr)
	}
	final := qWait(t, s, "op-timeout")
	if final["state"] != "done" || final["partial"] != true || final["confidence"] != "low" || final["error"] != "timeout" {
		t.Fatalf("timeout: %#v", final)
	}
	if qInt(t, final, "bytes_read") != 8192 || qInt(t, final, "bytes_charged") != 16384 || qInt(t, final, "budget_used_bytes") != 16384 {
		t.Fatalf("timeout: байты %v / заряд %v / бюджет %v", final["bytes_read"], final["bytes_charged"], final["budget_used_bytes"])
	}
	if bps, ok := final["steady_bps"].(float64); !ok || bps <= 0 {
		t.Fatalf("timeout: steady_bps = %#v", final["steady_bps"])
	}
}

// TestQualityTestRedirectAndStatuses — редирект не следуется (ошибка), 451/447/407
// и прочие не-2xx не считаются измерением; бюджет не растёт.
func TestQualityTestRedirectAndStatuses(t *testing.T) {
	var otherHits atomic.Int64
	ts, cfg := qFixture(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/other":
			otherHits.Add(1)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("x"))
		case "/451":
			w.WriteHeader(451)
		case "/447":
			w.WriteHeader(447)
		case "/500":
			w.WriteHeader(500)
		default:
			http.Redirect(w, r, "/other", http.StatusFound)
		}
	})
	s := qServer(t, "", ts, cfg, automation.Defaults(), nil, ts.URL+"/probe.bin", ts.URL+"/451", ts.URL+"/447", ts.URL+"/500")
	if _, perr := qStart(s, "op-redirect", nil); perr != nil {
		t.Fatalf("start: %v", perr)
	}
	final := qWait(t, s, "op-redirect")
	if final["state"] != "failed" || !strings.Contains(final["error"].(string), "redirect") {
		t.Fatalf("redirect: %#v", final)
	}
	if otherHits.Load() != 0 {
		t.Fatalf("редирект был выполнен: %d", otherHits.Load())
	}
	if qInt(t, final, "bytes_read") != 0 || qInt(t, final, "budget_used_bytes") != 0 {
		t.Fatalf("redirect: байты/бюджет %v/%v", final["bytes_read"], final["budget_used_bytes"])
	}
	for _, tc := range []struct {
		op, target, errSub string
	}{
		{"op-451", ts.URL + "/451", "http_status_451_not_measurement"},
		{"op-447", ts.URL + "/447", "http_status_447_not_measurement"},
		{"op-500", ts.URL + "/500", "http_status_500"},
	} {
		if _, perr := qStart(s, tc.op, map[string]any{"target": tc.target}); perr != nil {
			t.Fatalf("%s start: %v", tc.op, perr)
		}
		out := qWait(t, s, tc.op)
		if out["state"] != "failed" || out["error"] != tc.errSub {
			t.Fatalf("%s: %#v, хотим failed/%s", tc.op, out, tc.errSub)
		}
		if qInt(t, out, "budget_used_bytes") != 0 {
			t.Fatalf("%s: бюджет %v, хотим 0", tc.op, out["budget_used_bytes"])
		}
	}
}

// TestQualityTestTerminalStateAfterBudgetPersist — терминальное состояние
// задачи (done/failed/cancelled) не должно становиться видимым в status до
// записи файла бюджета на диск. Иначе вызывающий видит завершение, удаляет
// data-dir (t.TempDir в тестах, остановка демона), а фоновая горутина ещё
// пишет quality_budget.json → «directory not empty».
//
// Детерминированно: тест держит persistMu (файловая запись бюджета), задача
// уже получила ответ сервера и дошла до сохранения; если status возвращает
// терминальное состояние, пока persistMu удерживается, порядок нарушен.
func TestQualityTestTerminalStateAfterBudgetPersist(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	ts, cfg := qFixture(t, func(w http.ResponseWriter, r *http.Request) {
		once.Do(func() { close(entered) })
		<-release
		w.WriteHeader(451)
	})
	s := qServer(t, "", ts, cfg, automation.Defaults(), nil)
	m := s.qualityTestManager()
	m.persistMu.Lock()
	persistHeld := true
	defer func() {
		if persistHeld {
			m.persistMu.Unlock()
		}
	}()
	if _, perr := qStart(s, "op-persist-order", nil); perr != nil {
		t.Fatalf("start: %v", perr)
	}
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("проба не дошла до сервера")
	}
	close(release)
	// Дать runQualityTest дойти до сохранения бюджета (оно блокируется на
	// persistMu, который держит тест).
	time.Sleep(150 * time.Millisecond)

	type statusRes struct {
		out map[string]any
		err *protocol.Error
	}
	statusCh := make(chan statusRes, 1)
	go func() {
		out, perr := s.dispatch("quality.test", map[string]any{"operation_id": "op-persist-order", "action": "status"})
		statusCh <- statusRes{out, perr}
	}()
	select {
	case res := <-statusCh:
		st, _ := res.out["state"].(string)
		t.Fatalf("status вернул %q до записи бюджета на диск (порядок «сначала состояние, потом persist» нарушен): %#v %v", st, res.out, res.err)
	case <-time.After(250 * time.Millisecond):
		// Ожидаемо: status ждёт m.mu, пока идёт запись бюджета.
	}
	m.persistMu.Unlock()
	persistHeld = false

	var final statusRes
	select {
	case final = <-statusCh:
	case <-time.After(3 * time.Second):
		t.Fatal("status не вернулся после освобождения persistMu")
	}
	if final.err != nil || final.out["state"] != "failed" {
		t.Fatalf("итог задачи: %#v %v", final.out, final.err)
	}
	raw, err := os.ReadFile(filepath.Join(s.dataDir, qualityBudgetFile))
	if err != nil || len(raw) == 0 {
		t.Fatalf("файл бюджета не записан к моменту терминального статуса: err=%v len=%d", err, len(raw))
	}
}

// TestQualityTestTargetsSettingsAndValidation — quality_test_targets:
// строгая валидация при settings.patch; RPC принимает только цель из
// списка, пустой список и чужая цель — INVALID_PARAMS без сети.
func TestQualityTestTargetsSettingsAndValidation(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, e := qStart(s, "op-empty", nil); e == nil || e.Kind != protocol.KindInvalidParams ||
		!strings.Contains(e.Message, "не настроены тестовые ресурсы") {
		t.Fatalf("пустой список: %v", e)
	}
	if _, err := s.store.Load(); err != nil {
		t.Fatal(err)
	}
	patch := func(op string, targets any) (map[string]any, *protocol.Error) {
		cur, lerr := s.store.Load()
		if lerr != nil {
			t.Fatal(lerr)
		}
		return s.dispatch("settings.patch", map[string]any{
			"operation_id":        op,
			"expected_config_rev": json.Number(strconv.FormatInt(int64(cur.Revision), 10)),
			"patch":               map[string]any{"quality_test_targets": targets},
		})
	}
	bad := map[string]any{
		"http":        []any{"http://example.com/probe.bin"},
		"userinfo":    []any{"https://user:pass@example.com/probe.bin"},
		"query":       []any{"https://example.com/probe.bin?a=1"},
		"fragment":    []any{"https://example.com/probe.bin#x"},
		"loopback":    []any{"https://127.0.0.1/probe.bin"},
		"private":     []any{"https://10.0.0.1/probe.bin"},
		"cgnat":       []any{"https://100.64.0.1/probe.bin"},
		"linklocal":   []any{"https://169.254.1.1/probe.bin"},
		"localhost":   []any{"https://localhost/probe.bin"},
		"singlelabel": []any{"https://intranet/probe.bin"},
		"nopath":      []any{"https://example.com"},
		"rootpath":    []any{"https://example.com/"},
		"badport":     []any{"https://example.com:99999/probe.bin"},
		"notstr":      []any{"https://example.com/probe.bin", 5},
		"notlist":     "https://example.com/probe.bin",
		"duplicate":   []any{"https://example.com/probe.bin", "https://example.com/probe.bin"},
		"toolong": []any{
			"https://a.example.com/1", "https://b.example.com/2", "https://c.example.com/3",
			"https://d.example.com/4", "https://e.example.com/5", "https://f.example.com/6",
			"https://g.example.com/7", "https://h.example.com/8", "https://i.example.com/9",
		},
	}
	i := 0
	for name, targets := range bad {
		i++
		if _, e := patch("bad-"+strconv.Itoa(i), targets); e == nil || e.Kind != protocol.KindInvalidParams {
			t.Errorf("%s: %v, хотим INVALID_PARAMS", name, e)
		}
	}
	// Невалидный патч ревизию не меняет.
	st, lerr := s.store.Load()
	if lerr != nil {
		t.Fatal(lerr)
	}
	if st.Revision != 0 {
		t.Fatalf("ревизия изменилась после отклонённых патчей: %d", st.Revision)
	}
	good := []any{"https://example.com/probe.bin", "https://cdn.example.org/speed/test.bin"}
	if _, e := patch("good-1", good); e != nil {
		t.Fatalf("валидный список: %v", e)
	}
	got, perr := s.dispatch("settings.get", map[string]any{"keys": []any{"quality_test_targets"}})
	if perr != nil {
		t.Fatalf("settings.get: %v", perr)
	}
	settingsMap := got["settings"].(map[string]any)
	list, ok := settingsMap["quality_test_targets"].([]any)
	if !ok || len(list) != 2 || list[0] != "https://example.com/probe.bin" {
		t.Fatalf("settings.get quality_test_targets = %#v", settingsMap["quality_test_targets"])
	}
	// Чужая цель отклоняется до любых сетевых действий.
	if _, e := qStart(s, "op-foreign", map[string]any{"target": "https://evil.example/probe.bin"}); e == nil || e.Kind != protocol.KindInvalidParams {
		t.Fatalf("чужая цель: %v, хотим INVALID_PARAMS", e)
	}
	if _, e := qStart(s, "op-foreign-2", map[string]any{"target": "https://example.com/other.bin"}); e == nil || e.Kind != protocol.KindInvalidParams {
		t.Fatalf("другой путь: %v, хотим INVALID_PARAMS", e)
	}
	// Очистка списка разрешена и снова даёт понятную ошибку.
	if _, e := patch("good-2", []any{}); e != nil {
		t.Fatalf("очистка списка: %v", e)
	}
	if _, e := qStart(s, "op-empty-2", nil); e == nil || !strings.Contains(e.Message, "не настроены тестовые ресурсы") {
		t.Fatalf("после очистки: %v", e)
	}
}

// TestQualityTestServiceAddressCheck — проверка ответа DNS: любой служебный
// адрес в смешанном ответе отклоняет цель; loopback допустим только
// тестовым адаптером.
func TestQualityTestServiceAddressCheck(t *testing.T) {
	public4 := netip.MustParseAddr("93.184.216.34")
	public6 := netip.MustParseAddr("2606:2800:220:1:248:1893:25c8:1946")
	if err := checkQualityAddrs([]netip.Addr{public4, public6}, false); err != nil {
		t.Fatalf("публичные адреса отклонены: %v", err)
	}
	blocked := []string{
		"127.0.0.1", "10.0.0.1", "172.16.0.1", "192.168.1.1", "100.64.0.1",
		"169.254.1.1", "224.0.0.1", "0.0.0.0", "255.255.255.255", "192.0.2.1",
		"198.18.0.1", "240.0.0.1", "::1", "fc00::1", "fe80::1", "ff02::1", "::",
		"::ffff:10.0.0.1", "2001:db8::1",
	}
	for _, s := range blocked {
		a := netip.MustParseAddr(s)
		if err := checkQualityAddrs([]netip.Addr{a}, false); err == nil {
			t.Errorf("%s должен быть отклонён", s)
		}
		if err := checkQualityAddrs([]netip.Addr{public4, a}, false); err == nil {
			t.Errorf("смешанный ответ с %s должен быть отклонён", s)
		}
	}
	if err := checkQualityAddrs([]netip.Addr{public4, netip.MustParseAddr("10.0.0.1")}, true); err == nil {
		t.Error("тестовый адаптер не должен разрешать private")
	}
	if err := checkQualityAddrs([]netip.Addr{netip.MustParseAddr("127.0.0.1")}, true); err != nil {
		t.Errorf("тестовый адаптер должен разрешать loopback: %v", err)
	}
	if _, err := validateQualityTargetURL("https://127.0.0.1:8443/probe.bin", false); err == nil {
		t.Error("loopback-литерал без адаптера должен быть отклонён")
	}
	if _, err := validateQualityTargetURL("https://127.0.0.1:8443/probe.bin", true); err != nil {
		t.Errorf("loopback-литерал с адаптером: %v", err)
	}
	if err := checkQualityAddrs(nil, false); err == nil {
		t.Error("пустой ответ DNS должен быть ошибкой")
	}
}

// TestQualityTestIdempotencyAndConflict — повтор start с тем же
// operation_id идемпотентен (одна загрузка), другие параметры — конфликт;
// status после завершения стабилен; expected_rev сверяется с ревизией.
func TestQualityTestIdempotencyAndConflict(t *testing.T) {
	var hits atomic.Int64
	body := bytes.Repeat([]byte("f"), 8<<10)
	release := make(chan struct{})
	ts, cfg := qFixture(t, func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		<-release
		w.Header().Set("Content-Length", strconv.Itoa(len(body)))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(body)
	})
	s := qServer(t, "", ts, cfg, automation.Defaults(), nil)

	// Неверная ревизия — STALE_REVISION, задача не создаётся.
	if _, e := qStart(s, "op-rev", map[string]any{"expected_rev": json.Number("999999")}); e == nil || e.Kind != protocol.KindStaleRevision {
		t.Fatalf("неверная ревизия: %v, хотим STALE_REVISION", e)
	}
	// Верная ревизия.
	st, _ := s.store.Load()
	if _, e := qStart(s, "op-rev", map[string]any{"expected_rev": json.Number(strconv.Itoa(st.Revision))}); e != nil {
		t.Fatalf("верная ревизия: %v", e)
	}
	if _, e := qStart(s, "op-rev", map[string]any{"expected_rev": json.Number(strconv.Itoa(st.Revision))}); e != nil {
		t.Fatalf("повтор start: %v", e)
	}
	// Второй start с тем же operation_id, но другими параметрами — конфликт.
	if _, e := qStart(s, "op-rev", map[string]any{"expected_rev": json.Number(strconv.Itoa(st.Revision)), "mode": "extended"}); e == nil || e.Kind != protocol.KindOperationConflict {
		t.Fatalf("конфликт параметров: %v, хотим OPERATION_CONFLICT", e)
	}
	// Второй start с другим operation_id, пока задача выполняется — BUSY.
	if _, e := qStart(s, "op-other", nil); e == nil || e.Kind != protocol.KindBusy || qReasonCode(e) != "quality_test_running" {
		t.Fatalf("второй start при running: %v, хотим BUSY", e)
	}
	close(release)
	final := qWait(t, s, "op-rev")
	if final["state"] != "done" || qInt(t, final, "bytes_read") != int64(len(body)) {
		t.Fatalf("итог: %#v", final)
	}
	if hits.Load() != 1 {
		t.Fatalf("загрузок %d, хотим 1", hits.Load())
	}
	// Повтор после завершения возвращает тот же снимок без новой загрузки.
	again, e := qStart(s, "op-rev", map[string]any{"expected_rev": json.Number(strconv.Itoa(st.Revision))})
	if e != nil {
		t.Fatalf("повтор завершённой: %v", e)
	}
	if again["state"] != "done" || qInt(t, again, "bytes_read") != qInt(t, final, "bytes_read") || hits.Load() != 1 {
		t.Fatalf("повтор вернул %#v, загрузок %d", again, hits.Load())
	}
	// status после завершения стабилен.
	st1 := qStatus(t, s, "op-rev")
	st2 := qStatus(t, s, "op-rev")
	if st1["state"] != "done" || st1["finished_at_ms"] != st2["finished_at_ms"] {
		t.Fatalf("status нестабилен: %#v / %#v", st1, st2)
	}
	// status неизвестного operation_id — idle с текущим бюджетом.
	idle := qStatus(t, s, "op-unknown")
	if idle["state"] != "idle" || qInt(t, idle, "budget_used_bytes") != int64(2*len(body)) || qInt(t, idle, "budget_limit_bytes") != 10<<20 {
		t.Fatalf("idle: %#v", idle)
	}
	if _, e := s.dispatch("quality.test", map[string]any{"operation_id": "op-unknown", "action": "cancel"}); e == nil || e.Kind != protocol.KindInvalidParams {
		t.Fatalf("cancel неизвестной задачи: %v", e)
	}
}

// TestQualityTestConcurrentStart — одновременные start: с одним
// operation_id все получают один снимок и одну загрузку; с разными — ровно
// один запуск, остальные BUSY.
func TestQualityTestConcurrentStart(t *testing.T) {
	var hits atomic.Int64
	body := bytes.Repeat([]byte("g"), 4<<10)
	ts, cfg := qFixture(t, func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Length", strconv.Itoa(len(body)))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(body)
	})
	s := qServer(t, "", ts, cfg, automation.Defaults(), nil)
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			out, e := qStart(s, "op-same", nil)
			if e != nil {
				t.Errorf("одноимённый start: %v", e)
				return
			}
			if out["operation_id"] != "op-same" {
				t.Errorf("operation_id = %v", out["operation_id"])
			}
		}()
	}
	wg.Wait()
	if final := qWait(t, s, "op-same"); final["state"] != "done" || qInt(t, final, "bytes_read") != int64(len(body)) {
		t.Fatalf("одноимённый итог: %#v", final)
	}
	if hits.Load() != 1 {
		t.Fatalf("одноимённые start: загрузок %d, хотим 1", hits.Load())
	}

	// Разные operation_id одновременно: один стартует, прочие получают BUSY.
	release := make(chan struct{})
	ts2, cfg2 := qFixture(t, func(w http.ResponseWriter, r *http.Request) {
		<-release
		w.Header().Set("Content-Length", strconv.Itoa(len(body)))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(body)
	})
	s2 := qServer(t, "", ts2, cfg2, automation.Defaults(), nil)
	errs := make(chan *protocol.Error, 2)
	var winner atomic.Value
	for i := 0; i < 2; i++ {
		i := i
		go func() {
			out, e := qStart(s2, "op-race-"+strconv.Itoa(i), nil)
			if e == nil {
				winner.Store(out["operation_id"].(string))
			}
			errs <- e
		}()
	}
	// Ждём, пока одна задача точно станет running.
	deadline := time.Now().Add(2 * time.Second)
	for winner.Load() == nil && time.Now().Before(deadline) {
		time.Sleep(2 * time.Millisecond)
	}
	if winner.Load() == nil {
		t.Fatal("ни один start не прошёл")
	}
	close(release)
	e1, e2 := <-errs, <-errs
	okCount, busyCount := 0, 0
	for _, e := range []*protocol.Error{e1, e2} {
		switch {
		case e == nil:
			okCount++
		case e.Kind == protocol.KindBusy:
			busyCount++
		default:
			t.Fatalf("неожиданная ошибка гонки: %v", e)
		}
	}
	if okCount != 1 || busyCount != 1 {
		t.Fatalf("гонка разных operation_id: ok=%d busy=%d, хотим 1/1", okCount, busyCount)
	}
	win := winner.Load().(string)
	if final := qWait(t, s2, win); final["state"] != "done" {
		t.Fatalf("победитель гонки: %#v", final)
	}
}

// TestQualityTestBudgetPersistsAcrossRestart — бюджет сохраняется в
// профиле: после перезапуска сервера использованное видно, лимит берётся из
// текущих настроек.
func TestQualityTestBudgetPersistsAcrossRestart(t *testing.T) {
	dir := t.TempDir()
	body := bytes.Repeat([]byte("h"), 4096)
	ts, cfg := qFixture(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", strconv.Itoa(len(body)))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(body)
	})
	s := qServer(t, dir, ts, cfg, automation.Defaults(), nil)
	if _, perr := qStart(s, "op-persist", nil); perr != nil {
		t.Fatalf("start: %v", perr)
	}
	if final := qWait(t, s, "op-persist"); final["state"] != "done" {
		t.Fatalf("итог: %#v", final)
	}
	next, err := NewServer(dir)
	if err != nil {
		t.Fatal(err)
	}
	idle := qStatus(t, next, "op-after-restart")
	if idle["state"] != "idle" || qInt(t, idle, "budget_used_bytes") != int64(2*len(body)) || qInt(t, idle, "budget_limit_bytes") != 10<<20 {
		t.Fatalf("после перезапуска: %#v", idle)
	}
}
