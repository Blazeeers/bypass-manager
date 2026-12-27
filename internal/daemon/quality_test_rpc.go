package daemon

import (
	"context"
	"crypto/tls"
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
	"sync"
	"sync/atomic"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/domain/automation"
	"github.com/Blazeeers/bypass-manager/internal/domain/quality"
	"github.com/Blazeeers/bypass-manager/internal/domain/routing"
	"github.com/Blazeeers/bypass-manager/internal/kernel/operations"
	"github.com/Blazeeers/bypass-manager/internal/protocol"
)

// settingQualityTestTargets — ключ настроек со списком доверенных тестовых
// ресурсов quality.test: только HTTPS URL с известным объектом. Произвольные
// URL из параметров RPC вне этого списка отклоняются.
const settingQualityTestTargets = "quality_test_targets"

const maxQualityTestTargets = 8

// qualityBudgetFile — файл сохранения бюджета диагностических загрузок в
// каталоге данных профиля (переживает перезапуск и смену сети).
const qualityBudgetFile = "quality_budget.json"

// Режимы и пределы объёма тела quality.test (раздел 6/10 плана).
const (
	qualityTestSmallDefault    = 64 << 10  // 64 КиБ
	qualityTestSmallMax        = 256 << 10 // жёсткий предел small
	qualityTestExtendedDefault = 2 << 20
	qualityTestExtendedMax     = 2 << 20
	qualityTestFullMax         = 20 << 20 // только вручную, с явным bytes

	qualityTestSmallTimeout    = 5 * time.Second
	qualityTestExtendedTimeout = 12 * time.Second
	qualityTestFullTimeout     = 60 * time.Second
)

// QualityTestAdapter — тестовый адаптер quality.test. Нулевое значение
// выключено: только публичные адреса (без loopback) и системный TLS с
// проверкой сертификата. В тестах адаптер разрешает loopback-фикстуру
// httptest.NewTLSServer и доверяет её сертификату; в продакшне не ставится.
// Тайм-ауты и часы — швы тестов (0 и nil — значения по умолчанию).
type QualityTestAdapter struct {
	dial            func(context.Context, string) (net.Conn, error)
	AllowLoopback   bool
	TLSConfig       *tls.Config
	TimeoutSmall    time.Duration
	TimeoutExtended time.Duration
	TimeoutFull     time.Duration
	Now             func() time.Time
}

func (a QualityTestAdapter) timeout(mode string) time.Duration {
	switch mode {
	case "extended":
		if a.TimeoutExtended > 0 {
			return a.TimeoutExtended
		}
		return qualityTestExtendedTimeout
	case "full":
		if a.TimeoutFull > 0 {
			return a.TimeoutFull
		}
		return qualityTestFullTimeout
	default:
		if a.TimeoutSmall > 0 {
			return a.TimeoutSmall
		}
		return qualityTestSmallTimeout
	}
}

// SetQualityTestAdapter задаёт тестовый адаптер quality.test (до первого
// вызова RPC). По умолчанию выключен.
func (s *Server) SetQualityTestAdapter(a QualityTestAdapter) {
	s.qualityTestMu.Lock()
	s.qualityTestAdapter = a
	s.qualityTestMu.Unlock()
}

// SetQualityTestMetered задаёт детектор лимитной сети для respect_metered
// (nil — сеть без лимита).
func (s *Server) SetQualityTestMetered(fn func() bool) {
	s.qualityTestMu.Lock()
	s.qualityTestMetered = fn
	s.qualityTestMu.Unlock()
}

func (s *Server) qualityTestAdapterSnapshot() QualityTestAdapter {
	s.qualityTestMu.Lock()
	defer s.qualityTestMu.Unlock()
	return s.qualityTestAdapter
}

func (s *Server) qualityTestMeteredNow() bool {
	s.qualityTestMu.Lock()
	fn := s.qualityTestMetered
	s.qualityTestMu.Unlock()
	if fn == nil {
		return false
	}
	return fn()
}

// qualityTestTask — состояние одной диагностической проверки. Поля
// результата меняются под qualityTestManager.mu; done закрывается после
// финальной записи (ожидание в cancel).
type qualityTestTask struct {
	opID         string
	digest       string
	mode         string
	target       string
	bytesLimit   int64
	state        string
	bytesRead    int64
	bytesCharged int64
	ttfbMS       int64
	steadyBPS    float64
	partial      bool
	confidence   string
	errText      string
	startedAtMS  int64
	finishedAtMS int64
	cancel       context.CancelFunc
	cancelled    atomic.Bool
	done         chan struct{}
}

type qualityTestManager struct {
	comparing  bool
	persistMu  sync.Mutex
	srv        *Server
	mu         sync.Mutex
	budget     *quality.Budget
	budgetPath string
	now        func() time.Time
	tasks      map[string]*qualityTestTask
	order      []string
	current    *qualityTestTask
}

// qualityTestManager — ленивое состояние quality.test: бюджет и задачи.
func (s *Server) qualityTestManager() *qualityTestManager {
	s.qualityTestMu.Lock()
	defer s.qualityTestMu.Unlock()
	if s.qualityTests != nil {
		return s.qualityTests
	}
	now := time.Now
	if s.qualityTestAdapter.Now != nil {
		now = s.qualityTestAdapter.Now
	}
	m := &qualityTestManager{
		srv:        s,
		now:        now,
		tasks:      map[string]*qualityTestTask{},
		budgetPath: filepath.Join(s.dataDir, qualityBudgetFile),
	}
	m.budget = quality.NewBudget(0, now)
	if data, err := os.ReadFile(m.budgetPath); err == nil {
		if restored, ferr := quality.FromJSON(data, 0, now); ferr == nil {
			m.budget = restored
		}
	}
	s.qualityTests = m
	return m
}

func (m *qualityTestManager) evictLocked() {
	const keep = 32
	for len(m.order) > keep {
		removed := false
		for i, id := range m.order {
			t := m.tasks[id]
			if t == nil || t.state != "running" {
				delete(m.tasks, id)
				m.order = append(m.order[:i], m.order[i+1:]...)
				removed = true
				break
			}
		}
		if !removed {
			return
		}
	}
}

func (m *qualityTestManager) viewLocked(t *qualityTestTask) map[string]any {
	out := map[string]any{
		"state":              t.state,
		"operation_id":       t.opID,
		"mode":               t.mode,
		"target":             t.target,
		"bytes_limit":        t.bytesLimit,
		"bytes_read":         t.bytesRead,
		"bytes_charged":      t.bytesCharged,
		"ttfb_ms":            t.ttfbMS,
		"steady_bps":         t.steadyBPS,
		"partial":            t.partial,
		"confidence":         t.confidence,
		"started_at_ms":      t.startedAtMS,
		"finished_at_ms":     t.finishedAtMS,
		"budget_used_bytes":  m.budget.Used(),
		"budget_limit_bytes": m.budget.Limit(),
	}
	if t.errText != "" {
		out["error"] = t.errText
	}
	return out
}

func (m *qualityTestManager) idleViewLocked(opID string) map[string]any {
	return map[string]any{
		"state":              "idle",
		"operation_id":       opID,
		"mode":               "",
		"target":             "",
		"bytes_limit":        int64(0),
		"bytes_read":         int64(0),
		"bytes_charged":      int64(0),
		"ttfb_ms":            int64(0),
		"steady_bps":         float64(0),
		"partial":            false,
		"confidence":         "",
		"started_at_ms":      int64(0),
		"finished_at_ms":     int64(0),
		"budget_used_bytes":  m.budget.Used(),
		"budget_limit_bytes": m.budget.Limit(),
	}
}

func (m *qualityTestManager) status(opID string) map[string]any {
	m.mu.Lock()
	defer m.mu.Unlock()
	if t, ok := m.tasks[opID]; ok {
		return m.viewLocked(t)
	}
	return m.idleViewLocked(opID)
}

func (m *qualityTestManager) cancel(opID string) (map[string]any, *protocol.Error) {
	m.mu.Lock()
	t, ok := m.tasks[opID]
	if !ok {
		m.mu.Unlock()
		return nil, protocol.InvalidParams("неизвестная задача quality.test: " + opID)
	}
	if t.state == "running" {
		t.cancelled.Store(true)
		cancel := t.cancel
		done := t.done
		m.mu.Unlock()
		cancel()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			// Задача не завершилась за отведённое время; status покажет
			// фактическое состояние (отмена уже запрошена).
		}
		m.mu.Lock()
		defer m.mu.Unlock()
		return m.viewLocked(t), nil
	}
	defer m.mu.Unlock()
	return m.viewLocked(t), nil
}

// persistBudget сохраняет бюджет в каталог профиля (атомарно через
// временный файл). Сбой записи не отменяет измерение: в RAM бюджет верен.
func (m *qualityTestManager) persistBudget() {
	m.persistMu.Lock()
	defer m.persistMu.Unlock()
	m.persistBudgetFile()
}

// persistBudgetFile пишет файл бюджета; вызывающий держит persistMu.
func (m *qualityTestManager) persistBudgetFile() {
	data, err := m.budget.Persist()
	if err != nil {
		return
	}
	tmp := m.budgetPath + ".tmp"
	if err := os.WriteFile(tmp, data, 0600); err != nil {
		return
	}
	if err := os.Rename(tmp, m.budgetPath); err != nil {
		_ = os.Remove(tmp)
	}
}

// qualityFreeTextError — ошибка отказа с машиночитаемым кодом в начале
// сообщения и в data.reason_code.
func qualityFreeTextError(code, msg string) *protocol.Error {
	return &protocol.Error{
		Kind:    protocol.KindBusy,
		Message: code + ": " + msg,
		Data:    map[string]any{"reason_code": code},
	}
}

// handleQualityTest — RPC quality.test: отдельная отменяемая диагностическая
// проверка с бюджетом. action=start запускает задачу в фоне и возвращает её
// снимок; status читает снимок по operation_id; cancel отменяет контекст.
// Повтор start с тем же operation_id идемпотентен, с другими параметрами —
// OPERATION_CONFLICT; второй start при выполняющейся задаче — BUSY.
func (s *Server) handleQualityTest(params map[string]any) (map[string]any, *protocol.Error) {
	opID, _ := params["operation_id"].(string)
	action, _ := params["action"].(string)
	if opID == "" || opID != strings.TrimSpace(opID) || len(opID) > 128 {
		return nil, protocol.InvalidParams("operation_id: непустая строка без пробелов по краям")
	}
	m := s.qualityTestManager()
	switch action {
	case "status":
		if st, err := s.store.Load(); err == nil {
			m.budget.SetLimit(automation.BudgetBytes(automation.FromLegacy(st.Data).Budget))
		}
		return m.status(opID), nil
	case "cancel":
		return m.cancel(opID)
	case "start":
		return s.qualityTestStart(m, opID, params)
	}
	return nil, protocol.InvalidParams("action: start|status|cancel")
}

func (s *Server) qualityTestStart(m *qualityTestManager, opID string, params map[string]any) (map[string]any, *protocol.Error) {
	mode := "small"
	if raw, ok := params["mode"]; ok {
		str, _ := raw.(string)
		switch str {
		case "small", "extended", "full":
			mode = str
		default:
			return nil, protocol.InvalidParams("mode: small|extended|full")
		}
	}
	var reqBytes int64
	bytesGiven := false
	if _, ok := params["bytes"]; ok {
		n, ok := intParam(params, "bytes")
		if !ok || n <= 0 {
			return nil, protocol.InvalidParams("bytes: положительное целое")
		}
		reqBytes = n
		bytesGiven = true
	}
	limit, perr := qualityTestByteLimit(mode, reqBytes, bytesGiven)
	if perr != nil {
		return nil, perr
	}
	var expectedRev int64
	hasExpected := false
	if _, ok := params["expected_rev"]; ok {
		n, ok := intParam(params, "expected_rev")
		if !ok {
			return nil, protocol.InvalidParams("expected_rev: целое")
		}
		expectedRev = n
		hasExpected = true
	}
	st, err := s.store.Load()
	if err != nil {
		return nil, protocol.InternalError("чтение настроек")
	}
	if hasExpected && int64(st.Revision) != expectedRev {
		return nil, protocol.NewError(protocol.KindStaleRevision,
			fmt.Sprintf("ревизия настроек: ожидается %d, фактическая %d", expectedRev, st.Revision))
	}
	m.mu.Lock()
	if t, ok := m.tasks[opID]; ok {
		// Повтор того же operation_id: снимок текущей/итоговой задачи;
		// другие параметры под тем же ключом — конфликт.
		digest := operations.Fingerprint(params)
		if t.digest != digest {
			m.mu.Unlock()
			return nil, protocol.NewError(protocol.KindOperationConflict, "operation_id уже занят")
		}
		view := m.viewLocked(t)
		m.mu.Unlock()
		return view, nil
	}
	if m.current != nil && m.current.state == "running" {
		cur := m.current.opID
		m.mu.Unlock()
		return nil, &protocol.Error{
			Kind:    protocol.KindBusy,
			Message: "уже выполняется диагностическая проверка (" + cur + "); дождитесь завершения или отмените её",
			Data:    map[string]any{"operation_id": cur, "reason_code": "quality_test_running"},
		}
	}
	m.mu.Unlock()

	adapter := s.qualityTestAdapterSnapshot()
	targets, terr := qualityTestTargetsFrom(st.Data, adapter.AllowLoopback)
	if terr != nil {
		return nil, protocol.InvalidParams(terr.Error())
	}
	if len(targets) == 0 {
		return nil, protocol.InvalidParams("не настроены тестовые ресурсы: settings.quality_test_targets пуст")
	}
	chosen := targets[0]
	if raw, ok := params["target"]; ok {
		str, ok := raw.(string)
		if !ok || str == "" {
			return nil, protocol.InvalidParams("target: требуется строка")
		}
		found := false
		for _, t := range targets {
			if t == str {
				found = true
				chosen = t
				break
			}
		}
		if !found {
			return nil, protocol.InvalidParams("target не входит в список доверенных тестовых ресурсов (quality_test_targets)")
		}
	}
	u, uerr := validateQualityTargetURL(chosen, adapter.AllowLoopback)
	if uerr != nil {
		return nil, protocol.InvalidParams(uerr.Error())
	}

	settings := routing.SettingsFrom(st.Data)
	_, eff := adaptiveAutomation(st.Data, settings)
	if effectiveString(eff, automation.SwitchActiveChecks) != automation.ActiveChecksConfigured {
		return nil, qualityFreeTextError("active_checks_disabled", "активные проверки выключены (effective active_checks=off)")
	}
	if effectiveBool(eff, automation.SwitchRespectMetered) && s.qualityTestMeteredNow() {
		return nil, qualityFreeTextError("metered", "сеть с лимитным тарифом — диагностические загрузки запрещены")
	}
	hp := s.newHealthProbePolicy(st, settings, s.zapretRunningLegacyForPlan() && !settings.ZapretUserOff)
	policyHost := canonicalPolicyHost(u.Hostname())
	if !hp.routeAllowedMainOnly(policyHost, false) {
		return nil, qualityFreeTextError("path_forbidden", "прямой путь к тестовому ресурсу запрещён политикой")
	}
	resolveCtx, resolveCancel := context.WithTimeout(context.Background(), 5*time.Second)
	addrs, rerr := resolveQualityAddrs(resolveCtx, policyHost)
	resolveCancel()
	if rerr != nil {
		return nil, qualityFreeTextError("path_forbidden", "не удалось проверить адреса тестового ресурса")
	}
	if cerr := checkQualityAddrs(addrs, adapter.AllowLoopback); cerr != nil {
		return nil, qualityFreeTextError("path_forbidden", "адрес тестового ресурса запрещён")
	}
	for _, addr := range addrs {
		if !hp.routeAllowedResolvedMainOnly(policyHost, addr.Unmap().String(), false) {
			return nil, qualityFreeTextError("path_forbidden", "адрес тестового ресурса запрещён политикой")
		}
	}
	pinned := pickQualityAddr(addrs)
	if !pinned.IsValid() {
		return nil, qualityFreeTextError("path_forbidden", "не удалось проверить адреса тестового ресурса")
	}
	// DNS may block for seconds: re-authorize current settings, trusted target
	// list, active checks, metered gate and resolved addresses before charging
	// budget or starting the dial. The pinned address from this resolution is
	// retained.
	budgetLimit, currentRev, revalErr := s.revalidateQualityTest(chosen, policyHost, addrs, pinned, adapter)
	if revalErr != nil {
		return nil, revalErr
	}
	if hasExpected && int64(currentRev) != expectedRev {
		return nil, protocol.NewError(protocol.KindStaleRevision,
			fmt.Sprintf("ревизия настроек: ожидается %d, фактическая %d", expectedRev, currentRev))
	}

	digest := operations.Fingerprint(params)
	m.mu.Lock()
	if t, ok := m.tasks[opID]; ok {
		// Гонка двух одновременных start с одним operation_id.
		if t.digest != digest {
			m.mu.Unlock()
			return nil, protocol.NewError(protocol.KindOperationConflict, "operation_id уже занят")
		}
		view := m.viewLocked(t)
		m.mu.Unlock()
		return view, nil
	}
	if m.current != nil && m.current.state == "running" {
		cur := m.current.opID
		m.mu.Unlock()
		return nil, &protocol.Error{
			Kind:    protocol.KindBusy,
			Message: "уже выполняется диагностическая проверка (" + cur + "); дождитесь завершения или отмените её",
			Data:    map[string]any{"operation_id": cur, "reason_code": "quality_test_running"},
		}
	}
	if m.comparing {
		m.mu.Unlock()
		return nil, protocol.NewError(protocol.KindBusy, "VPN comparison running")
	}
	m.budget.SetLimit(budgetLimit)
	if !m.budget.Reserve(limit * 2) {
		used := m.budget.Used()
		m.mu.Unlock()
		return nil, &protocol.Error{
			Kind:    protocol.KindBusy,
			Message: fmt.Sprintf("budget_exhausted: израсходовано %d из %d байт за скользящий час", used, budgetLimit),
			Data:    map[string]any{"reason_code": "budget_exhausted", "budget_used_bytes": used, "budget_limit_bytes": budgetLimit},
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	task := &qualityTestTask{
		opID:        opID,
		digest:      digest,
		mode:        mode,
		target:      maskHost(u.Hostname()),
		bytesLimit:  limit,
		state:       "running",
		startedAtMS: m.now().UnixMilli(),
		cancel:      cancel,
		done:        make(chan struct{}),
	}
	m.tasks[opID] = task
	m.order = append(m.order, opID)
	m.evictLocked()
	m.current = task
	view := m.viewLocked(task)
	m.mu.Unlock()
	go s.runQualityTest(m, task, ctx, adapter, u, chosen, limit, pinned, addrs)
	return view, nil
}

// revalidateQualityTest reloads live settings and re-authorizes a resolved
// quality target before budget reservation or dialing. It never performs DNS
// and preserves the already chosen pinned address.
func (s *Server) revalidateQualityTest(chosen, policyHost string, addrs []netip.Addr, pinned netip.Addr, adapter QualityTestAdapter) (int64, int, *protocol.Error) {
	st, err := s.store.Load()
	if err != nil {
		return 0, 0, protocol.InternalError("чтение настроек")
	}
	targets, terr := qualityTestTargetsFrom(st.Data, adapter.AllowLoopback)
	if terr != nil || len(targets) == 0 {
		return 0, st.Revision, qualityFreeTextError("path_forbidden", "тестовый ресурс исключён из доверенного списка")
	}
	found := false
	for _, target := range targets {
		if target == chosen {
			found = true
			break
		}
	}
	if !found {
		return 0, st.Revision, qualityFreeTextError("path_forbidden", "тестовый ресурс исключён из доверенного списка")
	}
	if _, verr := validateQualityTargetURL(chosen, adapter.AllowLoopback); verr != nil {
		return 0, st.Revision, qualityFreeTextError("path_forbidden", "тестовый ресурс больше не разрешён")
	}
	settings := routing.SettingsFrom(st.Data)
	auto, eff := adaptiveAutomation(st.Data, settings)
	if effectiveString(eff, automation.SwitchActiveChecks) != automation.ActiveChecksConfigured {
		return 0, st.Revision, qualityFreeTextError("active_checks_disabled", "активные проверки выключены (effective active_checks=off)")
	}
	if effectiveBool(eff, automation.SwitchRespectMetered) && s.qualityTestMeteredNow() {
		return 0, st.Revision, qualityFreeTextError("metered", "сеть с лимитным тарифом — диагностические загрузки запрещены")
	}
	hp := s.newHealthProbePolicy(st, settings, s.zapretRunningLegacyForPlan() && !settings.ZapretUserOff)
	if !hp.routeAllowedMainOnly(policyHost, false) {
		return 0, st.Revision, qualityFreeTextError("path_forbidden", "прямой путь к тестовому ресурсу запрещён политикой")
	}
	if !pinned.IsValid() {
		return 0, st.Revision, qualityFreeTextError("path_forbidden", "не удалось проверить адреса тестового ресурса")
	}
	if len(addrs) == 0 {
		addrs = []netip.Addr{pinned}
	}
	for _, addr := range addrs {
		if !addr.IsValid() || !hp.routeAllowedResolvedMainOnly(policyHost, addr.Unmap().String(), false) {
			return 0, st.Revision, qualityFreeTextError("path_forbidden", "адрес тестового ресурса запрещён политикой")
		}
	}
	if !hp.routeAllowedResolvedMainOnly(policyHost, pinned.Unmap().String(), false) {
		return 0, st.Revision, qualityFreeTextError("path_forbidden", "адрес тестового ресурса запрещён политикой")
	}
	return automation.BudgetBytes(auto.Budget), st.Revision, nil
}

func qualityRevalidateReason(perr *protocol.Error) string {
	if perr != nil && perr.Data != nil {
		if m, ok := perr.Data.(map[string]any); ok {
			if code, _ := m["reason_code"].(string); code != "" {
				return code
			}
		}
	}
	return "path_forbidden"
}

func (s *Server) runQualityTest(m *qualityTestManager, t *qualityTestTask, ctx context.Context, adapter QualityTestAdapter, u *url.URL, chosen string, limit int64, pinned netip.Addr, addrs []netip.Addr) {
	defer close(t.done)
	timeout := adapter.timeout(t.mode)
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	policyHost := canonicalPolicyHost(u.Hostname())
	budgetLimit, _, rerr := s.revalidateQualityTest(chosen, policyHost, addrs, pinned, adapter)
	var res qualityProbeResult
	switch {
	case rerr != nil:
		res = qualityProbeResult{failed: true, errCode: qualityRevalidateReason(rerr)}
	case budgetLimit < limit*2:
		res = qualityProbeResult{failed: true, errCode: "budget_exhausted"}
	default:
		res = fetchQualityProbeAt(runCtx, adapter, u, limit, pinned)
	}
	charged := res.bytesRead * 2

	m.mu.Lock()
	m.budget.Commit(charged)
	state := "done"
	errText := res.errCode
	confidence := res.confidence
	partial := res.partial
	switch {
	case t.cancelled.Load():
		state = "cancelled"
		errText = "cancelled"
		if res.bytesRead > 0 {
			partial = true
			confidence = "low"
		} else {
			confidence = ""
		}
	case res.failed:
		state = "failed"
		partial = false
		confidence = ""
	}
	// Бюджет на диске фиксируется ДО публикации терминального состояния:
	// иначе status уже отдаёт done/failed (и тест/вызывающий считает задачу
	// завершённой, а TempDir/остановка демона удаляют каталог), пока запись
	// файла бюджета ещё идёт. m.mu держится на время записи, поэтому
	// состояние задачи и файл бюджета становятся видимыми согласованно.
	m.persistMu.Lock()
	m.persistBudgetFile()
	m.persistMu.Unlock()
	t.state = state
	t.bytesRead = res.bytesRead
	t.bytesCharged = charged
	t.ttfbMS = res.ttfbMS
	t.steadyBPS = res.steadyBPS
	t.partial = partial
	t.confidence = confidence
	t.errText = errText
	t.finishedAtMS = m.now().UnixMilli()
	if t.finishedAtMS < t.startedAtMS {
		t.finishedAtMS = t.startedAtMS
	}
	if m.current == t {
		m.current = nil
	}
	m.mu.Unlock()
}

// qualityTestByteLimit — предел тела по режиму. full допустим только с
// явным bytes (ручной вызов RPC) и не больше 20 МиБ.
func qualityTestByteLimit(mode string, reqBytes int64, given bool) (int64, *protocol.Error) {
	switch mode {
	case "small":
		if !given {
			return qualityTestSmallDefault, nil
		}
		if reqBytes < 1 || reqBytes > qualityTestSmallMax {
			return 0, protocol.InvalidParams(fmt.Sprintf("bytes: для small допустимо 1..%d", qualityTestSmallMax))
		}
		return reqBytes, nil
	case "extended":
		if !given {
			return qualityTestExtendedDefault, nil
		}
		if reqBytes < 1 || reqBytes > qualityTestExtendedMax {
			return 0, protocol.InvalidParams(fmt.Sprintf("bytes: для extended допустимо 1..%d", qualityTestExtendedMax))
		}
		return reqBytes, nil
	case "full":
		if !given {
			return 0, protocol.InvalidParams("mode=full требует явного bytes (ручной полный тест)")
		}
		if reqBytes < 1 || reqBytes > qualityTestFullMax {
			return 0, protocol.InvalidParams(fmt.Sprintf("bytes: для full допустимо 1..%d", qualityTestFullMax))
		}
		return reqBytes, nil
	}
	return 0, protocol.InvalidParams("mode: small|extended|full")
}

// ---- Валидация целей и служебных адресов ----

var qualityBlockedPrefixes = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"), // CGNAT
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("255.255.255.255/32"),
	netip.MustParsePrefix("2001:db8::/32"),
	netip.MustParsePrefix("64:ff9b::/96"),
	netip.MustParsePrefix("2002::/16"),
}

// isPublicQualityAddr — адрес пригоден для диагностической загрузки:
// только глобально маршрутизируемый unicast вне служебных диапазонов
// (private/loopback/CGNAT/link-local/multicast/unspecified и т.п. — отказ).
func isPublicQualityAddr(a netip.Addr) bool {
	a = a.Unmap()
	if !a.IsValid() || !a.IsGlobalUnicast() {
		return false
	}
	if a.IsPrivate() || a.IsLoopback() || a.IsLinkLocalUnicast() || a.IsLinkLocalMulticast() ||
		a.IsMulticast() || a.IsInterfaceLocalMulticast() || a.IsUnspecified() {
		return false
	}
	for _, p := range qualityBlockedPrefixes {
		if p.Contains(a) {
			return false
		}
	}
	return true
}

// checkQualityAddrs проверяет весь ответ DNS: любой служебный адрес в
// смешанном ответе — отказ целиком. allowLoopback — только тестовый адаптер.
func checkQualityAddrs(addrs []netip.Addr, allowLoopback bool) error {
	if len(addrs) == 0 {
		return errors.New("нет адресов")
	}
	for _, a := range addrs {
		a = a.Unmap()
		if !a.IsValid() {
			return errors.New("некорректный адрес")
		}
		if allowLoopback && a.IsLoopback() {
			continue
		}
		if !isPublicQualityAddr(a) {
			return errors.New("служебный адрес в ответе DNS")
		}
	}
	return nil
}

func pickQualityAddr(addrs []netip.Addr) netip.Addr {
	var first netip.Addr
	for _, a := range addrs {
		a = a.Unmap()
		if !a.IsValid() {
			continue
		}
		if !first.IsValid() {
			first = a
		}
		if a.Is4() {
			return a
		}
	}
	return first
}

// qualityLookupIPAddr is the DNS seam for quality target authorization; tests
// may substitute a deterministic resolver.
var qualityLookupIPAddr = func(ctx context.Context, host string) ([]net.IPAddr, error) {
	return net.DefaultResolver.LookupIPAddr(ctx, host)
}

func resolveQualityAddrs(ctx context.Context, host string) ([]netip.Addr, error) {
	h := strings.TrimSuffix(strings.ToLower(host), ".")
	if addr, err := netip.ParseAddr(h); err == nil {
		return []netip.Addr{addr.Unmap()}, nil
	}
	ips, err := qualityLookupIPAddr(ctx, h)
	if err != nil {
		return nil, err
	}
	out := make([]netip.Addr, 0, len(ips))
	for _, ip := range ips {
		addr, ok := netip.AddrFromSlice(ip.IP)
		if !ok {
			continue
		}
		out = append(out, addr.Unmap())
	}
	if len(out) == 0 {
		return nil, errors.New("нет адресов")
	}
	return out, nil
}

func canonicalPolicyHost(host string) string {
	h := strings.TrimSpace(host)
	if len(h) >= 2 && h[0] == '[' && h[len(h)-1] == ']' {
		h = h[1 : len(h)-1]
	}
	if addr, err := netip.ParseAddr(h); err == nil {
		return addr.Unmap().String()
	}
	return strings.ToLower(strings.TrimSuffix(h, "."))
}

// authorizeComparisonTarget validates policy permissions for an automatic
// quality comparison target (host and every resolved, unmapped address) and
// returns the pinned approved address plus the policy-allowed candidate tags.
// A nil tag set means no profile policy is active (legacy behavior).
func (a *AdaptiveSession) authorizeComparisonTarget(ctx context.Context, host string, port int, udp, allowLoopback bool, targetRaw string) (map[string]bool, netip.Addr, bool) {
	var zero netip.Addr
	if a == nil || a.owner == nil || port < 1 || port > 65535 {
		return nil, zero, false
	}
	st, err := a.owner.store.Load()
	if err != nil || st == nil {
		return nil, zero, false
	}
	settings := routing.SettingsFrom(st.Data)
	zapret := a.owner.zapretRunningLegacyForPlan() && !settings.ZapretUserOff
	hp := a.owner.newHealthProbePolicy(st, settings, zapret)
	canonHost := canonicalPolicyHost(host)
	if !hp.routeAllowedMainOnly(canonHost, true) {
		return nil, zero, false
	}
	addrs, err := resolveQualityAddrs(ctx, canonHost)
	if err != nil {
		return nil, zero, false
	}
	if err := checkQualityAddrs(addrs, allowLoopback); err != nil {
		return nil, zero, false
	}
	pinned := pickQualityAddr(addrs)
	if !pinned.IsValid() {
		return nil, zero, false
	}
	// DNS may block for seconds: recheck the current trusted target, host and
	// every resolved address against fresh policy before returning.
	allowedTags, ok := a.currentComparisonAuthorization(host, addrs, pinned, port, udp, allowLoopback, targetRaw)
	if !ok {
		return nil, zero, false
	}
	return allowedTags, pinned, true
}

// currentComparisonAuthorization reloads live settings and reauthorizes an
// automatic comparison target (trusted target identity, host and pinned/
// resolved addresses). It performs no DNS and holds no manager locks.
func (a *AdaptiveSession) currentComparisonAuthorization(host string, addrs []netip.Addr, pinned netip.Addr, port int, udp, allowLoopback bool, targetRaw string) (map[string]bool, bool) {
	if a == nil || a.owner == nil || !pinned.IsValid() || port < 1 || port > 65535 {
		return nil, false
	}
	st, err := a.owner.store.Load()
	if err != nil || st == nil {
		return nil, false
	}
	if udp {
		parsed, perr := parseQualityUDPTarget(st.Data[settingQualityUDPTarget])
		if perr != nil || parsed.Addr != targetRaw || parsed.Addr == "" {
			return nil, false
		}
	} else {
		targets, terr := qualityTestTargetsFrom(st.Data, allowLoopback)
		if terr != nil || len(targets) == 0 {
			return nil, false
		}
		found := false
		for _, target := range targets {
			if target == targetRaw {
				found = true
				break
			}
		}
		if !found {
			return nil, false
		}
	}
	settings := routing.SettingsFrom(st.Data)
	hp := a.owner.newHealthProbePolicy(st, settings, a.owner.zapretRunningLegacyForPlan() && !settings.ZapretUserOff)
	canonHost := canonicalPolicyHost(host)
	if !hp.routeAllowedMainOnly(canonHost, true) || !hp.routeAllowedResolvedMainOnly(canonHost, pinned.Unmap().String(), true) {
		return nil, false
	}
	if len(addrs) == 0 {
		addrs = []netip.Addr{pinned}
	}
	for _, addr := range addrs {
		if !addr.IsValid() || !hp.routeAllowedResolvedMainOnly(canonHost, addr.Unmap().String(), true) {
			return nil, false
		}
	}
	allowedTags := map[string]bool(nil)
	target := net.JoinHostPort(canonHost, strconv.Itoa(port))
	if dec, choice, ok := a.policyDecisionReserve(target, "", 0, udp, false); ok && choice.Policy != nil {
		allowedTags = make(map[string]bool, len(dec.Allowed))
		for _, tag := range dec.Allowed {
			allowedTags[tag] = true
		}
	}
	return allowedTags, true
}

func validateQualityHostname(h string) error {
	if h == "" || len(h) > 253 {
		return errors.New("цель: недопустимая длина домена")
	}
	if !strings.Contains(h, ".") {
		return errors.New("цель: домен должен быть полным (FQDN)")
	}
	for _, suffix := range []string{".localhost", ".local", ".internal", ".home.arpa", ".lan", ".localdomain"} {
		if strings.HasSuffix(h, suffix) {
			return errors.New("цель: локальный домен запрещён")
		}
	}
	for _, label := range strings.Split(h, ".") {
		if label == "" || len(label) > 63 {
			return errors.New("цель: недопустимая метка домена")
		}
		if label[0] == '-' || label[len(label)-1] == '-' {
			return errors.New("цель: недопустимая метка домена")
		}
		for i := 0; i < len(label); i++ {
			c := label[i]
			if (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-' {
				continue
			}
			return errors.New("цель: недопустимый символ в домене")
		}
	}
	return nil
}

// validateQualityTargetURL — строгая проверка доверенного тестового ресурса:
// только https, без userinfo/query/fragment, путь к объекту обязателен; IP-
// литерал служебного диапазона запрещён (loopback — только тестовый адаптер).
func validateQualityTargetURL(raw string, allowLoopback bool) (*url.URL, error) {
	if raw == "" || raw != strings.TrimSpace(raw) || len(raw) > 2048 {
		return nil, errors.New("цель: непустая строка до 2048 символов без пробелов по краям")
	}
	if strings.ContainsAny(raw, " \t\r\n\\") || strings.Contains(raw, "#") {
		return nil, errors.New("цель: недопустимые символы в URL")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return nil, errors.New("цель: некорректный URL")
	}
	if u.Scheme != "https" {
		return nil, errors.New("цель: допустим только https")
	}
	if u.Opaque != "" || u.Host == "" {
		return nil, errors.New("цель: нужен хост")
	}
	if u.User != nil {
		return nil, errors.New("цель: userinfo запрещён")
	}
	if u.RawQuery != "" || u.ForceQuery {
		return nil, errors.New("цель: query запрещён")
	}
	if u.Fragment != "" {
		return nil, errors.New("цель: fragment запрещён")
	}
	if u.Path == "" || u.Path == "/" {
		return nil, errors.New("цель: нужен путь к известному объекту")
	}
	if !strings.HasPrefix(u.Path, "/") {
		return nil, errors.New("цель: путь должен начинаться с /")
	}
	host := u.Hostname()
	if host == "" {
		return nil, errors.New("цель: пустой хост")
	}
	if p := u.Port(); p != "" {
		n, perr := strconv.Atoi(p)
		if perr != nil || n < 1 || n > 65535 {
			return nil, errors.New("цель: неверный порт")
		}
	}
	h := strings.TrimSuffix(strings.ToLower(host), ".")
	if addr, aerr := netip.ParseAddr(h); aerr == nil {
		addr = addr.Unmap()
		if allowLoopback && addr.IsLoopback() {
			return u, nil
		}
		if !isPublicQualityAddr(addr) {
			return nil, errors.New("цель: IP-литерал служебного диапазона запрещён")
		}
		return u, nil
	}
	if herr := validateQualityHostname(h); herr != nil {
		return nil, herr
	}
	return u, nil
}

func validateQualityTargetList(v any, allowLoopback bool) ([]string, error) {
	var items []any
	switch l := v.(type) {
	case []any:
		items = l
	case []string:
		items = make([]any, len(l))
		for i, s := range l {
			items[i] = s
		}
	default:
		return nil, errors.New("quality_test_targets: требуется список HTTPS URL")
	}
	if len(items) > maxQualityTestTargets {
		return nil, fmt.Errorf("quality_test_targets: не больше %d ресурсов", maxQualityTestTargets)
	}
	out := make([]string, 0, len(items))
	seen := make(map[string]bool, len(items))
	for i, it := range items {
		str, ok := it.(string)
		if !ok {
			return nil, fmt.Errorf("quality_test_targets[%d]: требуется строка", i)
		}
		if _, err := validateQualityTargetURL(str, allowLoopback); err != nil {
			return nil, fmt.Errorf("quality_test_targets[%d]: %v", i, err)
		}
		if seen[str] {
			return nil, fmt.Errorf("quality_test_targets[%d]: дубликат", i)
		}
		seen[str] = true
		out = append(out, str)
	}
	return out, nil
}

func qualityTestTargetsFrom(data map[string]any, allowLoopback bool) ([]string, error) {
	raw, ok := data[settingQualityTestTargets]
	if !ok {
		return nil, nil
	}
	return validateQualityTargetList(raw, allowLoopback)
}

// ---- Сетевое измерение ----

var errQualityRedirect = errors.New("redirect_not_allowed")

type qualityProbeChunk struct {
	at time.Duration
	n  int
}

type qualityProbeResult struct {
	bytesRead  int64
	ttfbMS     int64
	steadyBPS  float64
	partial    bool
	confidence string
	errCode    string
	failed     bool
}

// steadyBPS — скорость на устойчивом участке: вторая половина времени
// получения (от середины окна между первым и последним байтом). При слишком
// коротком окне (быстрая локальная фикстура) — по всей передаче с полом 1 мс,
// чтобы не делить на ноль и не получить Inf.
func steadyBPS(chunks []qualityProbeChunk, total int64) float64 {
	if len(chunks) == 0 || total <= 0 {
		return 0
	}
	first := chunks[0].at
	last := chunks[len(chunks)-1].at
	mid := first + (last-first)/2
	var bytes int64
	for _, c := range chunks {
		if c.at >= mid {
			bytes += int64(c.n)
		}
	}
	span := last - mid
	if span < time.Millisecond {
		bytes = total
		span = last - first
		if span < time.Millisecond {
			span = time.Millisecond
		}
	}
	bps := float64(bytes) / span.Seconds()
	if bps < 0 || bps != bps {
		return 0
	}
	return bps
}

// fetchQualityProbe выполняет одну диагностическую загрузку: резолв и
// проверка всех адресов, dial закреплённым публичным IP (без повторного
// резолва), TLS с проверкой сертификата, без редиректов и cookies, тело не
// больше limit (Range лишь просьба серверу; читатель обрывает на лимите).
func fetchQualityProbe(ctx context.Context, adapter QualityTestAdapter, u *url.URL, limit int64) qualityProbeResult {
	res := qualityProbeResult{}
	start := time.Now()
	addrs, err := resolveQualityAddrs(ctx, u.Hostname())
	if err != nil {
		res.failed, res.errCode = true, "dns_failed"
		if ctx.Err() == context.DeadlineExceeded {
			res.errCode = "timeout"
		} else if ctx.Err() != nil {
			res.errCode = "cancelled"
		}
		return res
	}
	if err := checkQualityAddrs(addrs, adapter.AllowLoopback); err != nil {
		res.failed, res.errCode = true, "address_not_allowed"
		return res
	}
	pinned := pickQualityAddr(addrs)
	if !pinned.IsValid() {
		res.failed, res.errCode = true, "dns_failed"
		return res
	}
	return fetchQualityProbeAt(ctx, adapter, u, limit, pinned, start)
}

func fetchQualityProbeAt(ctx context.Context, adapter QualityTestAdapter, u *url.URL, limit int64, pinned netip.Addr, started ...time.Time) qualityProbeResult {
	res := qualityProbeResult{}
	host := u.Hostname()
	port := u.Port()
	if port == "" {
		port = "443"
	}
	start := time.Now()
	if len(started) > 0 && !started[0].IsZero() {
		start = started[0]
	}
	pinned = pinned.Unmap()
	if !pinned.IsValid() {
		res.failed, res.errCode = true, "dns_failed"
		return res
	}
	if err := checkQualityAddrs([]netip.Addr{pinned}, adapter.AllowLoopback); err != nil {
		res.failed, res.errCode = true, "address_not_allowed"
		return res
	}
	dialAddr := net.JoinHostPort(pinned.String(), port)
	tr := &http.Transport{
		Proxy:              nil,
		DisableCompression: true,
		ForceAttemptHTTP2:  false,
		MaxIdleConns:       1,
		DisableKeepAlives:  true,
		DialTLSContext: func(dctx context.Context, network, _ string) (net.Conn, error) {
			d := &net.Dialer{Timeout: 10 * time.Second, KeepAlive: -1}
			var raw net.Conn
			var derr error
			if adapter.dial != nil {
				raw, derr = adapter.dial(dctx, dialAddr)
			} else {
				raw, derr = d.DialContext(dctx, network, dialAddr)
			}
			if derr != nil {
				return nil, derr
			}
			tlsCfg := &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12}
			if adapter.TLSConfig != nil {
				clone := adapter.TLSConfig.Clone()
				if clone.ServerName == "" {
					clone.ServerName = host
				}
				tlsCfg = clone
			}
			conn := tls.Client(raw, tlsCfg)
			if herr := conn.HandshakeContext(dctx); herr != nil {
				raw.Close()
				return nil, herr
			}
			return conn, nil
		},
	}
	defer tr.CloseIdleConnections()
	client := &http.Client{
		Transport: tr,
		Jar:       nil,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return errQualityRedirect
		},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		res.failed, res.errCode = true, "bad_request"
		return res
	}
	req.Header.Set("Range", fmt.Sprintf("bytes=0-%d", limit-1))
	req.Header.Set("Accept-Encoding", "identity")
	req.Header.Set("User-Agent", "bypass-manager-quality-test/1")
	resp, err := client.Do(req)
	if err != nil {
		res.failed = true
		switch {
		case errors.Is(err, errQualityRedirect):
			res.errCode = "redirect_not_allowed"
		case ctx.Err() == context.DeadlineExceeded:
			res.errCode = "timeout"
		case ctx.Err() != nil:
			res.errCode = "cancelled"
		case errors.Is(err, context.DeadlineExceeded):
			res.errCode = "timeout"
		default:
			res.errCode = "request_failed"
		}
		return res
	}
	defer resp.Body.Close()
	status := resp.StatusCode
	if status == 447 || status == 451 || status == 407 {
		res.failed, res.errCode = true, fmt.Sprintf("http_status_%d_not_measurement", status)
		return res
	}
	if status < 200 || status > 299 {
		res.failed, res.errCode = true, fmt.Sprintf("http_status_%d", status)
		return res
	}

	buf := make([]byte, 32*1024)
	var chunks []qualityProbeChunk
	var total int64
	var firstAt time.Duration
	firstSet := false
	eof := false
	var readErr error
	for total < limit {
		want := int64(len(buf))
		if limit-total < want {
			want = limit - total
		}
		n, rerr := resp.Body.Read(buf[:want])
		if n > 0 {
			now := time.Since(start)
			if !firstSet {
				firstAt = now
				firstSet = true
			}
			total += int64(n)
			chunks = append(chunks, qualityProbeChunk{at: now, n: n})
		}
		if rerr != nil {
			if errors.Is(rerr, io.EOF) {
				eof = true
			} else {
				readErr = rerr
			}
			break
		}
	}
	res.bytesRead = total
	if firstSet {
		res.ttfbMS = firstAt.Milliseconds()
	}
	res.steadyBPS = steadyBPS(chunks, total)
	if readErr != nil {
		switch {
		case ctx.Err() == context.DeadlineExceeded:
			res.errCode = "timeout"
		case ctx.Err() != nil:
			res.errCode = "cancelled"
		default:
			res.errCode = "read_failed"
		}
		if total > 0 {
			// Тайм-аут/отмена с уже поступившими данными: это частичный
			// результат, а не ошибка измерения.
			res.partial = true
			res.confidence = "low"
		} else {
			res.failed = true
		}
		return res
	}
	if eof {
		if resp.ContentLength >= 0 && total != resp.ContentLength {
			res.failed, res.errCode = true, "content_length_mismatch"
			return res
		}
		res.confidence = "high"
		return res
	}
	// Остановились на лимите: если сервер прислал ровно столько — полный
	// успех; если Content-Length больше или неизвестен (Range проигнорирован
	// или ответ без длины) — измерение ограничено, уверенность средняя.
	if resp.ContentLength == limit {
		res.confidence = "high"
	} else {
		res.confidence = "medium"
	}
	return res
}
