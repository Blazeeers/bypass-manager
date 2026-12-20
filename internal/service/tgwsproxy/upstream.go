package tgwsproxy

// Пин upstream-зависимости адаптера (P4.4): Flowseal/tg-ws-proxy, снимок
// 22e3bb1. Зависимость закреплена контрактным тестом TestUpstreamPin:
// константы должны совпадать с tools/module-tgws/UPSTREAM.json (рецепт
// сборки берёт оттуда же). Не использовать latest как идентификатор пакета.

const UpstreamSHA = "22e3bb111c68856f873bd1514be59afadc07e605"

// UpstreamFiles — дайджесты файлов снимка, используемых пакетом
// (проверены по реальному клону).
var UpstreamFiles = map[string]string{
	"proxy/tg_ws_proxy.py": "4b8f5ede4537328f019750c206d01df7a72dc7a2739625291238177d60d11fc2",
	"proxy/config.py":      "7d3b83a72d9d91db397a19c25cb5a3b5211f8c5aaf52235b7e03e0bc7293c6be",
	"proxy/utils.py":       "c5b21a40cca33b1a7b230192ecdf132e8a59b765232547d372dc2fb53f4f8de8",
	"proxy/_aes.py":        "5b07f23c1d65140fb933e2c31d42817012d2ff4b60664f69146fe2554d54d528",
	"LICENSE":              "2a98256df06052c3b132cf522e356da90ade2f749b6f7435f7cdafd1d9123fa2",
	"pyproject.toml":       "b5206b503bbe5dd50957824db2e1dd0239186717427724894a6bddd86c24a19d",
}
