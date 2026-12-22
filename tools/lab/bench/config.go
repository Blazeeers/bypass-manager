//go:build lab

package main

import "time"

// Внутренние реквизиты стенда (только loopback, не секреты).
const (
	socksUser = "lab"
	socksPass = "lab-pass"
	upUser    = "lab-up"
	upPass    = "lab-up-pass"
)

// Параметры сценариев плана §11 (полные длительности при scale=1).
const (
	browserRate        = 20
	browserSize        = 16 * 1024
	browserMaxInFlight = 64

	gameRate  = 120
	gameSize  = 256
	gameGrace = 500 * time.Millisecond

	videoBurstMs = 8000
	videoPauseMs = 2500
	videoRateBps = 512 * 1024
	videoChunk   = 16 * 1024
	videoWindow  = 8

	bulkBps    = 100_000_000 / 8 // 100 Мбит/с = 12.5e6 байт/с
	bulkChunk  = 64 * 1024
	bulkWindow = 32

	massRate        = 200
	massSize        = 64
	massMaxInFlight = 128

	throttlePhase1Ms = 40_000
	throttlePhase2Ms = 60_000
	throttleRate1    = 8 * 1024 * 1024 // 8 МиБ/с
	throttleRate2    = 1024            // 1024 байт/с
	throttleChunk    = 1024
	throttleWindow   = 16

	failoverRate        = 16
	failoverSize        = 2048
	failoverMaxInFlight = 512
	failoverPhase1Ms    = 30_000
	failoverPhase2Ms    = 90_000
	failoverRate1Bps    = 1 << 20 // 1 МиБ/с — фаза 1 выхода A
	failoverRate2Bps    = 8 << 10 // 8 КиБ/с — фаза 2 выхода A (замедление)

	longActiveMs = 30_000
	longPauseMs  = 2_000
	longRate     = 5
	longSize     = 16 * 1024

	// §6: смешанный TCP/UDP поток (варианты F/G, сценарий mixed) и пресет
	// длительностей §6. Пресет не меняет значения по умолчанию: без -steady
	// действуют плановые длительности §11 (idle 120 с, long 900 с).
	steadyIdleSec  = 600
	steadyMixedSec = 900
	steadyLongSec  = 3600

	mixedTCPRate        = 10
	mixedTCPSize        = 16 * 1024
	mixedTCPMaxInFlight = 32
	mixedUDPRate        = 60
	mixedUDPSize        = 256
)

// scenarioSpec — описание сценария для плана и отчёта.
type scenarioSpec struct {
	Name     string
	PlanSec  float64
	Optional bool
	DOnly    bool
	EOnly    bool
	FOnly    bool
	Load     string
}

var scenarioSpecs = []scenarioSpec{
	{Name: "idle", PlanSec: 120, Load: "120 с без трафика после прогрева"},
	{Name: "browser", PlanSec: 60, Load: "20 TCP/с × 16 КиБ"},
	{Name: "game", PlanSec: 60, Load: "120 UDP/с × 256 байт"},
	{Name: "video", PlanSec: 60, Load: "порции 8 с / пауза 2.5 с, 512 КиБ/с"},
	{Name: "bulk", PlanSec: 60, Load: "100 Мбит/с"},
	{Name: "massConnect", PlanSec: 30, Load: "200 новых TCP-соединений/с"},
	{Name: "throttle", PlanSec: 100, Load: "40 с × 8 МиБ/с, затем 60 с × 1024 байт/с (лимитер на приёмнике)"},
	{Name: "failover", PlanSec: 120, DOnly: true, Load: "16 TCP/с × 2 КиБ; выход A замедляется до 8 КиБ/с (фаза 2), переход на резерв B"},
	{Name: "long", PlanSec: 900, Optional: true, Load: "циклы Start/Stop: 30 с лёгкой нагрузки (5 TCP/с × 16 КиБ), Stop и очистка, 2 с паузы; F/G — непрерывная работа порциями mixed (60 с) с паузами 5 с (при -steady 3600 с)"},
	{Name: "lowrate", PlanSec: 330, EOnly: true, Load: "§4: выход A — малый RTT, 1 МиБ/с → 1024 Б/с (лимитер на сервере echo), выход B — RTT +60 мс, нормальная скорость; авто (следующая попытка через B), ручной A (маршрут сохранён + диагностика), простой/малый поток, восстановление, управляемые UDP-последовательности"},
	{Name: "mixed", PlanSec: 900, FOnly: true, Load: "§6: смешанный TCP/UDP через existing_proxy и реальный движок: 10 TCP/с × 16 КиБ + 60 UDP/с × 256 Б"},
}

func specByName(name string) (scenarioSpec, bool) {
	for _, s := range scenarioSpecs {
		if s.Name == name {
			return s, true
		}
	}
	return scenarioSpec{}, false
}

// scenarioDuration — длительность сценария при данном масштабе (не меньше 100 мс).
func scenarioDuration(spec scenarioSpec, scale float64) time.Duration {
	d := time.Duration(spec.PlanSec * scale * float64(time.Second))
	if d < 100*time.Millisecond {
		d = 100 * time.Millisecond
	}
	return d
}

// duration — фактическая длительность замера для этого запуска: плановая
// длительность × scale; пресет -steady подставляет длительности §6
// (idle 600 с, mixed 900 с, long 3600 с); -long-dur явно переопределяет long.
func (rc runConfig) duration(spec scenarioSpec) time.Duration {
	base := spec.PlanSec
	if rc.Steady {
		switch spec.Name {
		case "idle":
			base = steadyIdleSec
		case "mixed":
			base = steadyMixedSec
		case "long":
			base = steadyLongSec
		}
	}
	d := time.Duration(base * rc.Scale * float64(time.Second))
	if spec.Name == "long" && rc.LongDur > 0 {
		d = rc.LongDur
	}
	if d < 100*time.Millisecond {
		d = 100 * time.Millisecond
	}
	return d
}

// stateClass — класс трафика для классификатора качества (вариант C).
func stateClass(scenario string) string {
	switch scenario {
	case "bulk", "throttle", "long":
		return "bulk"
	case "video":
		return "video"
	case "game":
		return "realtime"
	default:
		return "general"
	}
}

// --- конфигурации helper-процессов ---

type echoConfig struct {
	TCPListeners int     `json:"tcpListeners"`
	Throttle     bool    `json:"throttle"`
	Phase1Ms     int64   `json:"phase1Ms"`
	Phase2Ms     int64   `json:"phase2Ms"`
	Rate1Bps     float64 `json:"rate1Bps"`
	Rate2Bps     float64 `json:"rate2Bps"`
	// Recover — после Phase1+Phase2 вернуть Rate1Bps (только новые сценарии;
	// failover не задаёт и остаётся в фазе 2 навсегда).
	Recover bool `json:"recover,omitempty"`
}

type echoReady struct {
	Ready bool     `json:"ready"`
	TCP   []string `json:"tcp"`
	UDP   string   `json:"udp"`
	Error string   `json:"error,omitempty"`
}

type echoStats struct {
	TotalBytes    int64    `json:"totalBytes"`
	PhaseBytes    [2]int64 `json:"phaseBytes"`
	ConnsAccepted int64    `json:"connsAccepted"`
	UDPPackets    int64    `json:"udpPackets"`
	Errors        int64    `json:"errors"`
}

type upstreamConfig struct {
	User       string            `json:"user"`
	Pass       string            `json:"pass"`
	RewriteTCP map[string]string `json:"rewriteTcp,omitempty"`
	RewriteUDP map[string]string `json:"rewriteUdp,omitempty"`
	ProbeTCP   []string          `json:"probeTcp,omitempty"`
	Throttle   bool              `json:"throttle,omitempty"`
	Phase1Ms   int64             `json:"phase1Ms,omitempty"`
	Phase2Ms   int64             `json:"phase2Ms,omitempty"`
	Rate1Bps   float64           `json:"rate1Bps,omitempty"`
	Rate2Bps   float64           `json:"rate2Bps,omitempty"`
	Recover    bool              `json:"recover,omitempty"`
	// ConnectDelayMs — задержка ответа на CONNECT (эмуляция большего RTT
	// выхода B; серверная сторона, только для lowrate).
	ConnectDelayMs int64 `json:"connectDelayMs,omitempty"`
}

type upstreamReady struct {
	Ready bool   `json:"ready"`
	Addr  string `json:"addr"`
	Error string `json:"error,omitempty"`
}

type genConfig struct {
	Scenario   string   `json:"scenario"`
	Variant    string   `json:"variant"`
	DurationMs int64    `json:"durationMs"`
	Seed       int64    `json:"seed"`
	SocksAddr  string   `json:"socksAddr,omitempty"`
	SocksUser  string   `json:"socksUser,omitempty"`
	SocksPass  string   `json:"socksPass,omitempty"`
	EchoTCP    []string `json:"echoTcp"`
	EchoUDP    string   `json:"echoUdp"`

	Rate        int   `json:"rate"`
	Size        int   `json:"size"`
	MaxInFlight int   `json:"maxInFlight"`
	RateBps     int64 `json:"rateBps"`
	ChunkSize   int   `json:"chunkSize"`
	Window      int   `json:"window"`

	BurstMs int64 `json:"burstMs"`
	PauseMs int64 `json:"pauseMs"`

	Phase1Ms int64 `json:"phase1Ms"`
	Phase2Ms int64 `json:"phase2Ms"`

	// MaxChunks — верхняя граница числа порций в потоковых сценариях.
	MaxChunks int `json:"maxChunks"`

	// lat — общий резервуар задержек для mixed (не сериализуется).
	lat *latRec
}
