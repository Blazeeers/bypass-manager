// Package quality — пассивное измерение качества каналов, классификатор
// деградации и рейтинг узлов (план §6–§7).
//
// Пакет чистый (только stdlib, без сети/диска/ОС): содержимое соединений он
// не видит и не хранит — только длины, времена и ключи наблюдения. Время
// передаётся параметром now или берётся из функции часов NewTracker, поэтому
// все сценарии детерминированы и проверяются с fake clock.
package quality

// Direction — направление передачи данных.
type Direction uint8

const (
	DirDownload Direction = iota
	DirUpload
)

func (d Direction) String() string {
	switch d {
	case DirDownload:
		return "download"
	case DirUpload:
		return "upload"
	default:
		return "unknown"
	}
}

// TrafficClass — класс трафика (план §7, таблица «Классы трафика и оценка»).
// Класс задаёт профиль или каталог; при отсутствии класса применяется general.
type TrafficClass string

const (
	ClassRealtime TrafficClass = "realtime"
	ClassVoice    TrafficClass = "voice"
	ClassVideo    TrafficClass = "video"
	ClassBulk     TrafficClass = "bulk"
	ClassGeneral  TrafficClass = "general"
)

// Penalty — веса штрафов метрик для класса трафика. Меньший штраф лучше.
type Penalty struct {
	WeightRTT     float64
	WeightJitter  float64
	WeightLoss    float64
	WeightGoodput float64
	WeightErrors  float64
}

// penaltyTable — веса классов данными, а не switch в логике расчёта (§7).
var penaltyTable = map[TrafficClass]Penalty{
	ClassRealtime: {WeightRTT: 35, WeightJitter: 25, WeightLoss: 30, WeightGoodput: 0, WeightErrors: 10},
	ClassVoice:    {WeightRTT: 20, WeightJitter: 35, WeightLoss: 35, WeightGoodput: 0, WeightErrors: 10},
	ClassVideo:    {WeightRTT: 5, WeightJitter: 10, WeightLoss: 10, WeightGoodput: 60, WeightErrors: 15},
	ClassBulk:     {WeightRTT: 5, WeightJitter: 0, WeightLoss: 5, WeightGoodput: 75, WeightErrors: 15},
	ClassGeneral:  {WeightRTT: 30, WeightJitter: 10, WeightLoss: 10, WeightGoodput: 30, WeightErrors: 20},
}

// PenaltyFor возвращает веса класса; неизвестный класс трактуется как general.
func PenaltyFor(class TrafficClass) Penalty {
	if p, ok := penaltyTable[class]; ok {
		return p
	}
	return penaltyTable[ClassGeneral]
}

// Масштабы нормировки метрик к 0–1 (план §7).
const (
	ScaleRTTMS      = 300.0 // мс RTT до цели
	ScaleJitterMS   = 80.0  // мс jitter
	ScaleLoss       = 0.05  // 5% измеренных потерь
	ScaleOpenErrors = 0.20  // 20% неудачных соединений/открытий
)

// ClassMinGoodput — согласованный минимальный уровень полезной скорости
// класса, байт/с. Стартовые значения для холодного старта без истории и для
// проверки достаточности альтернативы (§6 п.5); профиль может их уточнить
// через ClassifierConfig.ColdStartMinGoodput. Данные, не switch.
var ClassMinGoodput = map[TrafficClass]float64{
	ClassRealtime: 8 * 1024,
	ClassVoice:    4 * 1024,
	ClassVideo:    32 * 1024,
	ClassBulk:     64 * 1024,
	ClassGeneral:  16 * 1024,
}

// MinProfileGoodput — минимальный уровень профиля для класса (0 — не задан).
func MinProfileGoodput(class TrafficClass) float64 {
	if v, ok := ClassMinGoodput[class]; ok {
		return v
	}
	return ClassMinGoodput[ClassGeneral]
}

// Key — ключ наблюдения (§6): сеть, ревизия политики, scope правила,
// протокол, семейство адресов, канонический хост/IP, порт, путь, узел и
// поколение стратегии. Структура сравнима; разные ключи не смешиваются.
type Key struct {
	NetworkID          string
	PolicyRevision     string
	RuleScope          string
	Protocol           string // "tcp" / "udp"
	Family             string // "ipv4" / "ipv6"
	Host               string // канонический хост или IP
	Port               int
	Path               string
	NodeID             NodeID
	StrategyGeneration int64
}

// NodeID — идентификатор узла из каталога.
type NodeID string

// Metric — значение метрики с явным признаком измерения. Нулевое значение
// недействительно: отсутствие измерения никогда не читается как 0 мс или 0%.
type Metric struct {
	Valid bool
	Value float64
}

// Measured создаёт измеренное значение метрики.
func Measured(v float64) Metric { return Metric{Valid: true, Value: v} }

// Metrics — набор метрик одного назначения и типа пробы для Score/Rank.
// Неизмеренная метрика — нулевой Metric (Valid=false) и исключается из
// числителя и знаменателя взвешенной суммы.
type Metrics struct {
	RTTMS        Metric // RTT до цели (не до VPN)
	JitterMS     Metric
	Loss         Metric // доля 0..1
	Goodput      Metric // полезные байты/с устойчивого участка
	OpenErrors   Metric // доля ошибок открытия 0..1
	RTTBeforeVPN Metric // RTT до VPN: НЕ до цели, Score его игнорирует
}

// metricSetKey — множество измеренных метрик, участвующих в сравнении.
// RTTBeforeVPN намеренно не входит: он не сопоставим с RTT до цели.
func metricSetKey(m Metrics) uint8 {
	var mask uint8
	if m.RTTMS.Valid {
		mask |= 1 << 0
	}
	if m.JitterMS.Valid {
		mask |= 1 << 1
	}
	if m.Loss.Valid {
		mask |= 1 << 2
	}
	if m.Goodput.Valid {
		mask |= 1 << 3
	}
	if m.OpenErrors.Valid {
		mask |= 1 << 4
	}
	return mask
}
