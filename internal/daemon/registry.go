// Package daemon — JSON-RPC сервер Go-ядра: реестр методов, валидация
// параметров и обработка соединений.
package daemon

import (
	"encoding/json"
	"sort"

	ipc "github.com/Blazeeers/bypass-manager/contracts/ipc/v1"
	"github.com/Blazeeers/bypass-manager/internal/protocol"
)

// ParamSpec описывает параметр метода IPC.
type ParamSpec struct {
	Type     string // string | integer | boolean | number | object | array
	Required bool
	Enum     []string // допустимые значения (для string)
	Items    string   // тип элементов (для array)
}

// MethodSpec — запись метода реестра.
type MethodSpec struct {
	Service    string // core | updater
	Family     string
	MinAPI     int    `json:"min_api"`
	Capability string // "" — доступна всегда
	OpType     string `json:"op_type"`
	Channels   []string
	Params     map[string]ParamSpec
	Errors     []protocol.ErrorKind
	Resources  []string
	Masking    []string
}

// REGISTRY содержит схемы обеих служб. Регистрация схемы не включает метод.
var REGISTRY = loadRegistry()

func loadRegistry() map[string]MethodSpec {
	var spec struct {
		API     int `json:"api_version"`
		Methods map[string]MethodSpec
	}
	if err := json.Unmarshal([]byte(ipc.Registry), &spec); err != nil {
		panic(err)
	}
	if spec.API != protocol.APIVersion || len(spec.Methods) == 0 {
		panic("incompatible IPC registry")
	}
	return spec.Methods
}

func IsFeatureUnavailable(name string) bool {
	switch name {
	case "guard.arm", "core.hello", "core.health", "state.get", "jobs.list", "jobs.get", "jobs.cancel", "operations.get", "events.subscribe", "checks.run", "settings.get", "settings.patch", "profiles.list", "profiles.apply", "connection.nodes", "connection.node_test", "connection.select", "connection.start", "connection.stop", "connection.restart", "connection.import.preview", "connection.import.commit", "subscriptions.list", "subscriptions.refresh", "subscriptions.patch", "subscriptions.remove", "panic.disable_all", "panic.resume", "routing.state", "routes.list", "routes.audit", "routes.rollback", "routes.apply", "networks.list", "zapret.sweep", "zapret.set_strategy", "zapret.restart", "tgws.restart", "droute.install", "droute.uninstall", "migration.tray.plan", "migration.tray.apply", "health.get", "health.run", "updater.hello", "updater.status", "updater.check", "updater.policy.get", "updater.policy.set", "core.prepare_update", "core.abort_update", "core.commit_update", "transfer.analyze", "transfer.export", "transfer.import", "transfer.restore", "catalog.update", "updater.install", "updater.rollback", "system.elevated", "modules.list", "modules.get", "modules.plan", "modules.enable", "modules.disable", "modules.runtime.status", "modules.runtime.start", "modules.runtime.stop", "modules.runtime.restart", "modules.profiles.list", "modules.profiles.validate", "modules.profiles.select", "modules.settings.get", "modules.settings.update", "modules.credentials.get", "updater.modules.apply", "updater.modules.rollback", "reachability.status", "reachability.explain", "reachability.reset", "connections.list", "quality.nodes", "quality.history", "quality.test", "routing.respond", "service_catalog.import":
		return false
	}
	_, known := REGISTRY[name]
	return known
}

// GetMethod — запись метода или nil.
func GetMethod(name string) (MethodSpec, bool) {
	spec, ok := REGISTRY[name]
	return spec, ok
}

// AllMethods — имена методов (отсортированно).
func AllMethods() []string {
	names := make([]string, 0, len(REGISTRY))
	for name := range REGISTRY {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// CapabilitiesFor — возможности сервиса (для hello). Методы с
// FEATURE_UNAVAILABLE (системный адаптер не подключён, фаза H) НЕ объявляются:
// «метод разрешается объявлять только после проверки его поведения на ОС».
func CapabilitiesFor(service string) []string {
	seen := map[string]bool{}
	var caps []string
	for name, spec := range REGISTRY {
		if spec.Service != service || spec.Capability == "" || seen[spec.Capability] {
			continue
		}
		if IsFeatureUnavailable(name) {
			continue
		}
		seen[spec.Capability] = true
		caps = append(caps, spec.Capability)
	}
	sort.Strings(caps)
	return caps
}

func typeCheck(value any, spec ParamSpec) bool {
	switch spec.Type {
	case "string":
		_, ok := value.(string)
		return ok
	case "integer":
		// ParseMessage использует UseNumber: числа приходят как json.Number.
		n, ok := value.(json.Number)
		if !ok {
			return false
		}
		_, err := n.Int64()
		return err == nil
	case "boolean":
		_, ok := value.(bool)
		return ok
	case "number":
		_, ok := value.(json.Number)
		return ok
	case "object":
		_, ok := value.(map[string]any)
		return ok
	case "array":
		arr, ok := value.([]any)
		if !ok {
			return false
		}
		for _, item := range arr {
			if !typeCheck(item, ParamSpec{Type: spec.Items}) {
				return false
			}
		}
		return true
	}
	return false
}

// ValidateParams проверяет параметры запроса по схеме метода: обязательные
// поля, типы и перечисления. Неизвестные поля отклоняются.
func ValidateParams(name string, params map[string]any) *protocol.Error {
	spec, ok := GetMethod(name)
	if !ok {
		return protocol.MethodNotFound(name)
	}
	for field, pspec := range spec.Params {
		if pspec.Required {
			if _, present := params[field]; !present {
				return protocol.InvalidParams("не хватает обязательного поля: " + field)
			}
		}
	}
	for field, value := range params {
		pspec, known := spec.Params[field]
		if !known {
			return protocol.InvalidParams("неизвестное поле параметра: " + field)
		}
		if pspec.Type == "string" {
			s, ok := value.(string)
			if !ok {
				return protocol.InvalidParams("неверный тип или значение поля: " + field)
			}
			if len(pspec.Enum) > 0 {
				found := false
				for _, e := range pspec.Enum {
					if e == s {
						found = true
						break
					}
				}
				if !found {
					return protocol.InvalidParams("неверный тип или значение поля: " + field)
				}
			}
			continue
		}
		if !typeCheck(value, pspec) {
			return protocol.InvalidParams("неверный тип или значение поля: " + field)
		}
	}
	return nil
}
