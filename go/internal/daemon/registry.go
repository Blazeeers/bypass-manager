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

// REGISTRY — реестр методов Go-ядра (первый рабочий набор каркаса).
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

// CapabilitiesFor — возможности сервиса (для hello).
func CapabilitiesFor(service string) []string {
	seen := map[string]bool{}
	var caps []string
	for _, spec := range REGISTRY {
		if spec.Service != service || spec.Capability == "" || seen[spec.Capability] {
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
		return true // проверка ниже (enum)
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
