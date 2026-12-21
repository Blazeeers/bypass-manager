package automation

import (
	"bytes"
	"encoding/json"
	"sort"
	"strings"
)

// automationKeys — допустимые ключи входного/хранимого объекта automation.
// reset_overrides разрешён только на входе Parse/ApplyPatch и не хранится.
var automationKeys = map[string]bool{
	"version":         true,
	"preset":          true,
	"default_path":    true,
	"overrides":       true,
	"budget":          true,
	"pool":            true,
	"capture":         true,
	"custom":          true,
	"reset_overrides": true,
}

// Parse — строгая валидация объекта automation из settings.get/patch или
// state.Data. Неизвестные ключи, неверные типы и недопустимые значения
// отклоняются (errors.Is(err, ErrInvalid)). Отсутствующие поля получают
// дефолты Defaults(); version по умолчанию 1. reset_overrides проверяется
// как bool и в нормализованный Settings не попадает.
func Parse(data map[string]any) (Settings, error) {
	s := Defaults()
	if data == nil {
		return s, nil
	}
	for _, k := range sortedStringKeys(data) {
		if !automationKeys[k] {
			return Settings{}, invalidf("automation: неизвестный ключ %q", k)
		}
	}
	if raw, ok := data["version"]; ok {
		n, err := parseInt(raw, "automation.version")
		if err != nil {
			return Settings{}, err
		}
		s.Version = n
	}
	if raw, ok := data["preset"]; ok {
		p, err := parsePreset(raw)
		if err != nil {
			return Settings{}, err
		}
		s.Preset = p
	}
	if raw, ok := data["default_path"]; ok {
		p, err := parsePath(raw)
		if err != nil {
			return Settings{}, err
		}
		s.DefaultPath = p
	}
	if raw, ok := data["overrides"]; ok {
		ov, err := parseOverrides(raw)
		if err != nil {
			return Settings{}, err
		}
		s.Overrides = ov
	}
	if raw, ok := data["budget"]; ok {
		b, err := parseBudget(raw)
		if err != nil {
			return Settings{}, err
		}
		s.Budget = b
	}
	if raw, ok := data["pool"]; ok {
		pool, err := parsePool(raw)
		if err != nil {
			return Settings{}, err
		}
		s.Pool = pool
	}
	if raw, ok := data["capture"]; ok {
		c, err := parseCapture(raw)
		if err != nil {
			return Settings{}, err
		}
		s.Capture = c
	}
	if raw, ok := data["custom"]; ok {
		b, ok := raw.(bool)
		if !ok {
			return Settings{}, invalidf("automation.custom: требуется bool")
		}
		s.Custom = b
	} else {
		// Признак custom по умолчанию следует из наличия явных overrides.
		s.Custom = len(s.Overrides) > 0
	}
	if raw, ok := data["reset_overrides"]; ok {
		if _, ok := raw.(bool); !ok {
			return Settings{}, invalidf("automation.reset_overrides: требуется bool")
		}
	}
	if err := s.Validate(); err != nil {
		return Settings{}, err
	}
	return s, nil
}

// Validate — проверка нормализованных настроек. Для zero-value Settings
// возвращает ошибку версии; проверяет preset/path/budget/capture, пул и все
// overrides (типы и допустимые значения).
func (s Settings) Validate() error {
	if s.Version != Version {
		return invalidf("automation.version: поддерживается только %d, получено %d", Version, s.Version)
	}
	if !validPreset(s.Preset) {
		return invalidf("automation.preset: %q вне manual/profile/automatic", s.Preset)
	}
	if !validPath(s.DefaultPath) {
		return invalidf("automation.default_path: %q вне direct/proxy/block", s.DefaultPath)
	}
	if !validBudget(s.Budget) {
		return invalidf("automation.budget: %q вне passive/economy/balanced/extended", s.Budget)
	}
	if !validCapture(s.Capture) {
		return invalidf("automation.capture: %q вне existing/system_proxy/tun", s.Capture)
	}
	if err := validatePool(s.Pool); err != nil {
		return err
	}
	keys := make([]Switch, 0, len(s.Overrides))
	for sw := range s.Overrides {
		keys = append(keys, sw)
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i] < keys[j] })
	for _, sw := range keys {
		if err := validateSwitchValue(sw, s.Overrides[sw]); err != nil {
			return err
		}
	}
	return nil
}

// ApplyPatch применяет патч automation (поля верхнего уровня объекта
// automation; отсутствующие поля сохраняют старые значения) и возвращает
// новый Settings, не мутируя s.
//
// Правила:
//   - reset_overrides=true очищает прежние overrides и recompute custom=false;
//     сочетать reset_overrides=true с overrides в одном патче — ErrConflict;
//   - without reset_overrides прежние overrides сохраняются при смене preset,
//     а preset-запреты всё равно побеждают в Effective (смотри reason);
//   - overrides в патче заменяют словарь целиком;
//   - preset manual/profile и явный override, включающий запрещённое
//     preset-ом действие (manual: любое авто-действие; profile: только
//     глобальный override вместо правила профиля), — ErrConflict;
//   - custom вычисляется как len(overrides) > 0 (явное поле custom только
//     проверяется на bool).
func (s Settings) ApplyPatch(patch map[string]any) (Settings, error) {
	if err := s.Validate(); err != nil {
		return Settings{}, err
	}
	if patch == nil {
		patch = map[string]any{}
	}
	for _, k := range sortedStringKeys(patch) {
		if !automationKeys[k] {
			return Settings{}, invalidf("automation: неизвестный ключ %q", k)
		}
	}
	out := s
	out.Overrides = cloneSwitches(s.Overrides)
	out.Pool = Pool{Allow: append([]string{}, s.Pool.Allow...), MaxReady: s.Pool.MaxReady}

	reset := false
	if raw, ok := patch["reset_overrides"]; ok {
		b, ok := raw.(bool)
		if !ok {
			return Settings{}, invalidf("automation.reset_overrides: требуется bool")
		}
		reset = b
	}
	if reset {
		if _, ok := patch["overrides"]; ok {
			return Settings{}, conflictf("reset_overrides=true нельзя сочетать с overrides в одном патче")
		}
	}
	if raw, ok := patch["version"]; ok {
		n, err := parseInt(raw, "automation.version")
		if err != nil {
			return Settings{}, err
		}
		out.Version = n
	}
	if raw, ok := patch["preset"]; ok {
		p, err := parsePreset(raw)
		if err != nil {
			return Settings{}, err
		}
		out.Preset = p
	}
	if raw, ok := patch["default_path"]; ok {
		p, err := parsePath(raw)
		if err != nil {
			return Settings{}, err
		}
		out.DefaultPath = p
	}
	if raw, ok := patch["budget"]; ok {
		b, err := parseBudget(raw)
		if err != nil {
			return Settings{}, err
		}
		out.Budget = b
	}
	if raw, ok := patch["capture"]; ok {
		c, err := parseCapture(raw)
		if err != nil {
			return Settings{}, err
		}
		out.Capture = c
	}
	if raw, ok := patch["pool"]; ok {
		pool, err := parsePool(raw)
		if err != nil {
			return Settings{}, err
		}
		out.Pool = pool
	}
	if raw, ok := patch["custom"]; ok {
		if _, ok := raw.(bool); !ok {
			return Settings{}, invalidf("automation.custom: требуется bool")
		}
	}
	overridesPatched := false
	if raw, ok := patch["overrides"]; ok {
		ov, err := parseOverrides(raw)
		if err != nil {
			return Settings{}, err
		}
		out.Overrides = ov
		overridesPatched = true
	}
	if reset {
		out.Overrides = Switches{}
	}
	// Конфликт проверяется только для явно переданных в этом патче overrides:
	// старые overrides, сохранённые при смене preset без reset_overrides,
	// остаются и разбираются в Effective (запрет preset сильнее).
	if overridesPatched {
		if err := checkOverrideConflict(out.Preset, out.Overrides); err != nil {
			return Settings{}, err
		}
	}
	out.Custom = len(out.Overrides) > 0
	if err := out.Validate(); err != nil {
		return Settings{}, err
	}
	return out, nil
}

// checkOverrideConflict — запрет явного глобального override, который
// пытается включить действие, запрещённое preset manual/profile.
func checkOverrideConflict(preset Preset, ov Switches) error {
	for _, sw := range sortedSwitches(ov) {
		sp, ok := switchByName[sw]
		if !ok {
			continue
		}
		v := ov[sw]
		if preset == PresetManual && sp.manualLocked && !valuesEqual(v, sp.valueFor(preset)) {
			return conflictf("overrides.%s=%v противоречит preset manual: автоматическое действие запрещено", sw, v)
		}
		if preset == PresetProfile && sp.profileLocked && !valuesEqual(v, sp.valueFor(preset)) {
			return conflictf("overrides.%s=%v противоречит preset profile: требуется явное правило профиля", sw, v)
		}
	}
	return nil
}

// ToMap — каноническое представление для хранения/JSON. Ключа
// reset_overrides здесь нет; overrides всегда объект, allow всегда список.
func (s Settings) ToMap() map[string]any {
	ov := make(map[string]any, len(s.Overrides))
	for sw, v := range s.Overrides {
		ov[string(sw)] = v
	}
	allow := make([]string, len(s.Pool.Allow))
	copy(allow, s.Pool.Allow)
	return map[string]any{
		"version":      s.Version,
		"preset":       string(s.Preset),
		"default_path": string(s.DefaultPath),
		"overrides":    ov,
		"budget":       string(s.Budget),
		"pool": map[string]any{
			"allow":     allow,
			"max_ready": s.Pool.MaxReady,
		},
		"capture": string(s.Capture),
		"custom":  s.Custom,
	}
}

// MarshalJSON — сериализация в канонический объект automation.
func (s Settings) MarshalJSON() ([]byte, error) {
	return json.Marshal(s.ToMap())
}

// UnmarshalJSON — строгий разбор JSON через Parse (числа через
// json.Number, неизвестные ключи и неверные типы — ошибка).
func (s *Settings) UnmarshalJSON(data []byte) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var obj map[string]any
	if err := dec.Decode(&obj); err != nil {
		return invalidf("automation: некорректный JSON: %v", err)
	}
	parsed, err := Parse(obj)
	if err != nil {
		return err
	}
	*s = parsed
	return nil
}

func cloneSwitches(src Switches) Switches {
	out := make(Switches, len(src))
	for k, v := range src {
		out[k] = v
	}
	return out
}

func parsePreset(v any) (Preset, error) {
	s, ok := v.(string)
	if !ok {
		return "", invalidf("automation.preset: требуется строка")
	}
	p := Preset(s)
	if !validPreset(p) {
		return "", invalidf("automation.preset: %q вне manual/profile/automatic", s)
	}
	return p, nil
}

func parsePath(v any) (Path, error) {
	s, ok := v.(string)
	if !ok {
		return "", invalidf("automation.default_path: требуется строка")
	}
	p := Path(s)
	if !validPath(p) {
		return "", invalidf("automation.default_path: %q вне direct/proxy/block", s)
	}
	return p, nil
}

func parseBudget(v any) (Budget, error) {
	s, ok := v.(string)
	if !ok {
		return "", invalidf("automation.budget: требуется строка")
	}
	b := Budget(s)
	if !validBudget(b) {
		return "", invalidf("automation.budget: %q вне passive/economy/balanced/extended", s)
	}
	return b, nil
}

func parseCapture(v any) (Capture, error) {
	s, ok := v.(string)
	if !ok {
		return "", invalidf("automation.capture: требуется строка")
	}
	c := Capture(s)
	if !validCapture(c) {
		return "", invalidf("automation.capture: %q вне existing/system_proxy/tun", s)
	}
	return c, nil
}

func parseOverrides(v any) (Switches, error) {
	var raw map[string]any
	switch m := v.(type) {
	case map[string]any:
		raw = m
	case Switches:
		raw = make(map[string]any, len(m))
		for k, val := range m {
			raw[string(k)] = val
		}
	case map[Switch]any:
		raw = make(map[string]any, len(m))
		for k, val := range m {
			raw[string(k)] = val
		}
	default:
		return nil, invalidf("automation.overrides: требуется объект")
	}
	out := make(Switches, len(raw))
	for _, k := range sortedStringKeys(raw) {
		sw := Switch(k)
		if err := validateSwitchValue(sw, raw[k]); err != nil {
			return nil, err
		}
		out[sw] = raw[k]
	}
	return out, nil
}

func parsePool(v any) (Pool, error) {
	obj, ok := v.(map[string]any)
	if !ok {
		return Pool{}, invalidf("automation.pool: требуется объект")
	}
	for _, k := range sortedStringKeys(obj) {
		if k != "allow" && k != "max_ready" {
			return Pool{}, invalidf("automation.pool: неизвестный ключ %q", k)
		}
	}
	pool := Pool{Allow: []string{}, MaxReady: DefaultPoolMaxReady}
	if raw, ok := obj["allow"]; ok {
		list, err := parseStringList(raw, "automation.pool.allow")
		if err != nil {
			return Pool{}, err
		}
		pool.Allow = list
	}
	if raw, ok := obj["max_ready"]; ok {
		n, err := parseInt(raw, "automation.pool.max_ready")
		if err != nil {
			return Pool{}, err
		}
		pool.MaxReady = n
	}
	if err := validatePool(pool); err != nil {
		return Pool{}, err
	}
	return pool, nil
}

func parseStringList(v any, field string) ([]string, error) {
	var items []any
	switch l := v.(type) {
	case []any:
		items = l
	case []string:
		items = make([]any, len(l))
		for i, s := range l {
			items[i] = s
		}
	default:
		return nil, invalidf("%s: требуется список строк", field)
	}
	out := make([]string, 0, len(items))
	for i, it := range items {
		s, ok := it.(string)
		if !ok {
			return nil, invalidf("%s[%d]: требуется строка", field, i)
		}
		out = append(out, s)
	}
	return out, nil
}

func validatePool(p Pool) error {
	if p.MaxReady < 1 || p.MaxReady > MaxPoolMaxReady {
		return invalidf("automation.pool.max_ready: требуется целое 1..%d, получено %d", MaxPoolMaxReady, p.MaxReady)
	}
	seen := make(map[string]bool, len(p.Allow))
	for i, id := range p.Allow {
		if strings.TrimSpace(id) == "" {
			return invalidf("automation.pool.allow[%d]: пустой идентификатор узла", i)
		}
		if id != strings.TrimSpace(id) {
			return invalidf("automation.pool.allow[%d]: пробелы по краям идентификатора", i)
		}
		if seen[id] {
			return invalidf("automation.pool.allow[%d]: дубликат узла %q", i, id)
		}
		seen[id] = true
	}
	return nil
}

func parseInt(v any, field string) (int, error) {
	n, ok := toInt(v)
	if !ok {
		return 0, invalidf("%s: требуется целое", field)
	}
	return n, nil
}

// toInt — целое из форм state.Data/IPC/JSON (int, int64, float64-целое,
// json.Number). Дробные и строки отклоняются.
func toInt(v any) (int, bool) {
	switch n := v.(type) {
	case int:
		return n, true
	case int32:
		return int(n), true
	case int64:
		return int(n), true
	case float64:
		if n != float64(int64(n)) {
			return 0, false
		}
		return int(n), true
	case json.Number:
		i, err := n.Int64()
		if err != nil {
			return 0, false
		}
		return int(i), true
	}
	return 0, false
}

func sortedStringKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func sortedSwitches(m Switches) []Switch {
	keys := make([]Switch, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i] < keys[j] })
	return keys
}
