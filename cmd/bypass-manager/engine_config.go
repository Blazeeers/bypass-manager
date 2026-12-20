package main

import (
	"encoding/json"

	"github.com/Blazeeers/bypass-manager/internal/component"
	"github.com/Blazeeers/bypass-manager/internal/domain/config"
)

// engineConfig — конфигурация Xray для внешнего исполнителя (P0.3.2):
// routing != nil — полная сборка BuildConfig(Input) (маршрутизация ядра);
// routing == nil — старое поведение (компиляция узла, совместимость с
// тестами и откат). Порт и сервер заполняются здесь: узел даёт outbound,
// alias — имя сервера в конфиге.
func engineConfig(node component.Node, alias string, port int, routing *config.Input) (any, error) {
	if routing == nil {
		return node.Compile(port)
	}
	var out map[string]any
	if err := json.Unmarshal(node.Outbound, &out); err != nil {
		return nil, err
	}
	in := *routing
	in.Port = port
	srv := config.Server{Name: alias, Outbound: out}
	in.Server, in.Servers, in.CurrentServer = srv, []config.Server{srv}, &srv
	built, err := config.BuildConfig(in)
	if err != nil {
		return nil, err
	}
	return built.Config, nil
}
