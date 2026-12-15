// Package daemon — JSON-RPC сервер Go-ядра: реестр методов, валидация
// параметров, диспетчер соединений (Python-эталон: daemon/registry.py,
// daemon/dispatcher.py, daemon/handlers.py).
//
// Этап 2 (ядро-каркас): реализовано обнаружение (core.hello, core.health)
// и наблюдение состояния (state.get). Остальные методы реестра Python-API
// добавляются по мере переноса доменов (parity.tsv).
package daemon

import (
	"encoding/json"
	"sort"

	"github.com/Blazeeers/bypass-manager/go/internal/protocol"
)

// ParamSpec — схема параметра метода (зеркало registry.py Python).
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
	MinAPI     int
	Capability string // "" — доступна всегда
	OpType     string
	Channels   []string
	Params     map[string]ParamSpec
	Errors     []protocol.ErrorKind
}

// REGISTRY — реестр методов Go-ядра. Часть методов связана с готовыми
// компонентами ядра (jobs, operations, events); методы, требующие системных
// адаптеров (connection.control, checks, panic, update — фаза H),
// зарегистрированы для обнаружения/возможностей, но диспетчер отвечает
// FEATURE_UNAVAILABLE (эталон Python: системные адаптеры демона не подключены).
var REGISTRY = map[string]MethodSpec{
	"core.hello": {
		Service: "core", Family: "discovery", MinAPI: 1, OpType: protocol.OpRead,
		Channels: []string{protocol.ChannelCommands, protocol.ChannelEvents},
		Params: map[string]ParamSpec{
			"client":         {Type: "string", Required: true},
			"client_version": {Type: "string", Required: true},
			"api_versions":   {Type: "array", Required: true, Items: "integer"},
			"required":       {Type: "array", Required: true, Items: "string"},
			"channel":        {Type: "string", Required: true, Enum: protocol.Channels},
			"token":          {Type: "string"},
		},
		Errors: []protocol.ErrorKind{protocol.KindAPIIncompatible},
	},
	"core.health": {
		Service: "core", Family: "discovery", MinAPI: 1, OpType: protocol.OpRead,
		Channels: []string{protocol.ChannelCommands},
		Params:   map[string]ParamSpec{},
		Errors:   nil,
	},
	"state.get": {
		Service: "core", Family: "observation", MinAPI: 1,
		Capability: "state.read", OpType: protocol.OpRead,
		Channels: []string{protocol.ChannelCommands},
		Params:   map[string]ParamSpec{},
		Errors:   nil,
	},
	// — связанные с готовыми компонентами ядра (фаза G/D) —
	"jobs.list": {
		Service: "core", Family: "jobs", MinAPI: 1, Capability: "jobs",
		OpType: protocol.OpRead, Channels: []string{protocol.ChannelCommands},
		Params: map[string]ParamSpec{
			"limit": {Type: "integer"}, "state": {Type: "string"},
		},
		Errors: nil,
	},
	"jobs.get": {
		Service: "core", Family: "jobs", MinAPI: 1, Capability: "jobs",
		OpType: protocol.OpRead, Channels: []string{protocol.ChannelCommands},
		Params: map[string]ParamSpec{"job_id": {Type: "string", Required: true}},
		Errors: []protocol.ErrorKind{protocol.KindInvalidParams},
	},
	"jobs.cancel": {
		Service: "core", Family: "jobs", MinAPI: 1, Capability: "jobs",
		OpType: protocol.OpMutate, Channels: []string{protocol.ChannelCommands},
		Params: map[string]ParamSpec{"job_id": {Type: "string", Required: true}},
		Errors: []protocol.ErrorKind{protocol.KindBusy, protocol.KindOperationConflict},
	},
	"operations.get": {
		Service: "core", Family: "operations", MinAPI: 1, Capability: "state.read",
		OpType: protocol.OpRead, Channels: []string{protocol.ChannelCommands},
		Params: map[string]ParamSpec{}, Errors: nil,
	},
	"events.subscribe": {
		Service: "core", Family: "events", MinAPI: 1, Capability: "events",
		OpType: protocol.OpLong, Channels: []string{protocol.ChannelEvents},
		Params: map[string]ParamSpec{
			"after_seq": {Type: "integer"}, "channel": {Type: "string", Enum: protocol.Channels},
		},
		Errors: []protocol.ErrorKind{protocol.KindResyncRequired},
	},
	// — требуют системных адаптеров (фаза H): FEATURE_UNAVAILABLE —
	"connection.nodes": {
		Service: "core", Family: "connection", MinAPI: 1, Capability: "connection.read",
		OpType: protocol.OpRead, Channels: []string{protocol.ChannelCommands},
		Params: map[string]ParamSpec{}, Errors: []protocol.ErrorKind{protocol.KindFeatureUnavailable},
	},
	"connection.select": {
		Service: "core", Family: "connection", MinAPI: 1, Capability: "connection.select",
		OpType: protocol.OpMutate, Channels: []string{protocol.ChannelCommands},
		Params: map[string]ParamSpec{}, Errors: []protocol.ErrorKind{protocol.KindFeatureUnavailable},
	},
	"connection.start": {
		Service: "core", Family: "connection", MinAPI: 1, Capability: "connection.control",
		OpType: protocol.OpMutate, Channels: []string{protocol.ChannelCommands},
		Params: map[string]ParamSpec{}, Errors: []protocol.ErrorKind{protocol.KindFeatureUnavailable},
	},
	"connection.stop": {
		Service: "core", Family: "connection", MinAPI: 1, Capability: "connection.control",
		OpType: protocol.OpMutate, Channels: []string{protocol.ChannelCommands},
		Params: map[string]ParamSpec{}, Errors: []protocol.ErrorKind{protocol.KindFeatureUnavailable},
	},
	"connection.restart": {
		Service: "core", Family: "connection", MinAPI: 1, Capability: "connection.control",
		OpType: protocol.OpMutate, Channels: []string{protocol.ChannelCommands},
		Params: map[string]ParamSpec{}, Errors: []protocol.ErrorKind{protocol.KindFeatureUnavailable},
	},
	"checks.run": {
		Service: "core", Family: "checks", MinAPI: 1, Capability: "checks",
		OpType: protocol.OpLong, Channels: []string{protocol.ChannelCommands},
		Params: map[string]ParamSpec{}, Errors: []protocol.ErrorKind{protocol.KindFeatureUnavailable},
	},
	"panic.disable_all": {
		Service: "core", Family: "panic", MinAPI: 1, Capability: "panic",
		OpType: protocol.OpMutate, Channels: []string{protocol.ChannelCommands},
		Params: map[string]ParamSpec{}, Errors: []protocol.ErrorKind{protocol.KindFeatureUnavailable},
	},
}

// featureUnavailableMethods — методы, требующие системных адаптеров (фаза H);
// диспетчер отвечает FEATURE_UNAVAILABLE (эталон Python: адаптеры демона
// не подключены, сценарии не заявляются до проверки на ОС).
var featureUnavailableMethods = map[string]bool{
	"connection.nodes": true, "connection.select": true, "connection.start": true,
	"connection.stop": true, "connection.restart": true, "checks.run": true,
	"panic.disable_all": true,
}

// IsFeatureUnavailable — метод зарегистрирован, но системный адаптер не
// подключён (FEATURE_UNAVAILABLE).
func IsFeatureUnavailable(name string) bool { return featureUnavailableMethods[name] }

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
// поля, типы, enum; неизвестные поля отклоняются (Python-эталон).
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
