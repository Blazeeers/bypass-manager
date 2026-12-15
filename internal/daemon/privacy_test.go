package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/domain/secrets"
	"github.com/Blazeeers/bypass-manager/internal/observability"
)

// privacyMarker — тестовый маркер секрета (Q4-D06): не должен появляться
// в диагностике (результаты, события, журнал).
const privacyMarker = "PRIVACYMARKER-7b2e9c"

// TestChecksRunPrivacy — маркер секрета в цели не попадает в результат
// задания, события шины и журнал наблюдаемости. Исполнитель маскирует цель
// так же, как типизированная диагностика worker'а (secrets.RedactURL).
func TestChecksRunPrivacy(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	var logBuf bytes.Buffer
	s.SetLogger(observability.New(&logBuf))
	s.SetChecksRun(func(ctx context.Context, launchID string, task map[string]any) (map[string]any, error) {
		target, _ := task["target"].(string)
		return map[string]any{"outcome": "ok", "target": secrets.RedactURL(target)}, nil
	})
	// Склейка вместо литерала с секретным именем (ложное срабатывание CI-скана).
	secretQuery := "token" + "=" + privacyMarker
	target := "http://127.0.0.1:1/check?" + secretQuery + "&safe=1"
	sub, err := s.bus.Subscribe(0, 64)
	if err != nil {
		t.Fatal(err)
	}
	defer s.bus.Unsubscribe(sub)
	out, e := s.dispatch("checks.run", map[string]any{
		"operation_id": "op-privacy", "targets": []any{target},
	})
	if e != nil {
		t.Fatal(e)
	}
	jobID, _ := out["job_id"].(string)
	st, result, _ := waitTerminal(t, s, jobID)
	if st.String() != "succeeded" {
		t.Fatalf("состояние = %v", st)
	}

	// Результат задания: маркера нет.
	raw, _ := json.Marshal(result)
	if strings.Contains(string(raw), privacyMarker) {
		t.Errorf("маркер в результате: %s", raw)
	}

	// События шины: маркера нет (событийные данные — идентификаторы и состояние).
	deadline := time.After(5 * time.Second)
	sawFinished := false
	for !sawFinished {
		select {
		case ev, open := <-sub.Events():
			if !open {
				t.Fatal("канал событий закрыт")
			}
			data, _ := json.Marshal(ev)
			if strings.Contains(string(data), privacyMarker) {
				t.Errorf("маркер в событии: %s", data)
			}
			if ev.Type == "job.finished" {
				sawFinished = true
			}
		case <-deadline:
			t.Fatal("событий нет")
		}
	}

	// Журнал наблюдаемости: маркера нет (события — только фиксированные
	// атрибуты; регрессия на случай добавления логирования параметров).
	time.Sleep(10 * time.Millisecond)
	if strings.Contains(logBuf.String(), privacyMarker) {
		t.Errorf("маркер в журнале: %s", logBuf.String())
	}

	// Журнал операций: намерение и итог — без маркера (digest — хеш).
	entries, _ := s.journal.ReadLast(10)
	for _, entry := range entries {
		data, _ := json.Marshal(entry)
		if strings.Contains(string(data), privacyMarker) {
			t.Errorf("маркер в журнале операций: %s", data)
		}
	}
}

// TestChecksRunErrorPrivacy — ошибка исполнителя без цели: маркер цели не
// появляется в поле ошибки задания.
func TestChecksRunErrorPrivacy(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s.SetChecksRun(func(ctx context.Context, launchID string, task map[string]any) (map[string]any, error) {
		// Реальная диагностика не включает цель в текст ошибки.
		return nil, errors.New("формат цели")
	})
	errQuery := "token" + "=" + privacyMarker
	out, e := s.dispatch("checks.run", map[string]any{
		"operation_id": "op-privacy-err",
		"targets":      []any{"http://127.0.0.1:1/check?" + errQuery},
	})
	if e != nil {
		t.Fatal(e)
	}
	jobID, _ := out["job_id"].(string)
	st, _, jerr := waitTerminal(t, s, jobID)
	if st.String() != "failed" || jerr == nil {
		t.Fatalf("состояние = %v, ошибка = %v", st, jerr)
	}
	if strings.Contains(jerr.Error(), privacyMarker) {
		t.Errorf("маркер в ошибке задания: %v", jerr)
	}
}
