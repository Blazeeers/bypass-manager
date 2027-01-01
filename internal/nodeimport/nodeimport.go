// Package nodeimport — импорт ссылок VPN в приватный набор узлов
// (nodes.json + catalog.json). Build добавляет разобранные ссылки к
// существующему набору Base: коллизии ID разрешаются отпечатком контента
// outbound, точные повторы помечаются unchanged. Удаления не выполняются;
// ревизию каталога назначает вызывающая сторона.
package nodeimport

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/Blazeeers/bypass-manager/internal/component"
	"github.com/Blazeeers/bypass-manager/internal/domain/links"
)

// Действия импорта по одной ссылке.
const (
	ActionAdd       = "add"
	ActionUnchanged = "unchanged"
	ActionConflict  = "conflict"
)

// DefaultProbe — контрольная цель импортируемого узла, когда в наборе нет
// узла с probe: пустой probe не проходит component.Load, импорт в пустой
// набор обязан давать валидный узел.
const DefaultProbe = "https://www.gstatic.com/generate_204"

// CatalogNode — запись каталога (catalog.json).
type CatalogNode struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Endpoint string `json:"endpoint"`
}

// Base — существующий набор узлов (для нового набора — пустой).
type Base struct {
	Rev     uint64
	Nodes   map[string]component.Node
	Catalog []CatalogNode
	Probe   string
}

// Entry — действие импорта по одной ссылке.
type Entry struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Protocol string `json:"protocol"`
	Action   string `json:"action"`
}

// Result — полный набор узлов и каталог плюс base, список действий и
// предупреждения разбора (без учётных данных ссылок).
type Result struct {
	Rev       uint64
	Nodes     map[string]component.Node
	Catalog   []CatalogNode
	Entries   []Entry
	Warnings  []string
	Added     int
	Unchanged int
	Conflict  int
	Invalid   int
}

// Build разбирает raw-вставку ссылок и добавляет её к base. base не
// мутируется: Result.Nodes — копия base.Nodes плюс новые узлы. Пустой ввод
// (ни серверов, ни предупреждений) — ошибка; невалидные строки не фатальны
// (Invalid++).
func Build(raw string, base Base) (Result, error) {
	r := links.ParseInput(raw)
	if len(r.Servers) == 0 && len(r.Warnings) == 0 {
		return Result{}, errors.New("нет ссылок для импорта")
	}
	res := Result{
		Rev:      base.Rev,
		Nodes:    make(map[string]component.Node, len(base.Nodes)),
		Catalog:  append([]CatalogNode(nil), base.Catalog...),
		Warnings: []string{},
		Invalid:  len(r.Warnings),
	}
	probe := base.Probe
	if probe == "" {
		probe = DefaultProbe
	}
	for _, w := range r.Warnings {
		res.Warnings = append(res.Warnings, maskWarning(w))
	}
	fpByID := map[string]string{}
	for id, n := range base.Nodes {
		res.Nodes[id] = n
		fpByID[id] = fingerprint(n.Outbound)
	}
	catalogSeen := map[string]bool{}
	for _, c := range res.Catalog {
		catalogSeen[c.ID] = true
	}
	for _, server := range r.Servers {
		p, err := links.ParseLink(server.Link)
		if err != nil || p.Host == "" || p.Port < 1 || p.Port > 65535 {
			res.Invalid++
			continue
		}
		b, err := json.Marshal(p.Outbound)
		if err != nil {
			res.Invalid++
			continue
		}
		fp := fingerprint(b)
		id := nodeID(server.Protocol, p.Host, p.Port)
		name := p.Name
		if name == "" {
			name = id
		}
		if _, taken := res.Nodes[id]; taken {
			if fpByID[id] == fp {
				res.Entries = append(res.Entries, Entry{ID: id, Name: name, Protocol: server.Protocol, Action: ActionUnchanged})
				res.Unchanged++
				continue
			}
			id = id + "-" + fp[:6]
			if _, taken := res.Nodes[id]; taken {
				if fpByID[id] == fp {
					res.Entries = append(res.Entries, Entry{ID: id, Name: name, Protocol: server.Protocol, Action: ActionUnchanged})
					res.Unchanged++
					continue
				}
				res.Entries = append(res.Entries, Entry{ID: id, Name: name, Protocol: server.Protocol, Action: ActionConflict})
				res.Conflict++
				continue
			}
		}
		res.Nodes[id] = component.Node{Engine: "xray", Outbound: b, Probe: probe}
		fpByID[id] = fp
		if !catalogSeen[id] {
			catalogSeen[id] = true
			res.Catalog = append(res.Catalog, CatalogNode{ID: id, Name: name, Endpoint: "external:" + id})
		}
		res.Entries = append(res.Entries, Entry{ID: id, Name: name, Protocol: server.Protocol, Action: ActionAdd})
		res.Added++
	}
	return res, nil
}

// nodeID — стабильный ID узла из протокола, адреса и порта.
func nodeID(protocol, host string, port int) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("%s/%s/%d", protocol, strings.ToLower(host), port)))
	return "node-" + hex.EncodeToString(sum[:10])
}

// fingerprint — отпечаток контента outbound (канонический JSON, 16 символов).
// Канонизация: json.Marshal сортирует ключи map; для RawMessage парсим в any
// и сериализуем заново. Невалидный JSON хешируется как есть.
func fingerprint(raw json.RawMessage) string {
	var v any
	if json.Unmarshal(raw, &v) == nil {
		if b, err := json.Marshal(v); err == nil {
			raw = b
		}
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])[:16]
}

// maskWarning — в предупреждении не должно быть учётных данных ссылки: всё,
// что идёт после схемы, маскируется.
func maskWarning(w string) string {
	if i := strings.Index(w, "://"); i >= 0 {
		return w[:i] + ": [скрыто]"
	}
	return w
}
