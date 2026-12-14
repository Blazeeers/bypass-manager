package protocol

import (
	"encoding/json"
	"strings"
)

// envelopeFields — допустимые поля оболочки запроса (request.schema.json).
var envelopeFields = map[string]bool{
	"jsonrpc": true,
	"method":  true,
	"params":  true,
	"id":      true,
}

// ValidateRequestEnvelope проверяет форму запроса клиента: jsonrpc, method,
// id, params; лишние поля оболочки отклоняются (Python-эталон, аудит C10).
// Клиентские уведомления без id диспетчер не выполняет — проверка
// вызывается только для сообщений, которые считаются запросом.
func ValidateRequestEnvelope(msg map[string]any) *Error {
	if v, ok := msg["jsonrpc"].(string); !ok || v != "2.0" {
		return InvalidRequest("поле jsonrpc должно быть строкой «2.0»")
	}
	if _, ok := msg["method"].(string); !ok {
		return InvalidRequest("поле method обязательно и должно быть строкой")
	}
	if id, present := msg["id"]; present && id != nil {
		switch id.(type) {
		case string, float64, json.Number:
		default:
			return InvalidRequest("id — строка или число")
		}
	}
	if params, present := msg["params"]; present && params != nil {
		if _, ok := params.(map[string]any); !ok {
			return InvalidRequest("params — объект")
		}
	}
	var extra []string
	for key := range msg {
		if !envelopeFields[key] {
			extra = append(extra, key)
		}
	}
	if len(extra) > 0 {
		return InvalidRequest("лишние поля оболочки: " + strings.Join(extra, ", "))
	}
	return nil
}
