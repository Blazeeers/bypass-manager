package daemon

import (
	"context"
	"encoding/json"
	"strings"
	"unicode/utf8"

	"github.com/Blazeeers/bypass-manager/internal/protocol"
)

// Управление подписками (§3.3, экран 06): subscriptions.list/refresh/
// patch/remove. Полный URL (с токеном) в ответах IPC не возвращается
// никогда — только host. Записи живут в subscriptions.json (тот же
// атомарный путь, что и у импорта); ручное обновление — то же
// обновление, что и в цикле (загрузка, декод, nodeimport.Build, слияние),
// с теми же классами ошибок без URL. Удаление записи не трогает узлы
// nodes.json и каталог (они остаются ручными).

const (
	subNameMaxLen       = 120
	subMinIntervalHours = 1
	subMaxIntervalHours = 168
)

// subNextFetchAt — время следующей попытки (unix seconds): последний
// успех (или added_at) + интервал; выключенная подписка — 0.
func subNextFetchAt(rec *subRecord) int64 {
	if !subEnabled(rec) {
		return 0
	}
	base := rec.LastFetchAt
	if base == 0 {
		base = rec.AddedAt
	}
	return base + int64(subInterval(rec).Seconds())
}

// subSummary — запись для ответа IPC: без URL (только host).
func subSummary(rec *subRecord) map[string]any {
	name := rec.Name
	if name == "" {
		name = subHostName(rec.URL)
	}
	return map[string]any{
		"id":             rec.ID,
		"name":           name,
		"host":           subHostName(rec.URL),
		"added_at":       rec.AddedAt,
		"last_fetch_at":  rec.LastFetchAt,
		"next_fetch_at":  subNextFetchAt(rec),
		"last_status":    rec.LastStatus,
		"last_error":     rec.LastError,
		"node_count":     len(rec.NodeIDs),
		"missing_count":  len(rec.MissingNodeIDs),
		"interval_hours": subInterval(rec).Hours(),
		"enabled":        subEnabled(rec),
	}
}

// subListResult — {"subscriptions": [...]}; пустой список — [].
func subListResult(records []subRecord) map[string]any {
	out := make([]any, 0, len(records))
	for i := range records {
		out = append(out, subSummary(&records[i]))
	}
	return map[string]any{"subscriptions": out}
}

func findSubByID(records []subRecord, id string) *subRecord {
	for i := range records {
		if records[i].ID == id {
			return &records[i]
		}
	}
	return nil
}

func subNotFoundError(id string) *protocol.Error {
	return protocol.NewError(protocol.KindInvalidParams, "неизвестная подписка: "+id)
}

// handleSubscriptionsList — список записей подписок (без URL).
func (s *Server) handleSubscriptionsList(params map[string]any) (map[string]any, *protocol.Error) {
	records, changed, err := s.loadSubscriptionsChecked()
	if err != nil {
		return nil, protocol.InternalError("чтение подписок")
	}
	if changed {
		_ = s.saveSubscriptions(records)
	}
	return subListResult(records), nil
}

// handleSubscriptionsRefresh — ручное обновление: без id — все
// включённые записи, с id — только она (даже выключенная). Синхронно
// выполняет то же обновление, что и цикл; при успехе запись получает
// last_status=ok, при ошибке — last_status=error/last_error (рабочий
// набор узлов сохраняется). ok — все запрошенные обновились успешно.
func (s *Server) handleSubscriptionsRefresh(params map[string]any) (map[string]any, *protocol.Error) {
	id, _ := params["id"].(string)
	records, changed, err := s.loadSubscriptionsChecked()
	if err != nil {
		return nil, protocol.InternalError("чтение подписок")
	}
	var targets []*subRecord
	if id != "" {
		rec := findSubByID(records, id)
		if rec == nil {
			return nil, subNotFoundError(id)
		}
		targets = append(targets, rec)
	} else {
		for i := range records {
			if subEnabled(&records[i]) {
				targets = append(targets, &records[i])
			}
		}
	}
	ok := true
	for _, rec := range targets {
		if rerr := s.refreshSubscription(context.Background(), rec); rerr != nil {
			ok = false
		}
	}
	if changed || len(targets) > 0 {
		_ = s.saveSubscriptions(records)
	}
	result := subListResult(records)
	result["ok"] = ok
	return result, nil
}

// handleSubscriptionsPatch — точечное изменение записи: name (пробелы
// вокруг обрезаны, до 120 символов, пусто — показывается host),
// interval_hours (1..168), enabled (выключенная запись пропускается
// циклом). Смена интервала учитывается циклом на ближайшем такте.
func (s *Server) handleSubscriptionsPatch(params map[string]any) (map[string]any, *protocol.Error) {
	id, _ := params["id"].(string)
	if id == "" {
		return nil, protocol.InvalidParams("нужен id")
	}
	records, _, err := s.loadSubscriptionsChecked()
	if err != nil {
		return nil, protocol.InternalError("чтение подписок")
	}
	rec := findSubByID(records, id)
	if rec == nil {
		return nil, subNotFoundError(id)
	}
	if value, present := params["name"]; present {
		text, ok := value.(string)
		if !ok {
			return nil, protocol.InvalidParams("name: строка")
		}
		text = strings.TrimSpace(text)
		if utf8.RuneCountInString(text) > subNameMaxLen {
			return nil, protocol.InvalidParams("name: не больше 120 символов")
		}
		rec.Name = text
	}
	if value, present := params["interval_hours"]; present {
		n, ok := value.(json.Number)
		if !ok {
			return nil, protocol.InvalidParams("interval_hours: число")
		}
		hours, ferr := n.Float64()
		if ferr != nil || hours < subMinIntervalHours || hours > subMaxIntervalHours {
			return nil, protocol.InvalidParams("interval_hours: от 1 до 168")
		}
		rec.IntervalHours = hours
	}
	if value, present := params["enabled"]; present {
		flag, ok := value.(bool)
		if !ok {
			return nil, protocol.InvalidParams("enabled: bool")
		}
		rec.Enabled = &flag
	}
	_ = s.saveSubscriptions(records)
	return subListResult(records), nil
}

// handleSubscriptionsRemove — удаление записи из subscriptions.json;
// узлы nodes.json и каталога не удаляются (остаются ручными).
func (s *Server) handleSubscriptionsRemove(params map[string]any) (map[string]any, *protocol.Error) {
	id, _ := params["id"].(string)
	if id == "" {
		return nil, protocol.InvalidParams("нужен id")
	}
	records, _, err := s.loadSubscriptionsChecked()
	if err != nil {
		return nil, protocol.InternalError("чтение подписок")
	}
	idx := -1
	for i := range records {
		if records[i].ID == id {
			idx = i
			break
		}
	}
	if idx < 0 {
		return nil, subNotFoundError(id)
	}
	records = append(records[:idx], records[idx+1:]...)
	_ = s.saveSubscriptions(records)
	result := subListResult(records)
	result["ok"] = true
	return result, nil
}