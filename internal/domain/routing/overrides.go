package routing

// Override — запись оверрайда домена (QWEN-BYPASS-PLAN §3.5).
type Override struct {
	Domain string
	Path   Path
	Source Source
	AtMS   int64
	Server string
}

// Layers — все слои маршрутных решений. Effective: сильнейший слой
// побеждает — user > escalation/zapret_off > audit.
type Layers struct {
	User       map[string]Path
	Audit      []Override
	Escalation []Override
	ZapretOff  []Override
}

// Effective — эффективная карта домен → путь: слои накладываются по
// возрастанию силы; внутри слоя более поздняя запись сильнее.
func (l Layers) Effective() map[string]Path {
	out := map[string]Path{}
	for _, o := range l.Audit {
		out[o.Domain] = o.Path
	}
	for _, o := range l.Escalation {
		out[o.Domain] = o.Path
	}
	for _, o := range l.ZapretOff {
		out[o.Domain] = o.Path
	}
	for domain, path := range l.User {
		out[domain] = path
	}
	return out
}

// VerdictFor resolves the strongest matching override for a target using the
// same precedence as Effective (user > zapret_off > escalation > audit), with
// exact or parent-suffix domain matching. Last matching entry within a layer wins.
func (l Layers) VerdictFor(target string) (Path, Source) {
	return layerVerdictFor(l, target)
}

// EnableServiceProxy — включить проксирование доменов сервиса от имени
// источника (запись в слое источника; service — справочно, домены
// приходят явно). Идемпотентно: повторный вызов заменяет записи тех же
// доменов, дубликаты не плодятся.
func EnableServiceProxy(l Layers, service string, source Source, domains []string, nowMS int64) Layers {
	if source == SourceUser {
		user := make(map[string]Path, len(l.User)+len(domains))
		for domain, path := range l.User {
			user[domain] = path
		}
		for _, domain := range domains {
			user[domain] = PathProxy
		}
		l.User = user
		return l
	}
	layer := &l.Audit
	switch source {
	case SourceEscalation:
		layer = &l.Escalation
	case SourceZapretOff:
		layer = &l.ZapretOff
	}
	*layer = replaceInLayer(*layer, source, domains, PathProxy, nowMS)
	return l
}

// replaceInLayer — заменить записи доменов в слое (дедуп по домену).
func replaceInLayer(layer []Override, source Source, domains []string, path Path, nowMS int64) []Override {
	skip := map[string]bool{}
	for _, domain := range domains {
		skip[domain] = true
	}
	out := make([]Override, 0, len(layer)+len(domains))
	for _, o := range layer {
		if !skip[o.Domain] {
			out = append(out, o)
		}
	}
	for _, domain := range domains {
		out = append(out, Override{Domain: domain, Path: path, Source: source, AtMS: nowMS})
	}
	return out
}

// RemoveBySource — удалить все записи заданного источника (для user —
// очистить карту).
func RemoveBySource(l Layers, source Source) Layers {
	switch source {
	case SourceUser:
		l.User = nil
	case SourceAudit:
		l.Audit = filterSource(l.Audit, source)
	case SourceEscalation:
		l.Escalation = filterSource(l.Escalation, source)
	case SourceZapretOff:
		l.ZapretOff = filterSource(l.ZapretOff, source)
	}
	return l
}

func filterSource(list []Override, source Source) []Override {
	out := make([]Override, 0, len(list))
	for _, o := range list {
		if o.Source != source {
			out = append(out, o)
		}
	}
	return out
}
