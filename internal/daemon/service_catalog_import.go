package daemon

import (
	"bytes"
	"crypto/ed25519"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/Blazeeers/bypass-manager/internal/domain/config"
	"github.com/Blazeeers/bypass-manager/internal/domain/routing"
	"github.com/Blazeeers/bypass-manager/internal/domain/servicecatalog"
	"github.com/Blazeeers/bypass-manager/internal/kernel/operations"
	"github.com/Blazeeers/bypass-manager/internal/protocol"
	"github.com/Blazeeers/bypass-manager/internal/storage"
)

const (
	methodServiceCatalogImport = "service_catalog.import"
	// ServiceCatalogKeysFile — имя файла доверенных ключей в data-dir.
	// Ключи не зашиты в бинарник: файл задаёт владелец профиля.
	ServiceCatalogKeysFile = "service_catalog_keys.json"
	keyServiceCatalogMeta  = "service_catalog_meta"
	keyServiceCatalogBack  = "service_catalog_backup"
)

var errNoCatalogKeys = errors.New("нет доверенного ключа")

type catalogKeysDoc struct {
	Keys []catalogKeyEntry `json:"keys"`
}

type catalogKeyEntry struct {
	KeyID     string `json:"key_id"`
	PublicKey string `json:"public_key"`
}

// catalogMetaMap — метаданные применённого пакета из state.Data.
func catalogMetaMap(data map[string]any) map[string]any {
	m, _ := data[keyServiceCatalogMeta].(map[string]any)
	return m
}

func metaInt(meta map[string]any, key string) int {
	if meta == nil {
		return 0
	}
	switch n := meta[key].(type) {
	case float64:
		return int(n)
	case int:
		return n
	case int64:
		return int(n)
	case json.Number:
		v, err := n.Int64()
		if err == nil {
			return int(v)
		}
	}
	return 0
}

func metaString(meta map[string]any, key string) string {
	if meta == nil {
		return ""
	}
	v, _ := meta[key].(string)
	return v
}

// catalogMetaVersion — catalog_version применённого пакета (0 — пакет не применялся).
func serviceCatalogMetaVersion(data map[string]any) int {
	return metaInt(catalogMetaMap(data), "catalog_version")
}

// catalogSource — происхождение эффективного каталога: builtin|user|package.
func serviceCatalogSource(data map[string]any) string {
	_, hasLayer := data["service_catalog"]
	if !hasLayer || data["service_catalog"] == nil {
		return "builtin"
	}
	if meta := catalogMetaMap(data); metaString(meta, "source") == "package" {
		return "package"
	}
	return "user"
}

// applyCatalogMeta дополняет карту эффективного каталога для settings.get
// метаданными версии/источника/издателя.
func applyCatalogMeta(m map[string]any, data map[string]any) {
	meta := catalogMetaMap(data)
	m["source"] = serviceCatalogSource(data)
	m["catalog_version"] = float64(serviceCatalogMetaVersion(data))
	if p := metaString(meta, "publisher"); p != "" {
		m["publisher"] = p
	}
	if r := metaString(meta, "revision"); r != "" && serviceCatalogSource(data) == "package" {
		m["package_revision"] = r
	}
	if k := metaString(meta, "key_id"); k != "" && serviceCatalogSource(data) == "package" {
		m["key_id"] = k
	}
}

// loadTrustedCatalogKeys читает data-dir/service_catalog_keys.json.
// Отсутствие файла или пустой список — errNoCatalogKeys (импорт отклоняется).
func loadTrustedCatalogKeys(dataDir string) (map[string]ed25519.PublicKey, error) {
	path := filepath.Join(dataDir, ServiceCatalogKeysFile)
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, fmt.Errorf("%w: файл %s не найден", errNoCatalogKeys, ServiceCatalogKeysFile)
		}
		return nil, fmt.Errorf("чтение %s: %v", ServiceCatalogKeysFile, err)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var doc catalogKeysDoc
	if err := dec.Decode(&doc); err != nil {
		return nil, fmt.Errorf("разбор %s: %v", ServiceCatalogKeysFile, err)
	}
	if err := dec.Decode(new(json.RawMessage)); err != io.EOF {
		return nil, fmt.Errorf("разбор %s: лишние данные", ServiceCatalogKeysFile)
	}
	if len(doc.Keys) == 0 {
		return nil, fmt.Errorf("%w: список ключей в %s пуст", errNoCatalogKeys, ServiceCatalogKeysFile)
	}
	keys := make(map[string]ed25519.PublicKey, len(doc.Keys))
	for _, k := range doc.Keys {
		if !validCatalogKeyID(k.KeyID) {
			return nil, fmt.Errorf("разбор %s: некорректный key_id %q", ServiceCatalogKeysFile, k.KeyID)
		}
		if _, dup := keys[k.KeyID]; dup {
			return nil, fmt.Errorf("разбор %s: дубликат key_id %q", ServiceCatalogKeysFile, k.KeyID)
		}
		pub, err := hex.DecodeString(strings.TrimSpace(k.PublicKey))
		if err != nil || len(pub) != ed25519.PublicKeySize {
			return nil, fmt.Errorf("разбор %s: public_key %q должен быть 64 hex-символа ed25519", ServiceCatalogKeysFile, k.KeyID)
		}
		keys[k.KeyID] = ed25519.PublicKey(pub)
	}
	return keys, nil
}

func validCatalogKeyID(s string) bool {
	if s == "" || len(s) > 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '.' || c == '-' {
			continue
		}
		return false
	}
	return true
}

// checkCatalogCompiles проверяет, что каталог компилируется обоими
// генераторами ДО сохранения:
//   - Xray: config.BuildConfig (та же сборка, что вызывает движок) с
//     ServiceRoutes групп;
//   - sing-box: config.CompileSingServiceRules (та же чистая функция, что
//     вызывает singConfig в cmd/bypass-manager) + структурная проверка,
//     что каждый matcher группы попал в правило (domain/domain_suffix/
//     ip_cidr/port/port_range/network/process_name).
//
// Полная сборка singConfig (node.Compile, outbound узла) здесь не
// выполняется: она не нужна для проверки matchers и зависит от узла.
func checkCatalogCompiles(cat servicecatalog.Catalog) error {
	var routes []config.ServiceRoute
	for _, g := range cat.Groups {
		if g.Legacy == servicecatalog.LegacyMessenger {
			continue
		}
		route := "direct"
		if len(g.OrderedPaths) > 0 {
			switch g.OrderedPaths[0] {
			case "vpn", "proxy", "xray":
				route = "proxy"
			}
		}
		sr := serviceRouteFor(cat, g, route)
		if serviceRouteHasNewMatchers(sr) {
			if err := checkServiceRouteRules(g.ID, sr); err != nil {
				return err
			}
		}
		if g.Class == "stream" || g.Class == "messenger" {
			routes = append(routes, sr)
		}
	}
	in := config.Input{
		Port:        10810,
		RoutingMode: "blocked",
		Server: config.Server{
			Name: "catalog-check", Host: "example.invalid", Port: 443,
			Outbound: map[string]any{"protocol": "vless", "settings": map[string]any{"vnext": []any{}}},
		},
		ServiceRoutes: routes,
	}
	if _, err := config.BuildConfig(in); err != nil {
		return fmt.Errorf("Xray BuildConfig: %v", err)
	}
	return nil
}

func serviceRouteHasNewMatchers(sr config.ServiceRoute) bool {
	return len(sr.ExactDomains) > 0 || len(sr.Suffixes) > 0 || len(sr.IPs) > 0 || len(sr.CIDRs) > 0 ||
		len(sr.Protocols) > 0 || len(sr.Ports) > 0 || len(sr.PortRanges) > 0 ||
		len(sr.Processes) > 0 || len(sr.GamePorts) > 0
}

// checkServiceRouteRules проверяет, что правила Xray и sing-box непустые
// и покрывают все объявленные matchers.
func checkServiceRouteRules(id string, sr config.ServiceRoute) error {
	xray := config.XrayServiceRules(sr, "proxy")
	sing := config.CompileSingServiceRules(sr, "proxy")
	if len(xray) == 0 || len(sing) == 0 {
		return fmt.Errorf("каталог: группа %q: matchers не компилируются в правила (xray=%d, sing-box=%d)", id, len(xray), len(sing))
	}
	need := func(name string, rules []map[string]any, key string) error {
		if !rulesHaveKey(rules, key) {
			return fmt.Errorf("каталог: группа %q: matcher %s не попал в правило %s", id, name, key)
		}
		return nil
	}
	if len(sr.ExactDomains) > 0 {
		if err := need("domains", xray, "domain"); err != nil {
			return err
		}
		if err := need("domains", sing, "domain"); err != nil {
			return err
		}
	}
	if len(sr.Suffixes) > 0 {
		if err := need("suffixes", xray, "domain"); err != nil {
			return err
		}
		if err := need("suffixes", sing, "domain_suffix"); err != nil {
			return err
		}
	}
	if len(sr.IPs) > 0 || len(sr.CIDRs) > 0 {
		if err := need("ips/cidrs", xray, "ip"); err != nil {
			return err
		}
		if err := need("ips/cidrs", sing, "ip_cidr"); err != nil {
			return err
		}
	}
	if len(sr.Ports) > 0 || len(sr.GamePorts) > 0 {
		if err := need("ports/game_ports", xray, "port"); err != nil {
			return err
		}
		if err := need("ports/game_ports", sing, "port"); err != nil {
			return err
		}
	}
	if len(sr.PortRanges) > 0 {
		if err := need("port_ranges", xray, "port"); err != nil {
			return err
		}
		if err := need("port_ranges", sing, "port_range"); err != nil {
			return err
		}
	}
	needsNetwork := len(sr.GamePorts) > 0
	for _, p := range sr.Protocols {
		if !strings.EqualFold(strings.TrimSpace(p), "any") {
			needsNetwork = true
		}
	}
	if needsNetwork {
		if err := need("protocols/game_ports", xray, "network"); err != nil {
			return err
		}
		if err := need("protocols/game_ports", sing, "network"); err != nil {
			return err
		}
	} else if len(sr.Protocols) > 0 {
		// Только "any": сетевого ограничения нет, но если других matchers
		// нет вовсе — правила пустые и отвергаются выше.
		_ = xray
	}
	if len(sr.Processes) > 0 {
		if err := need("processes", xray, "processName"); err != nil {
			return err
		}
		if err := need("processes", sing, "process_name"); err != nil {
			return err
		}
	}
	if err := validateRuleShapes(xray, map[string]string{
		"domain": "strings", "ip": "strings", "processName": "strings", "port": "string", "network": "string",
	}); err != nil {
		return fmt.Errorf("каталог: группа %q: Xray: %v", id, err)
	}
	if err := validateRuleShapes(sing, map[string]string{
		"domain": "strings", "domain_suffix": "strings", "ip_cidr": "strings", "port_range": "strings",
		"network": "strings", "process_name": "strings", "port": "ints",
	}); err != nil {
		return fmt.Errorf("каталог: группа %q: sing-box: %v", id, err)
	}
	return nil
}

func rulesHaveKey(rules []map[string]any, key string) bool {
	for _, r := range rules {
		v, ok := r[key]
		if !ok {
			continue
		}
		switch t := v.(type) {
		case string:
			if t != "" {
				return true
			}
		case []string:
			if len(t) > 0 {
				return true
			}
		case []int:
			if len(t) > 0 {
				return true
			}
		}
	}
	return false
}

func validateRuleShapes(rules []map[string]any, shapes map[string]string) error {
	for _, rule := range rules {
		for key, want := range shapes {
			v, ok := rule[key]
			if !ok {
				continue
			}
			switch want {
			case "string":
				s, ok := v.(string)
				if !ok || strings.TrimSpace(s) == "" {
					return fmt.Errorf("%s: ожидается непустая строка", key)
				}
			case "strings":
				list, ok := v.([]string)
				if !ok || len(list) == 0 {
					return fmt.Errorf("%s: ожидается непустой список строк", key)
				}
				for _, item := range list {
					if strings.TrimSpace(item) == "" {
						return fmt.Errorf("%s: пустой элемент", key)
					}
				}
			case "ints":
				list, ok := v.([]int)
				if !ok || len(list) == 0 {
					return fmt.Errorf("%s: ожидается непустой список портов", key)
				}
				for _, item := range list {
					if item < 1 || item > 65535 {
						return fmt.Errorf("%s: порт %d вне диапазона", key, item)
					}
				}
			}
		}
	}
	return nil
}

// handleServiceCatalogImport — доверенный импорт пакета каталога и
// откат к предыдущему снимку. Идемпотентность — по журналу операций
// (operation_id + method + digest), как settings.patch/routing.respond.
func (s *Server) handleServiceCatalogImport(params map[string]any) (map[string]any, *protocol.Error) {
	id, _ := params["operation_id"].(string)
	if id == "" {
		return nil, protocol.InvalidParams("нужен operation_id")
	}
	action := "import"
	if raw, ok := params["action"]; ok {
		a, ok := raw.(string)
		if !ok || (a != "import" && a != "rollback") {
			return nil, protocol.InvalidParams("action: допустимо import|rollback")
		}
		action = a
	}
	s.operationMu.Lock()
	defer s.operationMu.Unlock()
	digest := operations.Fingerprint(params)
	if result, perr := s.checkPriorOperation(id, methodServiceCatalogImport, digest); perr != nil {
		return nil, perr
	} else if result != nil {
		return result, nil
	}
	st, err := s.store.Load()
	if err != nil {
		return nil, protocol.InternalError("чтение настроек")
	}
	if raw, ok := params["expected_config_rev"]; ok && raw != nil {
		expected, convErr := actionRevParam(params)
		if !convErr {
			return nil, protocol.InvalidParams("expected_config_rev: требуется целое")
		}
		if int64(st.Revision) != expected {
			return nil, protocol.NewError(protocol.KindStaleRevision,
				fmt.Sprintf("ревизия настроек: ожидается %d, фактическая %d", expected, st.Revision))
		}
	}
	if activeUpdateTransaction(st) != nil {
		return nil, protocol.NewError(protocol.KindUpdateInProgress, "подготовлено обновление")
	}
	if action == "rollback" {
		return s.applyCatalogRollback(id, digest, st)
	}
	rawPkg, ok := params["package"].(map[string]any)
	if !ok || len(rawPkg) == 0 {
		return nil, protocol.InvalidParams("нужен package (объект пакета)")
	}
	if _, has := params["package_file"]; has {
		return nil, protocol.InvalidParams("package_file не поддерживается: пакет передаётся объектом")
	}
	keys, err := loadTrustedCatalogKeys(s.dataDir)
	if err != nil {
		code := servicecatalog.CodeBadFormat
		if errors.Is(err, errNoCatalogKeys) {
			code = servicecatalog.CodeNoTrustedKey
		}
		return nil, catalogVerifyError(string(code), err.Error())
	}
	pkgBytes, err := json.Marshal(rawPkg)
	if err != nil {
		return nil, protocol.InvalidParams("package не сериализуется")
	}
	eff := routing.SettingsFrom(st.Data).ServiceCatalog
	verified, err := servicecatalog.VerifyWithOptions(pkgBytes, keys, servicecatalog.VerifyOptions{
		CurrentVersion:  serviceCatalogMetaVersion(st.Data),
		CurrentRevision: eff.Revision,
	})
	if err != nil {
		code := servicecatalog.ErrorCodeOf(err)
		if code == "" {
			code = servicecatalog.CodeBadFormat
		}
		return nil, catalogVerifyError(string(code), err.Error())
	}
	if err := checkCatalogCompiles(verified.Catalog); err != nil {
		return nil, catalogVerifyError("compile_failed", err.Error())
	}
	candidate := cloneDataMap(st.Data)
	backup := map[string]any{}
	if v, ok := st.Data["service_catalog"]; ok {
		backup["catalog_present"] = true
		backup["catalog"] = v
	} else {
		backup["catalog_present"] = false
	}
	if v, ok := st.Data[keyServiceCatalogMeta]; ok {
		backup["meta_present"] = true
		backup["meta"] = v
	} else {
		backup["meta_present"] = false
	}
	candidate[keyServiceCatalogBack] = backup
	candidate["service_catalog"] = jsonRoundTripMap(verified.Payload)
	candidate[keyServiceCatalogMeta] = map[string]any{
		"format_version":  verified.Package.FormatVersion,
		"catalog_version": verified.Package.CatalogVersion,
		"publisher":       verified.Package.Publisher,
		"revision":        verified.Package.Revision,
		"key_id":          verified.Package.KeyID,
		"digest":          verified.Digest,
		"source":          "package",
	}
	entry := map[string]any{"operation_id": id, "method": methodServiceCatalogImport, "digest": digest, "status": "pending"}
	if err := s.journal.Append(entry); err != nil {
		return nil, protocol.InternalError("фиксация намерения импорта каталога")
	}
	saved, err := s.store.Save(func(st2 *storage.State) { st2.Data = cloneDataMap(candidate) })
	if err != nil {
		return nil, protocol.InternalError("запись каталога")
	}
	s.afterCatalogChange()
	result := map[string]any{
		"operation_id":    id,
		"action":          "import",
		"config_rev":      saved.Revision,
		"catalog_version": verified.Package.CatalogVersion,
		"revision":        verified.Catalog.Revision,
		"source":          "package",
		"publisher":       verified.Package.Publisher,
		"key_id":          verified.Package.KeyID,
	}
	entry["status"] = "completed"
	entry["result"] = result
	if err := s.journal.Append(entry); err != nil {
		return nil, protocol.NewError(protocol.KindOutcomeUnknown, "итог импорта каталога требует сверки")
	}
	return result, nil
}

// applyCatalogRollback возвращает предыдущий эффективный каталог из
// снимка service_catalog_backup атомарно (одним Save). Снимок тратится:
// повторный откат без нового импорта — понятная ошибка.
func (s *Server) applyCatalogRollback(id, digest string, st *storage.State) (map[string]any, *protocol.Error) {
	backup, ok := st.Data[keyServiceCatalogBack].(map[string]any)
	if !ok {
		return nil, protocol.InvalidParams("нет снимка каталога для отката")
	}
	candidate := cloneDataMap(st.Data)
	if present, _ := backup["catalog_present"].(bool); present {
		candidate["service_catalog"] = backup["catalog"]
	} else {
		delete(candidate, "service_catalog")
	}
	if metaPresent, _ := backup["meta_present"].(bool); metaPresent {
		candidate[keyServiceCatalogMeta] = backup["meta"]
	} else {
		delete(candidate, keyServiceCatalogMeta)
	}
	delete(candidate, keyServiceCatalogBack)
	restored := routing.SettingsFrom(candidate).ServiceCatalog
	if err := checkCatalogCompiles(restored); err != nil {
		return nil, catalogVerifyError("compile_failed", "снимок каталога не компилируется: "+err.Error())
	}
	entry := map[string]any{"operation_id": id, "method": methodServiceCatalogImport, "digest": digest, "status": "pending"}
	if err := s.journal.Append(entry); err != nil {
		return nil, protocol.InternalError("фиксация намерения отката каталога")
	}
	saved, err := s.store.Save(func(st2 *storage.State) { st2.Data = cloneDataMap(candidate) })
	if err != nil {
		return nil, protocol.InternalError("запись отката каталога")
	}
	s.afterCatalogChange()
	result := map[string]any{
		"operation_id":    id,
		"action":          "rollback",
		"config_rev":      saved.Revision,
		"catalog_version": serviceCatalogMetaVersion(saved.Data),
		"revision":        restored.Revision,
		"source":          serviceCatalogSource(saved.Data),
	}
	entry["status"] = "completed"
	entry["result"] = result
	if err := s.journal.Append(entry); err != nil {
		return nil, protocol.NewError(protocol.KindOutcomeUnknown, "итог отката каталога требует сверки")
	}
	return result, nil
}

func (s *Server) afterCatalogChange() {
	s.wakeRouting()
	if a := s.liveReach.Load(); a != nil {
		a.invalidateActions("policy_changed")
	}
}

func catalogVerifyError(code string, msg string) *protocol.Error {
	return &protocol.Error{
		Kind:    protocol.KindVerifyFailed,
		Message: msg,
		Data:    map[string]any{"reason_code": code},
	}
}

func cloneDataMap(in map[string]any) map[string]any {
	out := make(map[string]any, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

// jsonRoundTripMap приводит payload к формам map[string]any/[]any/float64,
// которые переживают запись state.Data (как после чтения из state.json).
func jsonRoundTripMap(in map[string]any) map[string]any {
	raw, err := json.Marshal(in)
	if err != nil {
		return cloneDataMap(in)
	}
	var out map[string]any
	if json.Unmarshal(raw, &out) != nil {
		return cloneDataMap(in)
	}
	return out
}
