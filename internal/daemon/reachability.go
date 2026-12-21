package daemon

import (
	"crypto/rand"
	"encoding/json"
	"fmt"

	domainreach "github.com/Blazeeers/bypass-manager/internal/domain/reachability"
	"github.com/Blazeeers/bypass-manager/internal/domain/routing"
	"github.com/Blazeeers/bypass-manager/internal/kernel/operations"
	kreach "github.com/Blazeeers/bypass-manager/internal/kernel/reachability"
	"github.com/Blazeeers/bypass-manager/internal/protocol"
	"github.com/Blazeeers/bypass-manager/internal/storage"
)

// initReachabilityCache создаёт персистентный кеш reachability.v1.json.
// HMAC-ключ — process-local (crypto/rand): ключ не проходит через общее
// хранилище секретов, чтобы не замораживать счётчик секретов профиля (см.
// миграцию секретов). Кеш пишется с HMAC этим ключом; поиск по ключу работает
// в пределах процесса. Кросс-рестарт поиск по ключу требует persist-ключа —
// зафиксированное ограничение (RAM-кеш координатора основной при старте).
func (s *Server) initReachabilityCache(dataDir string) {
	hmacKey := make([]byte, 32)
	if _, err := rand.Read(hmacKey); err != nil {
		hmacKey = nil // ключ недоступен — кеш без HMAC (только запись состояний)
	}
	s.reachCache = storage.NewReachabilityCache(dataDir, hmacKey)
	s.reachCoord.SetStore(&reachStoreAdapter{cache: s.reachCache}, true)
}

// reachStoreAdapter — мост координатора (SnapshotStore) и персистентного кеша.
// Save пишет записи с HMAC канонических ключей (открытые адреса не
// сериализуются). Load возвращает пустой набор: HMAC односторонний, массовое
// восстановление ключей невозможно — кеш служит индексом поиска по известному
// ключу (см. reachCachedRecord в explain).
type reachStoreAdapter struct {
	cache *storage.ReachabilityCache
}

func (a *reachStoreAdapter) Save(records map[domainreach.EndpointKey]kreach.PersistedRecord) error {
	entries := make([]storage.ReachabilityCacheEntry, 0, len(records))
	for key, rec := range records {
		entries = append(entries, storage.ReachabilityCacheEntry{
			KeyHMAC:    a.cache.KeyHMAC(key.String()),
			State:      rec.State.String(),
			Preferred:  string(rec.Preferred),
			LastGoodMS: rec.LastGood.UnixMilli(),
			TTLMs:      rec.TTL.Milliseconds(),
		})
	}
	return a.cache.Save(&storage.ReachabilityCacheData{
		Version: storage.ReachabilityCacheVersion, Entries: entries,
	})
}

func (a *reachStoreAdapter) Load() (map[domainreach.EndpointKey]kreach.PersistedRecord, error) {
	return map[domainreach.EndpointKey]kreach.PersistedRecord{}, nil
}

// reachCachedRecord — поиск записи кеша по известному ключу (HMAC). Возвращает
// состояние и метку, или false если записи нет/секрет недоступен.
func (s *Server) reachCachedRecord(key domainreach.EndpointKey) (string, int64, bool) {
	if s.reachCache == nil {
		return "", 0, false
	}
	hmac := s.reachCache.KeyHMAC(key.String())
	if hmac == "" {
		return "", 0, false
	}
	data, err := s.reachCache.Load()
	if err != nil {
		return "", 0, false
	}
	for _, e := range data.Entries {
		if e.KeyHMAC == hmac {
			return e.State, e.LastGoodMS, true
		}
	}
	return "", 0, false
}

// handleReachabilityStatus — сводка адаптивной маршрутизации (reachability.status).
// Чистое чтение: mode, effective_mode, generation, cache_size, active_tcp,
// active_udp, queue_depth, dropped, probe_counts, last_flush, capabilities.
func (s *Server) handleReachabilityStatus(params map[string]any) (map[string]any, *protocol.Error) {
	st, err := s.store.Load()
	if err != nil {
		return nil, protocol.InternalError("чтение состояния")
	}
	settings := routing.SettingsFrom(st.Data)
	rc := settings.Reachability
	effective := "off"
	reasons := []string{}
	var tcp, udp int64
	if a := s.liveReach.Load(); a != nil {
		effective = a.Mode
		tcp, udp = a.Counts()
	} else if rc.Mode != "off" {
		reasons = append(reasons, "no_active_relay")
	}
	out := map[string]any{
		"mode":             rc.Mode,
		"effective_mode":   effective,
		"generation":       connGeneration(st),
		"cache_size":       0,
		"active_tcp":       tcp,
		"active_udp":       udp,
		"queue_depth":      0,
		"dropped":          0,
		"probe_counts":     map[string]any{"run": 0},
		"last_flush":       nil,
		"degraded_reasons": reasons,
		"capabilities": map[string]any{
			"tcp":     effective != "off",
			"udp":     effective != "off",
			"process": effective != "off",
			"pin":     effective != "off",
		},
	}
	if s.reachCoord != nil {
		status := s.reachCoord.Status(rc.Mode, int64(connGeneration(st)), 0, 0)
		out["cache_size"] = status.CacheSize
		out["queue_depth"] = status.QueueDepth
		out["dropped"] = status.Dropped
		out["probe_counts"] = map[string]any{"run": status.ProbesRun}
	}
	return out, nil
}

// effectiveReachabilityMode — фактический режим с учётом совместимости:
// отсутствующий/некорректный объект на старой установке — off.
func effectiveReachabilityMode(mode string) string {
	switch mode {
	case "off", "profiles", "all_captured":
		return mode
	}
	return "off"
}

// handleReachabilityExplain — объяснение решения для назначения
// (reachability.explain). Чистое чтение без DNS, записи и сетевого
// соединения. Возвращает статического победителя, предпочтение для нового
// потока, причину, возраст и TTL.
func (s *Server) handleReachabilityExplain(params map[string]any) (map[string]any, *protocol.Error) {
	host, _ := params["host"].(string)
	transport, _ := params["transport"].(string)
	portNumber, ok := params["port"].(json.Number)
	if !ok {
		return nil, protocol.InvalidParams("нужны host, port и transport")
	}
	portVal, perr := portNumber.Int64()
	if perr != nil {
		return nil, protocol.InvalidParams("port: требуется целое")
	}
	if transport != "tcp" && transport != "udp" {
		return nil, protocol.InvalidParams("transport: требуется tcp или udp")
	}
	key, kerr := domainreach.NewEndpointKey(s.reachNetworkID(), s.reachPolicyID(), "default",
		domainreach.Transport(transport), host, int(portVal))
	if kerr != nil {
		return map[string]any{"route": "", "reason": "unknown", "confidence": "none"}, nil
	}
	out := map[string]any{
		"host":        key.Host,
		"port":        key.Port,
		"transport":   string(key.Transport),
		"family":      string(key.Family),
		"scope":       "default",
		"route":       "",
		"reason":      "unknown",
		"confidence":  "none",
		"age_ms":      0,
		"ttl_ms":      0,
		"active_pins": 0,
	}
	if a := s.liveReach.Load(); a != nil {
		key.NetworkID = a.network.Load().(string)
		key.PolicyID = a.policyID
		st, err := s.store.Load()
		if err == nil {
			settings := routing.SettingsFrom(st.Data)
			policy := reachPolicyFromSettings(settings)
			avail := domainreach.Availability{DirectOK: true, ProxyOK: true}
			d := s.reachCoord.Decide(key, policy, avail)
			state, preferred, lastConfirmed := s.reachCoord.Snapshot(key)
			out["route"] = string(d.Route)
			out["reason"] = d.Reason
			out["confidence"] = confidenceFor(state)
			out["preferred"] = string(preferred)
			out["last_confirmed"] = string(lastConfirmed)
			out["state"] = state.String()
		}
	}
	// Кеш по известному ключу (HMAC): состояние и метка из персистентного
	// индекса, если запись есть.
	if cachedState, lastGoodMS, ok := s.reachCachedRecord(key); ok {
		out["cached_state"] = cachedState
		out["cached_last_good_ms"] = lastGoodMS
	}
	return out, nil
}

func confidenceFor(state domainreach.State) string {
	switch state {
	case domainreach.StateDirectOK, domainreach.StateProxyOK:
		return "confirmed"
	case domainreach.StateSuspect, domainreach.StateRecovering:
		return "partial"
	}
	return "none"
}

// reachPolicyFromSettings — политика из настроек (разрешения путей).
func reachPolicyFromSettings(settings routing.Settings) domainreach.Policy {
	p := domainreach.Policy{
		DirectAllowed: true,
		ProxyAllowed:  true,
		PreferDirect:  settings.Reachability.PreferDirect,
	}
	if settings.Mode == "all" || settings.TunEnabled {
		// Полный туннель: direct через auto запрещён (иначе петля).
		p.DirectAllowed = false
	}
	return p
}

// reachNetworkID — идентификатор текущей сети (заглушка до подключения
// netinfo-наблюдателя; стабильные признаки физического маршрута).
func (s *Server) reachNetworkID() string {
	if s.networkDetectorPort() != nil {
		if id := s.currentNetworkKey(); id != "" {
			return id
		}
	}
	return "session"
}

// reachPolicyID — канонический digest влияющих на разрешения параметров
// (без секретов, ревизии UI и текущих результатов).
func (s *Server) reachPolicyID() string {
	st, err := s.store.Load()
	if err != nil {
		return "policy"
	}
	settings := routing.SettingsFrom(st.Data)
	return fmt.Sprintf("mode=%s,tun=%v,direct=%v", settings.Mode, settings.TunEnabled, settings.Reachability.PreferDirect)
}

// handleReachabilityReset — очистка кеша (reachability.reset): мутация с
// operation_id; идемпотентна; не разрывает закреплённые потоки.
func (s *Server) handleReachabilityReset(params map[string]any) (map[string]any, *protocol.Error) {
	id, _ := params["operation_id"].(string)
	if id == "" {
		return nil, protocol.InvalidParams("нужен operation_id")
	}
	scope, _ := params["scope"].(string)
	if scope == "" {
		scope = "network"
	}
	s.operationMu.Lock()
	defer s.operationMu.Unlock()
	digest := operations.Fingerprint(params)
	if result, perr := s.checkPriorOperation(id, "reachability.reset", digest); perr != nil {
		return nil, perr
	} else if result != nil {
		return result, nil
	}
	removed := 0
	if s.reachCoord != nil {
		switch scope {
		case "all":
			removed = s.reachCoord.Reset(true)
		case "network":
			removed = s.reachCoord.ResetScope(s.reachNetworkID(), nil)
		default:
			return nil, protocol.InvalidParams("scope: network or all")
		}
	}
	entry := map[string]any{"operation_id": id, "method": "reachability.reset", "digest": digest, "status": "completed",
		"result": map[string]any{"operation_id": id, "scope": scope, "removed": removed}}
	if err := s.journal.Append(entry); err != nil {
		return nil, protocol.NewError(protocol.KindOutcomeUnknown, "итог сброса требует сверки")
	}
	return map[string]any{"operation_id": id, "scope": scope, "removed": removed}, nil
}
