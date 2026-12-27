// Package tgwsproxy — адаптер локального сервиса tg-ws-proxy (P0/P4):
// Flowseal/tg-ws-proxy (снимок 22e3bb1) как headless-пакет ядра. Модуль —
// локальный MTProto-сервис для Telegram: запуск возможен без подписки и
// активного VPN; готовность подтверждается локальной привязкой.
//
// Секрет (32 hex = 16 случайных байт, формат снимка 22e3bb1) создаётся один
// раз криптографическим генератором и хранится в защищённом хранилище
// (internal/storage/secrets.go); экземпляру передаётся приватным каналом
// stdin, в argv/окружении/файлах/журнале не появляется.
package tgwsproxy

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	mod "github.com/Blazeeers/bypass-manager/contracts/modules/v1"
	"github.com/Blazeeers/bypass-manager/internal/modulestore"
	"github.com/Blazeeers/bypass-manager/internal/service"
	"github.com/Blazeeers/bypass-manager/internal/storage"
)

// ID — канонический идентификатор сервиса. AliasID — health-ключ
// (internal/domain/policy/health.go); отображение — service.CanonicalID.
const (
	ID      = "tg-ws-proxy"
	AliasID = "tgwsproxy"
	// SecretID — непрозрачный ID секрета в защищённом хранилище.
	SecretID = "tgwsproxy.secret"
	// DefaultPort — порт по умолчанию снимка 22e3bb1 (proxy/config.py).
	DefaultPort = 1443
	// DefaultHost — локальный адрес по умолчанию (только loopback).
	DefaultHost = "127.0.0.1"
)

// Adapter — адаптер tg-ws-proxy для хоста.
type Adapter struct {
	store   *modulestore.Store
	secrets storage.SecretsStore
	// mu protects mutable configuration shared with module runtime restarts.
	mu sync.RWMutex
	// dialFn — шов тестов локальной проверки привязки (nil — net.Dial).
	dialFn func(network, addr string) (net.Conn, error)
	// workDir — приватный рабочий каталог экземпляра (сигнал готовности).
	workDir string
	// settings — типизированные настройки (host/port/launch_policy);
	// nil — значения по умолчанию снимка 22e3bb1.
	settings map[string]any
	// detectOverride — шов тестов: режим детекта вместо store-проверки.
	detectOverride string
}

type adapterSnapshot struct {
	dialFn         func(network, addr string) (net.Conn, error)
	workDir        string
	settings       map[string]any
	detectOverride string
}

func cloneSettings(s map[string]any) map[string]any {
	if s == nil {
		return nil
	}
	out := make(map[string]any, len(s))
	for k, v := range s {
		out[k] = v
	}
	return out
}

func (a *Adapter) snapshot() adapterSnapshot {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return adapterSnapshot{
		dialFn:         a.dialFn,
		workDir:        a.workDir,
		settings:       cloneSettings(a.settings),
		detectOverride: a.detectOverride,
	}
}

// SetSettings задаёт типизированные настройки (дефолты — DefaultSettings).
func (a *Adapter) SetSettings(s map[string]any) {
	a.mu.Lock()
	a.settings = cloneSettings(s)
	a.mu.Unlock()
}

// SetDetectOverride задаёт режим детекта для тестов (пусто — штатный детект).
func (a *Adapter) SetDetectOverride(mode string) {
	a.mu.Lock()
	a.detectOverride = mode
	a.mu.Unlock()
}

// New — адаптер для хоста; store и secrets могут быть nil (тогда
// managed-детект и выдача секрета недоступны).
func New(store *modulestore.Store, secrets storage.SecretsStore) *Adapter {
	return &Adapter{store: store, secrets: secrets}
}

// SetWorkDir задаёт приватный рабочий каталог экземпляра (шов тестов).
func (a *Adapter) SetWorkDir(dir string) {
	a.mu.Lock()
	a.workDir = dir
	a.mu.Unlock()
}

// SetDialSeam задаёт шов локальной проверки привязки (тесты).
func (a *Adapter) SetDialSeam(fn func(network, addr string) (net.Conn, error)) {
	a.mu.Lock()
	a.dialFn = fn
	a.mu.Unlock()
}

func (a *Adapter) dial(network, addr string) (net.Conn, error) {
	fn := a.snapshot().dialFn
	if fn != nil {
		return fn(network, addr)
	}
	return net.DialTimeout(network, addr, 2*time.Second)
}

// ID — канонический идентификатор.
func (a *Adapter) ID() string { return ID }

// Kind — тип модуля в манифесте.
func (a *Adapter) Kind() string { return mod.KindService }

// findEntry — запись реестра по каноническому ID или health-ключу tgwsproxy.
func (a *Adapter) findEntry() (modulestore.Entry, error) {
	if a.store == nil {
		return modulestore.Entry{}, modulestore.ErrNotFound
	}
	if e, err := a.store.Get(ID); err == nil {
		return e, nil
	}
	return a.store.Get(AliasID)
}

// Detect — обнаружение: managed (пакет ядра) либо absent. Внешней системной
// установки у tg-ws-proxy нет (локальный сервис, не системная служба).
func (a *Adapter) Detect(ctx context.Context) service.Detection {
	return a.detectWithOverride(ctx, a.snapshot().detectOverride)
}

func (a *Adapter) detectWithOverride(ctx context.Context, detectOverride string) service.Detection {
	if detectOverride != "" {
		return service.Detection{Mode: detectOverride, Owner: "bypass-manager", Reason: "тестовый режим"}
	}
	e, err := a.findEntry()
	if err != nil {
		return service.Detection{Mode: service.ModeAbsent, Reason: "пакет tg-ws-proxy не установлен"}
	}
	return service.Detection{
		Mode:    service.ModeManaged,
		Owner:   "bypass-manager",
		Version: e.Manifest.Version,
		Reason:  "пакет установлен ядром",
	}
}

// Profiles — у tg-ws-proxy нет движковых профилей (локальный сервис):
// пустой каталог — честный ответ.
func (a *Adapter) Profiles() []service.Profile { return nil }

// ValidateProfile — профиль не поддерживается (явный отказ, не тихий успех).
func (a *Adapter) ValidateProfile(ctx context.Context, id string) error {
	return fmt.Errorf("tg-ws-proxy не поддерживает профили: запрошен %q", id)
}

// DefaultSettings — типизированные настройки по умолчанию (снимок 22e3bb1:
// host 127.0.0.1, port 1443; политика запуска off по умолчанию).
func DefaultSettings() map[string]any {
	return map[string]any{
		"host":          DefaultHost,
		"port":          DefaultPort,
		"launch_policy": "off",
	}
}

// ValidateSettings — проверка типизированных полей до эффектов:
// host — только loopback (внешние адреса и wildcard исключены),
// port — 1–65535, launch_policy — off/on. Секретные значения не принимаются.
func ValidateSettings(fields map[string]any) error {
	for k := range fields {
		switch k {
		case "host", "port", "launch_policy":
		default:
			return fmt.Errorf("недопустимое поле настроек: %s", k)
		}
	}
	if host, ok := fields["host"]; ok {
		s, ok := host.(string)
		if !ok {
			return errors.New("host: требуется строка")
		}
		if !isLoopback(s) {
			return fmt.Errorf("host %q: разрешены только локальные адреса (127.0.0.1/localhost)", s)
		}
	}
	if port, ok := fields["port"]; ok {
		n, err := toPort(port)
		if err != nil {
			return err
		}
		if n < 1 || n > 65535 {
			return errors.New("port: диапазон 1–65535")
		}
	}
	if pol, ok := fields["launch_policy"]; ok {
		s, ok := pol.(string)
		if !ok || (s != "off" && s != "on") {
			return errors.New("launch_policy: требуется off или on")
		}
	}
	return nil
}

func isLoopback(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func toPort(v any) (int, error) {
	switch n := v.(type) {
	case int:
		return n, nil
	case int64:
		return int(n), nil
	case float64:
		return int(n), nil
	case json.Number:
		// Декодер IPC отдаёт числа как json.Number (UseNumber).
		parsed, err := strconv.Atoi(string(n))
		if err != nil {
			return 0, fmt.Errorf("port: %w", err)
		}
		return parsed, nil
	case string:
		parsed, err := strconv.Atoi(n)
		if err != nil {
			return 0, fmt.Errorf("port: %w", err)
		}
		return parsed, nil
	}
	return 0, errors.New("port: требуется целое число")
}

// PortConflict — занят ли порт фактическим слушателем (локальная проверка
// привязки до запуска; чужой слушатель — отказ, не второй запуск).
func (a *Adapter) PortConflict(host string, port int) bool {
	conn, err := a.dial("tcp", net.JoinHostPort(host, strconv.Itoa(port)))
	if err == nil {
		_ = conn.Close()
		return true
	}
	return false
}

// PrepareLaunch — подготовка managed-запуска: точка входа пакета, приватный
// рабочий каталог, секрет через stdin (не argv/окружение/файл).
func (a *Adapter) PrepareLaunch(ctx context.Context, req service.LaunchRequest) (*service.LaunchPlan, error) {
	if req.Mode == service.ModeExternal {
		return nil, errors.New("tg-ws-proxy не имеет внешнего системного режима")
	}
	if a.store == nil {
		return nil, errors.New("реестр модулей недоступен")
	}
	entry, err := a.store.Runnable(ID)
	if err != nil {
		var aerr error
		if entry, aerr = a.store.Runnable(AliasID); aerr != nil {
			return nil, fmt.Errorf("проверенный слот: %w", err)
		}
	}
	snap := a.snapshot()
	if snap.workDir == "" {
		return nil, errors.New("приватный рабочий каталог не задан")
	}
	if err := ValidateSettings(snap.settings); err != nil {
		return nil, err
	}
	host, port, err := hostPortFromSettings(snap.settings)
	if err != nil {
		return nil, err
	}
	if a.PortConflict(host, port) {
		return nil, errors.New("локальный порт уже занят")
	}
	return &service.LaunchPlan{
		Args:       []string{"--host", host, "--port", strconv.Itoa(port)},
		Binary:     entry,
		Dir:        snap.workDir,
		SecretPipe: "stdin",
	}, nil
}

// EnsureSecret — получить секрет (создать один раз при первом запуске).
// Формат снимка 22e3bb1: 16 случайных байт → 32 hex-символа. Значение
// хранилища не логируется и не возвращается в обычных ответах.
func (a *Adapter) EnsureSecret(ctx context.Context) (string, error) {
	if a.secrets == nil {
		return "", errors.New("защищённое хранилище недоступно")
	}
	if existing, err := a.secrets.Get(SecretID); err == nil {
		if len(existing) != 32 || !isHex(existing) {
			return "", errors.New("хранение секрета повреждено: формат 32 hex")
		}
		return existing, nil
	} else if !errors.Is(err, storage.ErrSecretsNotFound) {
		return "", err
	}
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", fmt.Errorf("генерация секрета: %w", err)
	}
	secret := hex.EncodeToString(raw[:])
	if err := a.secrets.Set(SecretID, secret); err != nil {
		return "", fmt.Errorf("сохранение секрета: %w", err)
	}
	return secret, nil
}

// Readiness — локальная готовность: сигнал экземпляра (ready-файл) плюс
// локальная проверка привязки. Недоступность Telegram не влияет на готовность
// локального сервиса (связь с DC — отдельное состояние, не маршрут трафика).
func (a *Adapter) Readiness(ctx context.Context) service.Readiness {
	snap := a.snapshot()
	d := a.detectWithOverride(ctx, snap.detectOverride)
	if d.Mode != service.ModeManaged {
		return service.Readiness{
			State:  service.ReadinessUnavailable,
			Reason: d.Reason,
			Action: "установите пакет tg-ws-proxy через updater",
		}
	}
	host, port, err := hostPortFromSettings(snap.settings)
	if err != nil {
		return service.Readiness{State: service.ReadinessBlocked, Reason: err.Error()}
	}
	if snap.workDir != "" {
		if _, err := os.Lstat(filepath.Join(snap.workDir, "ready")); err != nil {
			return service.Readiness{
				State:  service.ReadinessDegraded,
				Reason: "экземпляр не подтвердил готовность (нет сигнала)",
			}
		}
	}
	if a.PortConflict(host, port) {
		return service.Readiness{
			State:  service.ReadinessReady,
			Final:  true,
			Reason: "локальный порт слушается",
		}
	}
	return service.Readiness{
		State:  service.ReadinessDegraded,
		Reason: "сигнал есть, но порт не отвечает локально",
	}
}

// CachedReadinessEndpoint snapshots readiness and endpoint configuration
// without opening a network socket. It is intended for policy capability
// evaluation, not as a substitute for the live PortConflict readiness probe.
func (a *Adapter) CachedReadinessEndpoint(ctx context.Context) (service.Readiness, string, int, error) {
	snap := a.snapshot()
	d := a.detectWithOverride(ctx, snap.detectOverride)
	host, port, err := hostPortFromSettings(snap.settings)
	if d.Mode != service.ModeManaged {
		return service.Readiness{State: service.ReadinessUnavailable, Reason: d.Reason}, host, port, nil
	}
	if err != nil {
		return service.Readiness{State: service.ReadinessBlocked, Reason: err.Error()}, host, port, err
	}
	if snap.workDir != "" {
		if _, err := os.Lstat(filepath.Join(snap.workDir, "ready")); err != nil {
			return service.Readiness{State: service.ReadinessDegraded, Reason: "экземпляр не подтвердил готовность (нет сигнала)"}, host, port, nil
		}
	}
	return service.Readiness{State: service.ReadinessReady, Final: true, Reason: "готовность подтверждена"}, host, port, nil
}

// CachedReadiness checks managed readiness and endpoint configuration without
// opening a network socket. It is intended for policy capability evaluation,
// not as a substitute for the live PortConflict readiness probe.
func (a *Adapter) CachedReadiness(ctx context.Context) service.Readiness {
	r, _, _, _ := a.CachedReadinessEndpoint(ctx)
	return r
}

// settingsHostPort — host/port из настроек (дефолты снимка 22e3bb1).
func (a *Adapter) settingsHostPort() (string, int, error) {
	return hostPortFromSettings(a.snapshot().settings)
}

func hostPortFromSettings(settings map[string]any) (string, int, error) {
	host, port := DefaultHost, DefaultPort
	if settings != nil {
		if h, ok := settings["host"].(string); ok && h != "" {
			host = h
		}
		if p, ok := settings["port"]; ok {
			if n, err := toPort(p); err == nil {
				port = n
			}
		}
	}
	return host, port, nil
}

// Diagnostics — диагностика без секретов: адрес, порт, наличие секрета.
func (a *Adapter) Diagnostics(ctx context.Context) map[string]any {
	snap := a.snapshot()
	d := a.detectWithOverride(ctx, snap.detectOverride)
	host, port, _ := hostPortFromSettings(snap.settings)
	out := map[string]any{
		"id":     ID,
		"mode":   d.Mode,
		"owner":  d.Owner,
		"host":   host,
		"port":   port,
		"reason": d.Reason,
	}
	if a.secrets != nil {
		if _, err := a.secrets.Get(SecretID); err == nil {
			out["secret_present"] = true
		} else {
			out["secret_present"] = false
		}
	}
	return out
}

// ConnectionParams — параметры подключения для владельца по явному запросу
// (защищённая операция P4.5): tg:// ссылка. Вызывается только из обработчика
// с проверкой прав; результат не попадает в журнал, события и кеш.
func (a *Adapter) ConnectionParams(ctx context.Context) (map[string]any, error) {
	if a.Detect(ctx).Mode != service.ModeManaged {
		return nil, errors.New("модуль не установлен: выдача параметров невозможна")
	}
	secret, err := a.EnsureSecret(ctx)
	if err != nil {
		return nil, err
	}
	host, port, _ := a.settingsHostPort()
	link := fmt.Sprintf("tg://proxy?server=%s&port=%d&secret=%s", host, port, secret)
	return map[string]any{
		"host":   host,
		"port":   port,
		"link":   link,
		"secret": secret,
	}, nil
}

func isHex(s string) bool {
	_, err := hex.DecodeString(s)
	return err == nil && len(s) == 32
}

func (a *Adapter) HostPort() (string, int, error) { return a.settingsHostPort() }
