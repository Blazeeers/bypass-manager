package main

import (
	"encoding/json"
	"fmt"

	"github.com/Blazeeers/bypass-manager/internal/component"
	"github.com/Blazeeers/bypass-manager/internal/domain/config"
	"github.com/Blazeeers/bypass-manager/internal/domain/routes"
)

// engineConfig — конфигурация Xray для внешнего исполнителя (P0.3.2):
// routing != nil — полная сборка BuildConfig(Input) (маршрутизация ядра);
// routing == nil — старое поведение (компиляция узла, совместимость с
// тестами и откат). Порт и сервер заполняются здесь: узел даёт outbound,
// alias — имя сервера в конфиге.
func engineConfig(node component.Node, alias string, port int, routing *config.Input) (any, error) {
	return engineConfigFromDir("", node, alias, port, routing)
}

func engineConfigFromDir(dir string, node component.Node, alias string, port int, routing *config.Input) (any, error) {
	if routing == nil {
		return node.Compile(port)
	}
	var out map[string]any
	if err := json.Unmarshal(node.Outbound, &out); err != nil {
		return nil, err
	}
	in := *routing
	in.Port = port
	srv := config.Server{Name: alias, Link: "node:" + alias, Outbound: out}
	in.Server, in.Servers, in.CurrentServer = srv, []config.Server{srv}, &srv
	seen := map[string]bool{alias: true}
	for _, rule := range routes.NormaliseRoutes(in.UserRoutes) {
		name := rule.Server
		if name == "" || seen[name] {
			continue
		}
		other, err := component.Load(dir, name)
		if err != nil || other.Engine != "xray" {
			return nil, fmt.Errorf("недоступен узел Xray для %s", rule.Domain)
		}
		var outbound map[string]any
		if err := json.Unmarshal(other.Outbound, &outbound); err != nil || len(outbound) == 0 {
			return nil, fmt.Errorf("некорректный outbound для %s", rule.Domain)
		}
		in.Servers = append(in.Servers, config.Server{Name: name, Link: "node:" + name, Outbound: outbound})
		seen[name] = true
	}
	built, err := config.BuildConfig(in)
	if err != nil {
		return nil, err
	}
	return built.Config, nil
}
