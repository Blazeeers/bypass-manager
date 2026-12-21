package reachability

import "time"

// Класс ошибки — диагностика отдельно различает отмену пользователем,
// локальное исчерпание ресурсов, DNS, timeout, reset, refused, TLS,
// недоступность движка, отсутствие сети, запрет и неизвестную ошибку
// (план §3.2). Отмена, штатный EOF, локальный отказ авторизации, смена
// сети, перегрузка и локальная ошибка TLS рейтинг назначения НЕ ухудшают.
type ErrorClass string

const (
	ErrClassNone       ErrorClass = ""
	ErrClassCancel     ErrorClass = "cancel"      // отмена пользователем — не ухудшает
	ErrClassEOF        ErrorClass = "eof"         // штатный EOF — не ухудшает
	ErrClassLocalAuth  ErrorClass = "local_auth"  // локальный отказ авторизации — не ухудшает
	ErrClassNetwork    ErrorClass = "network"     // смена сети — не ухудшает
	ErrClassOverload   ErrorClass = "overload"    // локальная перегрузка — не ухудшает
	ErrClassLocalTLS   ErrorClass = "local_tls"   // локальная ошибка TLS — не ухудшает
	ErrClassDNS        ErrorClass = "dns"         // ошибка DNS — не доказывает фильтрацию
	ErrClassTimeout    ErrorClass = "timeout"     // тайм-аут
	ErrClassReset      ErrorClass = "reset"       // сброс соединения
	ErrClassRefused    ErrorClass = "refused"     // отказ порта
	ErrClassTLS        ErrorClass = "tls"         // ошибка TLS (удалённая)
	ErrClassEngineDown ErrorClass = "engine_down" // недоступность движка
	ErrClassNoNetwork  ErrorClass = "no_network"  // отсутствие сети
	ErrClassBlocked    ErrorClass = "blocked"     // явный запрет
	ErrClassUnknown    ErrorClass = "unknown"     // неизвестная ошибка
)

// HurtsRating — ухудшает ли класс ошибки рейтинг назначения. Отмена, EOF,
// локальная авторизация, смена сети, перегрузка и локальный TLS — нет.
func (c ErrorClass) HurtsRating() bool {
	switch c {
	case ErrClassNone, ErrClassCancel, ErrClassEOF, ErrClassLocalAuth,
		ErrClassNetwork, ErrClassOverload, ErrClassLocalTLS, ErrClassEngineDown, ErrClassNoNetwork:
		return false
	default:
		return true
	}
}

// Quality — качество доказательства пути.
type Quality int

const (
	QualityNone   Quality = iota
	QualityWeak           // слабое свидетельство (например, подтверждён CONNECT промежуточным прокси)
	QualityStrong         // ответы от конечного приложения
)

// PathEvidence — доказательства одного пути одного назначения. Счётчики
// успеха/отказа, EWMA задержки и разброса, метки времени. Будущее время в
// сохранённой записи считается недостоверным (проверяется при чтении).
type PathEvidence struct {
	Path       Path
	NodeID     string
	Generation int64
	Zapret     bool

	Successes  int
	Failures   int
	LastGood   time.Time // время последнего успеха (нулевое — не было)
	LastFail   time.Time // время последнего ухудшающего сбоя
	ExpiresAt  time.Time // TTL: до этого момента доказательство действительно
	RetryAfter time.Time // backoff: не пробовать раньше

	// EWMA качества (alpha=0.2, минимум 5 измерений за 5 минут).
	rttEWMA    float64
	jitterEWMA float64
	samples    int
	lastSample time.Time
	// доля сбоев соединений (отдельно от времени первого ответа).
	connAttempts int
	connFailures int
}

// RecordSuccess фиксирует успех пути в момент now. quality — качество
// свидетельства. rttMS — измеренная задержка (отрицательная — не измерена).
func (e *PathEvidence) RecordSuccess(now time.Time, quality Quality, rttMS float64) {
	e.Successes++
	e.LastGood = now
	e.ExpiresAt = now.Add(5 * time.Minute)
	if quality >= QualityStrong {
		e.connAttempts++ // успешная попытка соединения
	}
	if rttMS >= 0 {
		e.recordRTT(now, rttMS)
	}
}

// RecordFailure фиксирует ухудшающий сбой пути в момент now. Класс, не
// ухудшающий рейтинг, игнорируется.
func (e *PathEvidence) RecordFailure(now time.Time, class ErrorClass) {
	if !class.HurtsRating() {
		return
	}
	e.Failures++
	e.LastFail = now
	e.connAttempts++
	e.connFailures++
}

// recordRTT обновляет EWMA задержки и разброса (alpha=0.2).
func (e *PathEvidence) recordRTT(now time.Time, rttMS float64) {
	const alpha = 0.2
	if e.samples == 0 {
		e.rttEWMA = rttMS
		e.jitterEWMA = 0
	} else {
		diff := rttMS - e.rttEWMA
		if diff < 0 {
			diff = -diff
		}
		e.jitterEWMA = (1-alpha)*e.jitterEWMA + alpha*diff
		e.rttEWMA = (1-alpha)*e.rttEWMA + alpha*rttMS
	}
	e.samples++
	e.lastSample = now
}

// Fresh — действительно ли доказательство в момент now (не истекло и не из
// будущего).
func (e *PathEvidence) Fresh(now time.Time) bool {
	if e.LastGood.IsZero() {
		return false
	}
	if !e.ExpiresAt.IsZero() && now.After(e.ExpiresAt) {
		return false
	}
	return !now.Before(e.LastGood)
}

// Age — возраст последнего успеха (для Decision.EvidenceAge).
func (e *PathEvidence) Age(now time.Time) time.Duration {
	if e.LastGood.IsZero() {
		return 0
	}
	if now.Before(e.LastGood) {
		return 0
	}
	return now.Sub(e.LastGood)
}

// HasSamples — достаточно ли измерений для сравнения качества (минимум 5).
func (e *PathEvidence) HasSamples() bool { return e.samples >= 5 }

// Score — оценка в миллисекундах = средняя задержка + 2×разброс +
// 1000×доля неудачных попыток (план §3.3). Возвращает, ok=false если
// нет измерений.
func (e *PathEvidence) Score() (float64, bool) {
	if e.samples == 0 || e.connAttempts == 0 {
		return 0, false
	}
	failRatio := float64(e.connFailures) / float64(e.connAttempts)
	return e.rttEWMA + 2*e.jitterEWMA + 1000*failRatio, true
}

// Evidence — доказательства обоих путей одного назначения.
type Evidence struct {
	Direct PathEvidence
	Proxy  PathEvidence
}

// For возвращает доказательство указанного пути.
func (ev Evidence) For(p Path) *PathEvidence {
	if p == PathDirect {
		return &ev.Direct
	}
	return &ev.Proxy
}
