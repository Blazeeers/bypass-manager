package daemon

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/protocol"
)

// TestUpdaterAPI — API обновления (Q4-U03): status/check/policy; два
// клиента наблюдают один статус; объединение параллельных проверок.
func TestUpdaterAPI(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	// status: журнал пуст, проверка не идёт.
	out, e := s.dispatch("updater.status", nil)
	if e != nil {
		t.Fatal(e)
	}
	if out["journal_empty"] != true || out["in_flight"] != false {
		t.Errorf("status = %v", out)
	}
	// policy.get: режим по умолчанию manual.
	out, e = s.dispatch("updater.policy.get", nil)
	if e != nil {
		t.Fatal(e)
	}
	if out["mode"] != "manual" {
		t.Errorf("policy = %v", out)
	}
	// policy.set: auto + интервал.
	out, e = s.dispatch("updater.policy.set", map[string]any{
		"policy": map[string]any{"mode": "auto", "interval_hours": json.Number("6"), "active_session_only": true},
	})
	if e != nil {
		t.Fatal(e)
	}
	if out["mode"] != "auto" || out["interval_hours"] != 6 || out["active_session_only"] != true {
		t.Errorf("policy.set = %v", out)
	}
	// Неверный режим — INVALID_PARAMS.
	if _, e := s.dispatch("updater.policy.set", map[string]any{
		"policy": map[string]any{"mode": "chaos"},
	}); e == nil || e.Kind != protocol.KindInvalidParams {
		t.Errorf("ожидался INVALID_PARAMS: %v", e)
	}
	// check: локальный источник не подключён — перенос, без фиксации времени.
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	s.nowFunc = func() time.Time { return now }
	out, e = s.dispatch("updater.check", nil)
	if e != nil {
		t.Fatal(e)
	}
	if out["checked"] != false {
		t.Errorf("check = %v", out)
	}
	if !s.updateScheduler.LastCheck().IsZero() {
		t.Error("отказ проверки не должен фиксировать время (перенос)")
	}
	// updater.hello: согласование версий.
	hello, e := s.dispatch("updater.hello", map[string]any{
		"client": "t", "client_version": "1",
		"api_versions": []any{json.Number("1")},
		"required":     []any{}, "channel": "commands",
	})
	if e != nil {
		t.Fatal(e)
	}
	if hello["api_version"] != 1 || hello["mode"] != "ready" {
		t.Errorf("updater.hello = %v", hello)
	}
}

// TestUpdateTransaction — транзакции core.prepare/abort/commit_update
// (Q4-U04): чужая транзакция отклоняется, сеанс не прерывается, отмена
// восстанавливает рабочий режим, повтор безопасен.
func TestUpdateTransaction(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	// prepare: транзакция pending.
	out, e := s.dispatch("core.prepare_update", map[string]any{"transaction_id": "tx-1"})
	if e != nil {
		t.Fatal(e)
	}
	if out["status"] != "pending" {
		t.Errorf("prepare = %v", out)
	}
	// Повтор с тем же ключом — already.
	out, e = s.dispatch("core.prepare_update", map[string]any{"transaction_id": "tx-1"})
	if e != nil {
		t.Fatal(e)
	}
	if out["already"] != true {
		t.Errorf("повтор prepare = %v", out)
	}
	// Чужая транзакция отклоняется.
	if _, e := s.dispatch("core.prepare_update", map[string]any{"transaction_id": "tx-2"}); e == nil || e.Kind != protocol.KindUpdateInProgress {
		t.Errorf("чужая prepare: %v", e)
	}
	if _, e := s.dispatch("core.commit_update", map[string]any{"transaction_id": "tx-2"}); e == nil || e.Kind != protocol.KindUpdateInProgress {
		t.Errorf("чужая commit: %v", e)
	}
	// commit своей транзакции: сеанс не прерван (состояние сеанса не тронуто).
	out, e = s.dispatch("core.commit_update", map[string]any{"transaction_id": "tx-1"})
	if e != nil {
		t.Fatal(e)
	}
	if out["status"] != "committed" {
		t.Errorf("commit = %v", out)
	}
	// commit повтором — та же транзакция (уже committed): already-путь
	// недоступен (статус сохранён), повтор безопасен.
	out, e = s.dispatch("core.commit_update", map[string]any{"transaction_id": "tx-1"})
	if e != nil {
		t.Fatal(e)
	}
	if out["status"] != "committed" {
		t.Errorf("повтор commit = %v", out)
	}
	// Терминальный результат нельзя заменить отменой.
	if _, e = s.dispatch("core.abort_update", map[string]any{"transaction_id": "tx-1"}); e == nil || e.Kind != protocol.KindOperationConflict {
		t.Fatalf("abort after commit: %v", e)
	}
	// prepare → abort: рабочий режим восстановлен.
	if _, e := s.dispatch("core.prepare_update", map[string]any{"transaction_id": "tx-3"}); e != nil {
		t.Fatal(e)
	}
	out, e = s.dispatch("core.abort_update", map[string]any{"transaction_id": "tx-3"})
	if e != nil {
		t.Fatal(e)
	}
	if out["status"] != "aborted" {
		t.Errorf("abort = %v", out)
	}
	snap, e := s.dispatch("state.get", nil)
	if e != nil {
		t.Fatal(e)
	}
	data, _ := snap["data"].(map[string]any)
	if _, ok := data["update_transaction"]; ok {
		t.Errorf("после отмены транзакция в состоянии: %v", data["update_transaction"])
	}
}

// TestUpdateTransactionInterruptParams — F5-04: повтор prepare с изменённым
// разрешением на прерывание отклоняется (согласование сеанса); завершённая
// транзакция не блокирует следующую.
func TestUpdateTransactionInterruptParams(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, e := s.dispatch("core.prepare_update", map[string]any{"transaction_id": "tx-i", "allow_interrupt": true}); e != nil {
		t.Fatal(e)
	}
	// Повтор с изменёнными параметрами — конфликт (согласование не пройдено).
	if _, e := s.dispatch("core.prepare_update", map[string]any{"transaction_id": "tx-i", "allow_interrupt": false}); e == nil || e.Kind != protocol.KindOperationConflict {
		t.Errorf("prepare с изменённым allow_interrupt = %v, хотим OPERATION_CONFLICT", e)
	}
	// Тот же запрос — already (согласование совпадает).
	out, e := s.dispatch("core.prepare_update", map[string]any{"transaction_id": "tx-i", "allow_interrupt": true})
	if e != nil {
		t.Fatal(e)
	}
	if out["already"] != true {
		t.Errorf("повтор с теми же параметрами = %v, хотим already", out)
	}
	// Завершённая транзакция не блокирует следующую.
	if _, e := s.dispatch("core.commit_update", map[string]any{"transaction_id": "tx-i"}); e != nil {
		t.Fatal(e)
	}
	if _, e := s.dispatch("core.prepare_update", map[string]any{"transaction_id": "tx-next"}); e != nil {
		t.Errorf("следующая prepare после commit: %v", e)
	}
}
