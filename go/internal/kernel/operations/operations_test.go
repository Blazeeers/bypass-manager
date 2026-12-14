package operations

import (
	"errors"
	"sync"
	"testing"
)

func TestApply_IdempotentNoDoubleEffect(t *testing.T) {
	j := NewJournal()
	key := Key{OwnerScope: "tray", CommandType: "connection.select", TargetGeneration: 1}
	digest := Fingerprint(map[string]any{"node": "n1"})
	calls := 0
	use := func() (map[string]any, error) {
		calls++
		return map[string]any{"selected": "n1"}, nil
	}
	r1, err := j.Apply(key, digest, 0, use)
	if err != nil {
		t.Fatalf("первый Apply: %v", err)
	}
	if calls != 1 {
		t.Fatalf("эффект выполнен %d раз, хотим 1", calls)
	}
	// Повтор того же ключа и параметров — без повторного эффекта.
	r2, err := j.Apply(key, digest, 0, use)
	if err != nil {
		t.Fatalf("повтор Apply: %v", err)
	}
	if calls != 1 {
		t.Errorf("повтор выполнил эффект (%d), хотим 1 (идемпотентность)", calls)
	}
	if r1.Revision != r2.Revision || r1.Status != r2.Status {
		t.Errorf("повтор вернул иную запись: %+v vs %+v", r1, r2)
	}
}

func TestApply_SameKeyDifferentParams_Conflict(t *testing.T) {
	j := NewJournal()
	key := Key{OwnerScope: "tray", CommandType: "settings.patch", TargetGeneration: 1}
	d1 := Fingerprint(map[string]any{"a": 1})
	d2 := Fingerprint(map[string]any{"a": 2})
	if _, err := j.Apply(key, d1, 0, func() (map[string]any, error) { return nil, nil }); err != nil {
		t.Fatalf("первый Apply: %v", err)
	}
	// Тот же ключ, иные параметры — конфликт.
	if _, err := j.Apply(key, d2, 1, func() (map[string]any, error) { return nil, nil }); !errors.Is(err, ErrConflict) {
		t.Errorf("иные параметры = %v, хотим ErrConflict", err)
	}
}

func TestApply_StaleRevision(t *testing.T) {
	j := NewJournal()
	key := Key{OwnerScope: "omarchy", CommandType: "profile.apply", TargetGeneration: 2}
	d := Fingerprint(map[string]any{"p": "x"})
	// Ожидаемая ревизия 5, текущая 0 — устаревшая ревизия.
	if _, err := j.Apply(key, d, 5, func() (map[string]any, error) { return nil, nil }); !errors.Is(err, ErrStaleRevision) {
		t.Errorf("= %v, хотим ErrStaleRevision", err)
	}
}

func TestApply_ConcurrentSameRevision_OneSuccessOneConflict(t *testing.T) {
	// Приёмка D03: конкурентные записи одной ревизии — один успех, один конфликт.
	j := NewJournal()
	k1 := Key{OwnerScope: "tray", CommandType: "connection.select", TargetGeneration: 1}
	k2 := Key{OwnerScope: "tray", CommandType: "settings.patch", TargetGeneration: 1}
	d1 := Fingerprint(map[string]any{"n": "a"})
	d2 := Fingerprint(map[string]any{"n": "b"})
	var wg sync.WaitGroup
	var mu sync.Mutex
	successes, conflicts := 0, 0
	for _, tc := range []struct {
		key Key
		d   string
	}{{k1, d1}, {k2, d2}} {
		wg.Add(1)
		go func(key Key, d string) {
			defer wg.Done()
			_, err := j.Apply(key, d, 0, func() (map[string]any, error) { return nil, nil })
			mu.Lock()
			if err == nil {
				successes++
			} else if errors.Is(err, ErrStaleRevision) {
				conflicts++
			}
			mu.Unlock()
		}(tc.key, tc.d)
	}
	wg.Wait()
	if successes != 1 || conflicts != 1 {
		t.Errorf("успехов=%d конфликтов=%d, хотим 1 и 1", successes, conflicts)
	}
	if j.Revision() != 1 {
		t.Errorf("ревизия = %d, хотим 1 (один успех)", j.Revision())
	}
}

func TestApply_EffectError_Reconciling(t *testing.T) {
	j := NewJournal()
	key := Key{OwnerScope: "tray", CommandType: "connection.start", TargetGeneration: 1}
	d := Fingerprint(map[string]any{})
	boom := errors.New("сбой эффекта")
	rec, err := j.Apply(key, d, 0, func() (map[string]any, error) { return nil, boom })
	if !errors.Is(err, boom) {
		t.Errorf("ожидался сбой эффекта, получено %v", err)
	}
	if rec.Status != StatusReconciling {
		t.Errorf("статус = %v, хотим Reconciling (результат неизвестен)", rec.Status)
	}
	// Повтор — конфликт (требует сверки), эффект вслепую не повторяется.
	calls := 0
	if _, err := j.Apply(key, d, 0, func() (map[string]any, error) { calls++; return nil, nil }); !errors.Is(err, ErrConflict) {
		t.Errorf("повтор = %v, хотим ErrConflict", err)
	}
	if calls != 0 {
		t.Errorf("повтор выполнил эффект (%d), хотим 0", calls)
	}
}

func TestOutbox_MonotonicRevision(t *testing.T) {
	j := NewJournal()
	for i, cmd := range []string{"a", "b", "c"} {
		key := Key{OwnerScope: "tray", CommandType: cmd, TargetGeneration: 1}
		d := Fingerprint(map[string]any{"i": i})
		if _, err := j.Apply(key, d, int64(i), func() (map[string]any, error) { return nil, nil }); err != nil {
			t.Fatalf("Apply %s: %v", cmd, err)
		}
	}
	out := j.Outbox()
	if len(out) != 3 {
		t.Fatalf("outbox = %d, хотим 3", len(out))
	}
	for i := 1; i < len(out); i++ {
		if out[i].Revision <= out[i-1].Revision {
			t.Errorf("ревизия outbox не монотонна: %d после %d", out[i].Revision, out[i-1].Revision)
		}
	}
}

func TestFingerprint_DeterministicAndOrderIndependent(t *testing.T) {
	p1 := map[string]any{"b": 2, "a": 1}
	p2 := map[string]any{"a": 1, "b": 2}
	if Fingerprint(p1) != Fingerprint(p2) {
		t.Error("отпечаток зависит от порядка ключей")
	}
	if Fingerprint(p1) == Fingerprint(map[string]any{"a": 1, "b": 3}) {
		t.Error("разные параметры дают одинаковый отпечаток")
	}
}
