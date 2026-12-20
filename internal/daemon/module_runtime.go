package daemon

// Рантайм сервисных модулей (P1): жизненный цикл stopped → starting →
// running → stopping → stopped; состояния ошибок failed/degraded/blocked/
// unavailable. Поля: installed, enabled, desired, observed, owner, version,
// generation, readiness, reason, last_transition. Разрешение (enable) само
// по себе не запускает сервис; политика автозапуска — явная, по умолчанию off.
//
// Гарантии:
//   - эксклюзивное право владения: lease на точную версию до запуска;
//   - гонка двух клиентов: запуск один (lease решает победителя);
//   - повтор той же операции (operation_id) даёт прежний результат (журнал);
//   - готовность подтверждает адаптер: PID и открытый порт недостаточны;
//   - остановка: штатное завершение → ограниченное ожидание → завершение
//     только собственного дерева; lease освобождается после Wait;
//   - событие старого поколения не меняет состояние нового;
//   - чужие процессы не усыновляются; при перезапуске демона — сверка
//     журнала и владельца, не факт PID.

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/modulehost"
	"github.com/Blazeeers/bypass-manager/internal/modulestore"
	"github.com/Blazeeers/bypass-manager/internal/protocol"
	"github.com/Blazeeers/bypass-manager/internal/service"
	"github.com/Blazeeers/bypass-manager/internal/service/tgwsproxy"
)

// Состояния рантайма модуля.
const (
	ModRTStopped     = "stopped"
	ModRTStarting    = "starting"
	ModRTRunning     = "running"
	ModRTStopping    = "stopping"
	ModRTFailed      = "failed"
	ModRTDegraded    = "degraded"
	ModRTBlocked     = "blocked"
	ModRTUnavailable = "unavailable"
)

// modRTTransitions — таблица разрешённых переходов.
var modRTTransitions = map[[2]string]bool{
	{ModRTStopped, ModRTStarting}:    true,
	{ModRTStarting, ModRTRunning}:    true,
	{ModRTStarting, ModRTFailed}:     true,
	{ModRTStarting, ModRTBlocked}:    true,
	{ModRTRunning, ModRTStopping}:    true,
	{ModRTRunning, ModRTFailed}:      true,
	{ModRTRunning, ModRTDegraded}:    true,
	{ModRTDegraded, ModRTStopping}:   true,
	{ModRTDegraded, ModRTFailed}:     true,
	{ModRTDegraded, ModRTRunning}:    true,
	{ModRTStopping, ModRTStopped}:    true,
	{ModRTStopping, ModRTFailed}:     true,
	{ModRTFailed, ModRTStopped}:      true,
	{ModRTBlocked, ModRTStopped}:     true,
	{ModRTUnavailable, ModRTStopped}: true,
	{ModRTStopped, ModRTUnavailable}: true,
}

func modRTAllowed(from, to string) bool { return modRTTransitions[[2]string{from, to}] }

// moduleRunState — состояние одного сервиса в рантайме демона.
type moduleRunState struct {
	moduleID       string
	observed       string
	owner          string
	generation     int64
	readiness      string
	readinessFinal bool
	reason         string
	lastTransition time.Time
	lastError      string
	proc           *modulehost.Process
	leaseRelease   func()
	workDir        string
}

// moduleRuntime — реестр рантайма сервисных модулей.
type moduleRuntime struct {
	mu       sync.Mutex
	states   map[string]*moduleRunState
	adapters map[string]service.Adapter // канонический ID → адаптер
	settings *moduleSettingsStore
}

func newModuleRuntime(settings *moduleSettingsStore) *moduleRuntime {
	return &moduleRuntime{
		states:   map[string]*moduleRunState{},
		adapters: map[string]service.Adapter{},
		settings: settings,
	}
}

// Register — подключение адаптера сервиса (канонический ID).
func (r *moduleRuntime) Register(ad service.Adapter) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.adapters[service.CanonicalID(ad.ID())] = ad
}

// Adapter — адаптер сервиса по ID (канонизация псевдонимов).
func (r *moduleRuntime) Adapter(id string) service.Adapter {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.adapters[service.CanonicalID(id)]
}

// moduleRunning — жив ли экземпляр модуля (running/degraded). Одна
// блокировка: state() внутри берёт rt.mu, поэтому снаружи его держать нельзя.
func (r *moduleRuntime) moduleRunning(id string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	st, ok := r.states[id]
	return ok && (st.observed == ModRTRunning || st.observed == ModRTDegraded)
}

func (r *moduleRuntime) state(id string) *moduleRunState {
	r.mu.Lock()
	defer r.mu.Unlock()
	st, ok := r.states[id]
	if !ok {
		st = &moduleRunState{moduleID: id, observed: ModRTStopped, lastTransition: time.Now()}
		r.states[id] = st
	}
	return st
}

func (r *moduleRuntime) setObserved(st *moduleRunState, to, reason string) error {
	if !modRTAllowed(st.observed, to) {
		return fmt.Errorf("переход рантайма %s → %s запрещён", st.observed, to)
	}
	st.observed = to
	st.reason = reason
	st.lastTransition = time.Now()
	return nil
}

// setReason — зафиксировать причину без перехода состояния (сверка).
func (r *moduleRuntime) setReason(st *moduleRunState, reason string) {
	st.reason = reason
	st.lastTransition = time.Now()
}

// snapshot — публичное представление состояния (без секретов).
func (r *moduleRuntime) snapshot(st *moduleRunState, entry modulestore.Entry, enabled bool) map[string]any {
	policy := "off"
	if fields, _ := r.settings.Get(st.moduleID); fields != nil {
		if p, ok := fields["launch_policy"].(string); ok {
			policy = p
		}
	}
	out := map[string]any{
		"module_id":       st.moduleID,
		"installed":       entry.Manifest.ID != "",
		"enabled":         enabled,
		"desired":         policy == "on" && enabled,
		"observed":        st.observed,
		"owner":           st.owner,
		"version":         entry.Manifest.Version,
		"generation":      st.generation,
		"readiness":       st.readiness,
		"reason":          st.reason,
		"last_transition": st.lastTransition.UTC().Format(time.RFC3339),
		"autostart":       policy,
	}
	if st.lastError != "" {
		out["last_error"] = st.lastError
	}
	return out
}

// moduleRuntimeStart — запуск сервисного модуля (IPC modules.runtime.start).
func (s *Server) moduleRuntimeStart(params map[string]any, opID, moduleID string) (map[string]any, *protocol.Error) {
	if s.stopping() {
		return nil, protocol.NewError(protocol.KindBusy, "daemon stopping")
	}
	profileID, _ := params["profile_id"].(string)
	rt := s.moduleRT
	if profileID == "" {
		// Выбранный профиль — постоянная настройка: следующий запуск (в т.ч.
		// автозапуск при сверке) использует его без явного профиля в запросе.
		if fields, _ := rt.settings.Get(moduleID); fields != nil {
			profileID, _ = fields["profile_id"].(string)
		}
	}
	entry, err := s.moduleStore.Get(service.CanonicalID(moduleID))
	if err != nil {
		return nil, protocol.InvalidParams("модуль не установлен: " + moduleID)
	}
	if entry.State != modulestore.StateInstalled {
		return nil, protocol.NewError(protocol.KindPermissionDenied, "модуль отключён: включите сначала modules.enable")
	}
	ad := rt.Adapter(entry.Manifest.ID) // lookup до блокировки rt.mu (мьютекс не реентерабелен)
	if ad == nil {
		return nil, protocol.NewError(protocol.KindFeatureUnavailable, "сервисный адаптер не подключён: "+moduleID)
	}
	st := rt.state(entry.Manifest.ID)
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if s.stopping() {
		return nil, protocol.NewError(protocol.KindBusy, "daemon stopping")
	}
	// Повтор при живом экземпляре — прежний результат (без второго запуска).
	if st.observed == ModRTRunning || st.observed == ModRTDegraded {
		return rt.snapshot(st, entry, true), nil
	}
	if st.observed == ModRTStarting {
		return nil, protocol.NewError(protocol.KindBusy, "запуск уже выполняется")
	}
	// Сброс из состояния ошибки: failed/degraded/blocked/unavailable → stopped.
	switch st.observed {
	case ModRTFailed, ModRTDegraded, ModRTBlocked, ModRTUnavailable:
		if err := rt.setObserved(st, ModRTStopped, "сброс после предыдущего состояния"); err != nil {
			return nil, protocol.InternalError(err.Error())
		}
	}
	// Обнаружение: внешняя установка — блокировка второго запуска.
	det := ad.Detect(context.Background())
	if det.Mode == service.ModeExternal {
		_ = rt.setObserved(st, ModRTBlocked, "внешняя установка: "+det.Reason)
		return nil, protocol.NewError(protocol.KindBusy, fmt.Sprintf("владелец: %s; %s", det.Owner, det.Reason))
	}
	if det.Mode == service.ModeAbsent || det.Mode == service.ModeUnknown {
		_ = rt.setObserved(st, ModRTUnavailable, det.Reason)
		return nil, protocol.NewError(protocol.KindFeatureUnavailable, det.Reason)
	}
	// Эксклюзивное право владения на точную версию (гонка двух клиентов).
	release, lerr := s.moduleStore.Lease(entry.Manifest.ID)
	if lerr != nil {
		return nil, protocol.NewError(protocol.KindBusy, "владение модулем занято: "+lerr.Error())
	}
	// Повторная сверка под блокировкой: установка, enabled, зависимости,
	// платформа, подпись (Runnable проверяет digest слота).
	if _, rerr := s.moduleStore.Runnable(entry.Manifest.ID); rerr != nil {
		release()
		return nil, protocol.NewError(protocol.KindVerifyFailed, "проверенный слот: "+rerr.Error())
	}
	// Приватный рабочий каталог создаётся до подготовки запуска: адаптер
	// получает его в запросе (сигнал готовности пишется туда экземпляром).
	gen := st.generation + 1
	workDir := filepath.Join(s.dataDir, "module-run", fmt.Sprintf("%s-%d", entry.Manifest.ID, gen))
	if err := os.MkdirAll(workDir, 0700); err != nil {
		release()
		return nil, protocol.InternalError("рабочий каталог модуля: " + err.Error())
	}
	if err := os.Remove(filepath.Join(workDir, "ready")); err != nil && !os.IsNotExist(err) {
		release()
		return nil, protocol.InternalError("не удалось очистить маркер готовности")
	}
	if ws, ok := ad.(service.WorkDirSetter); ok {
		ws.SetWorkDir(workDir)
	}
	if tg, ok := ad.(*tgwsproxy.Adapter); ok {
		tg.SetSettings(s.tgSettings())
	}
	plan, perr := ad.PrepareLaunch(context.Background(), service.LaunchRequest{
		Mode:      service.ModeManaged,
		ProfileID: profileID,
		WorkDir:   workDir,
	})
	if perr != nil {
		release()
		os.RemoveAll(workDir)
		_ = rt.setObserved(st, ModRTBlocked, perr.Error())
		return nil, protocol.NewError(protocol.KindBusy, perr.Error())
	}
	plan.Dir = workDir
	var secret []byte
	if plan.SecretPipe != "" {
		sp, ok := ad.(service.SecretProvider)
		if !ok {
			release()
			os.RemoveAll(workDir)
			return nil, protocol.InternalError("канал секрета не поддерживается адаптером")
		}
		hexSecret, serr := sp.EnsureSecret(context.Background())
		if serr != nil {
			release()
			os.RemoveAll(workDir)
			return nil, protocol.InternalError(serr.Error())
		}
		secret = []byte(hexSecret)
	}
	if err := rt.setObserved(st, ModRTStarting, "запуск"); err != nil {
		release()
		os.RemoveAll(workDir)
		return nil, protocol.InternalError(err.Error())
	}
	st.generation = gen
	proc, lerr2 := modulehost.Launch(context.Background(), modulehost.Spec{
		Binary: plan.Binary,
		Args:   plan.Args,
		Env:    plan.Env,
		Dir:    workDir,
		Limits: plan.Limits,
		Secret: secret,
	})
	if lerr2 != nil {
		release()
		os.RemoveAll(workDir)
		_ = rt.setObserved(st, ModRTFailed, "запуск не удался: "+lerr2.Error())
		st.lastError = lerr2.Error()
		return nil, protocol.NewError(protocol.KindVerifyFailed, "запуск модуля: "+lerr2.Error())
	}
	st.proc = proc
	st.leaseRelease = release
	st.workDir = workDir
	st.owner = s.instanceID
	// Наблюдение за смертью процесса: событие старого поколения не меняет
	// состояние нового (сверка поколения и дескриптора процесса).
	go func() {
		<-proc.Done()
		rt.mu.Lock()
		defer rt.mu.Unlock()
		if st.proc == proc && st.generation == gen {
			st.proc = nil
			if st.leaseRelease != nil {
				st.leaseRelease()
				st.leaseRelease = nil
			}
			if st.workDir != "" {
				os.RemoveAll(st.workDir)
				st.workDir = ""
			}
			st.owner = ""
			st.lastError = "процесс завершился неожиданно"
			_ = rt.setObserved(st, ModRTFailed, st.lastError)
			s.publishModuleRuntime("module.runtime", st, "crash", "")
		}
	}()
	// Готовность: подтверждение адаптером (PID недостаточен).
	state, readiness, reason := s.waitModuleReadiness(st, ad, proc)
	switch state {
	case ModRTBlocked:
		_ = proc.Stop()
		<-proc.Done()
		release()
		os.RemoveAll(workDir)
		st.proc, st.leaseRelease, st.workDir = nil, nil, ""
		st.owner = ""
		_ = rt.setObserved(st, ModRTBlocked, reason)
		st.lastError = reason
		return nil, protocol.NewError(protocol.KindBusy, reason)
	case ModRTFailed:
		release()
		os.RemoveAll(workDir)
		st.proc, st.leaseRelease, st.workDir = nil, nil, ""
		st.owner = ""
		_ = rt.setObserved(st, ModRTFailed, reason)
		st.lastError = reason
		return nil, protocol.NewError(protocol.KindVerifyFailed, reason)
	case ModRTRunning:
		_ = rt.setObserved(st, ModRTRunning, reason)
		st.readiness, st.readinessFinal = readiness, readiness == service.ReadinessReady
	default:
		_ = rt.setObserved(st, ModRTRunning, reason)
		st.readiness, st.readinessFinal = service.ReadinessDegraded, true
	}
	s.publishModuleRuntime("module.runtime", st, "start", opID)
	return rt.snapshot(st, entry, true), nil
}

// waitModuleReadiness — ожидание подтверждения готовности (дедлайн 10с):
// ready → running/ready; blocked → blocked; смерть процесса → failed;
// дедлайн при живом процессе → running/degraded (честно, не готово).
func (s *Server) waitModuleReadiness(st *moduleRunState, ad service.Adapter, proc *modulehost.Process) (state, readiness, reason string) {
	deadline := time.Now().Add(10 * time.Second)
	for {
		rd := ad.Readiness(context.Background())
		switch rd.State {
		case service.ReadinessReady:
			return ModRTRunning, service.ReadinessReady, rd.Reason
		case service.ReadinessBlocked:
			return ModRTBlocked, "", rd.Reason
		}
		select {
		case <-proc.Done():
			return ModRTFailed, "", "процесс завершился во время запуска"
		case <-time.After(250 * time.Millisecond):
		}
		if time.Now().After(deadline) {
			if rd.Final {
				return ModRTRunning, service.ReadinessDegraded, rd.Reason
			}
			return ModRTRunning, service.ReadinessDegraded, "готовность не подтверждена за отведённое время: " + rd.Reason
		}
	}
}

// moduleRuntimeStop — остановка (IPC modules.runtime.stop): штатное
// завершение → ограниченное ожидание → завершение собственного дерева;
// lease освобождается после Wait.
func (s *Server) moduleRuntimeStop(params map[string]any, opID, moduleID string) (map[string]any, *protocol.Error) {
	rt := s.moduleRT
	if rt.Adapter(moduleID) == nil {
		return nil, protocol.NewError(protocol.KindFeatureUnavailable, "сервисный адаптер не подключён: "+moduleID)
	}
	entry, err := s.moduleStore.Get(service.CanonicalID(moduleID))
	if err != nil {
		return nil, protocol.InvalidParams("модуль не установлен: " + moduleID)
	}
	st := rt.state(entry.Manifest.ID)
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if st.proc == nil {
		// Повтор остановки: прежний результат (идемпотентно).
		if st.observed != ModRTStopped && st.observed != ModRTFailed && st.observed != ModRTBlocked && st.observed != ModRTUnavailable {
			_ = rt.setObserved(st, ModRTStopped, "остановлен (повтор)")
		}
		return rt.snapshot(st, entry, entry.State == modulestore.StateInstalled), nil
	}
	if st.observed == ModRTStopping {
		return nil, protocol.NewError(protocol.KindBusy, "остановка уже выполняется")
	}
	gen := st.generation
	_ = rt.setObserved(st, ModRTStopping, "остановка")
	proc := st.proc
	if err := proc.GracefulStop(3 * time.Second); err != nil {
		_ = rt.setObserved(st, ModRTFailed, "остановка не удалась: "+err.Error())
		st.lastError = err.Error()
		return nil, protocol.NewError(protocol.KindVerifyFailed, "остановка модуля: "+err.Error())
	}
	<-proc.Done() // Wait до освобождения lease
	if st.generation != gen {
		return rt.snapshot(st, entry, true), nil // позднее поколение — не трогаем
	}
	if st.leaseRelease != nil {
		st.leaseRelease()
		st.leaseRelease = nil
	}
	if st.workDir != "" {
		os.RemoveAll(st.workDir)
		st.workDir = ""
	}
	st.proc, st.owner = nil, ""
	st.readiness = ""
	_ = rt.setObserved(st, ModRTStopped, "остановлен")
	s.publishModuleRuntime("module.runtime", st, "stop", opID)
	return rt.snapshot(st, entry, entry.State == modulestore.StateInstalled), nil
}

// publishModuleRuntime — событие перехода (шина событий): переход, module_id,
// поколение, идентификатор операции, безопасная причина.
func (s *Server) publishModuleRuntime(topic string, st *moduleRunState, action, opID string) {
	s.bus.Publish(topic, map[string]any{
		"module_id":    st.moduleID,
		"transition":   st.observed,
		"generation":   st.generation,
		"operation_id": opID,
		"action":       action,
		"reason":       st.reason,
	})
}

// reconcileModules — сверка после перезапуска демона (P1.6): журнал и
// фактический владелец; неизвестные процессы не усыновляются; политика
// автозапуска off по умолчанию (запуск только при явном on).
func (s *Server) reconcileModules() {
	rt := s.moduleRT
	rt.mu.Lock()
	ids := make([]string, 0, len(rt.adapters))
	for id := range rt.adapters {
		ids = append(ids, id)
	}
	rt.mu.Unlock()
	entries, err := s.moduleStore.List()
	if err != nil {
		return
	}
	for _, e := range entries {
		id := service.CanonicalID(e.Manifest.ID)
		if rt.Adapter(id) == nil || e.Manifest.Kind != "service" {
			continue
		}
		st := rt.state(id)
		rt.mu.Lock()
		// Сверка владельца: lease занят чужим живым экземпляром — не наше.
		release, lerr := s.moduleStore.Lease(id)
		if lerr == nil {
			release()
			rt.setReason(st, "сверка после перезапуска: владение свободно, процессов этого демона нет")
		} else {
			_ = rt.setObserved(st, ModRTUnavailable, "владение занято другим экземпляром демона")
		}
		rt.mu.Unlock()
		// Явная политика автозапуска (off по умолчанию): запуск только при on.
		if fields, _ := rt.settings.Get(id); fields != nil {
			if p, ok := fields["launch_policy"].(string); ok && p == "on" && e.State == modulestore.StateInstalled {
				if _, serr := s.moduleRuntimeStart(map[string]any{}, "reconcile-"+id, id); serr != nil {
					s.bus.Publish("module.runtime", map[string]any{
						"module_id": id, "transition": "autostart_failed",
						"reason": serr.Message,
					})
				}
			}
		}
	}
}
