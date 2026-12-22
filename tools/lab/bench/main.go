//go:build lab

// Command bench — локальный нагрузочный стенд автоматики (план §11).
//
// Запуск: go run -tags lab ./tools/lab/bench [флаги].
// Три тракта для одного генератора и приёмника:
//
//	A — нативный прямой путь (TCP/UDP эхо), без relay;
//	B — flowproxy.Server с фиксированным Decide (один разрешённый выход);
//	C — то же, что B, плюс пассивная аналитика quality.Tracker/Classifier
//	    (OnEvent + снимки Flows() по таймеру; активных проб нет);
//	D — реальная AdaptiveSession.PlanFlow с двумя независимыми приёмниками,
//	    управляемым замедлением выхода A и резервом alt-b (флаг -variants).
//
// Генератор, echo-приёмник и локальная заглушка служебного SOCKS5-входа
// работают в отдельных процессах (перезапуск самого бинарника с ролью
// echo/upstream/gen), поэтому в CPU/RSS измеряемого процесса не входят.
package main

import (
	"encoding/base64"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"runtime"
	"strings"
	"time"
)

func main() {
	if len(os.Args) >= 3 {
		switch os.Args[1] {
		case "echo":
			os.Exit(runEchoHelper(os.Args[2]))
		case "upstream":
			os.Exit(runUpstreamHelper(os.Args[2]))
		case "gen":
			os.Exit(runGenHelper(os.Args[2]))
		case "udpresp":
			os.Exit(runUDPRespHelper(os.Args[2]))
		}
	}
	os.Exit(runBench())
}

func encodeCfg(v any) string {
	b, _ := json.Marshal(v)
	return base64.StdEncoding.EncodeToString(b)
}

func decodeCfg(s string, v any) error {
	b, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}

// parseVariants разбирает список трактов A,B,C,D без дублей и возвращает
// их в каноническом порядке.
func parseVariants(arg string) ([]string, error) {
	want := map[string]bool{}
	for _, name := range strings.Split(arg, ",") {
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		switch name {
		case "A", "B", "C", "D", "E", "F", "G":
		default:
			return nil, fmt.Errorf("неизвестный вариант %q (допустимы A,B,C,D,E,F,G)", name)
		}
		if want[name] {
			return nil, fmt.Errorf("вариант %q указан дважды", name)
		}
		want[name] = true
	}
	if len(want) == 0 {
		return nil, fmt.Errorf("не выбрано ни одного варианта")
	}
	var out []string
	for _, v := range []string{"A", "B", "C", "D", "E", "F", "G"} {
		if want[v] {
			out = append(out, v)
		}
	}
	return out, nil
}

func selectScenarios(arg string, withLong, withD bool, withEArg ...bool) ([]string, error) {
	withE := len(withEArg) > 0 && withEArg[0]
	withF := len(withEArg) > 1 && withEArg[1]
	// F/G — только existing_proxy с реальным движком: допустимы лишь
	// idle/mixed/long; остальные сценарии для них не выполняются (measureF
	// не должен молча гонять mixed под чужим именем/планом).
	fOnly := withF && !withD && !withE
	want := map[string]bool{}
	all := arg == "" || arg == "all"
	if all {
		for _, s := range scenarioSpecs {
			if s.Optional && !withLong {
				continue
			}
			if s.DOnly && !withD {
				continue
			}
			if s.EOnly && !withE {
				continue
			}
			if s.FOnly && !withF {
				continue
			}
			if fOnly && !fScenarioAllowed(s.Name) {
				continue
			}
			want[s.Name] = true
		}
	}
	if !all {
		for _, name := range strings.Split(arg, ",") {
			name = strings.TrimSpace(name)
			if name == "" {
				continue
			}
			spec, ok := specByName(name)
			if !ok {
				return nil, fmt.Errorf("неизвестный сценарий %q", name)
			}
			if spec.Optional && !withLong {
				return nil, fmt.Errorf("сценарий %q включается флагом -long", name)
			}
			if spec.DOnly && !withD {
				return nil, fmt.Errorf("сценарий %q доступен только с вариантом D (-variants ...D...)", name)
			}
			if spec.EOnly && !withE {
				return nil, fmt.Errorf("сценарий %q доступен только с вариантом E (-variants E)", name)
			}
			if spec.FOnly && !withF {
				return nil, fmt.Errorf("сценарий %q доступен только с вариантом F или G (-variants F,G) и реальным движком", name)
			}
			if fOnly && !fScenarioAllowed(name) {
				return nil, fmt.Errorf("сценарий %q не поддерживается вариантами F/G: допустимы только idle, mixed, long", name)
			}
			want[name] = true
		}
	}
	var out []string
	for _, s := range scenarioSpecs {
		if want[s.Name] {
			out = append(out, s.Name)
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("не выбрано ни одного сценария")
	}
	return out, nil
}

func runBench() int {
	fs := flag.NewFlagSet("bench", flag.ContinueOnError)
	scale := fs.Float64("scale", 1.0, "масштаб длительностей сценариев (1 = полные длительности плана §11)")
	repeats := fs.Int("repeats", 3, "число повторов каждого сценария (порядок A/B/C ротируется)")
	warmup := fs.Duration("warmup", 10*time.Second, "прогрев перед каждым замером (результаты прогрева отбрасываются)")
	seed := fs.Int64("seed", 20261221, "seed генератора и резервуарной выборки")
	long := fs.Bool("long", false, "включить сценарий long (15 мин при scale=1, по умолчанию выключен)")
	scenarios := fs.String("scenarios", "all", "сценарии через запятую (idle,browser,game,video,bulk,massConnect,throttle,failover,mixed,long) или all; для F/G допустимы только idle,mixed,long")
	variants := fs.String("variants", "A,B,C", "тракты через запятую (A,B,C,D,E,F,G); failover только с D, lowrate только с E отдельно; F/G — existing_proxy с реальным движком, только сценарии idle/mixed/long и отдельно от D/E")
	outPath := fs.String("out", "./load-lab-results.json", "куда писать JSON (сырые повторы + агрегат)")
	mdPath := fs.String("md", "docs/progress/automation-lab-results.md", "куда писать Markdown-отчёт")
	steady := fs.Bool("steady", false, "пресет §6: idle 600 с, mixed 900 с, long 3600 с (включает long; не меняет значения по умолчанию без флага)")
	longDur := fs.Duration("long-dur", 0, "переопределить длительность сценария long (например 3600s; 0 = из плана/пресета)")
	rest := fs.Duration("rest", 60*time.Second, "§6: длина периода покоя и окна сравнения начало/конец для F/G")
	sample := fs.Duration("sample", 5*time.Second, "§6: интервал сэмплинга ресурсов для F/G")
	engine := fs.String("engine", "xray", "§6: реальный движок для F/G: xray | sing-box | auto")
	engineBin := fs.String("engine-bin", "", "§6: путь к бинарнику движка (по умолчанию поиск xray/sing-box в bypass-manager\\bin, BM_COMPONENTS, PATH)")
	if err := fs.Parse(os.Args[1:]); err != nil {
		return 2
	}
	vars, err := parseVariants(*variants)
	if err != nil {
		fmt.Fprintln(os.Stderr, "bench:", err)
		return 2
	}
	withD, withE, withF := false, false, false
	for _, v := range vars {
		if v == "D" {
			withD = true
		}
		if v == "E" {
			withE = true
		}
		if v == "F" || v == "G" {
			withF = true
		}
	}
	if withF && (withD || withE) {
		fmt.Fprintln(os.Stderr, "bench: варианты F/G (existing_proxy с реальным движком) запускаются отдельно от D и E")
		return 2
	}
	withLong := *long || *steady
	names, err := selectScenarios(*scenarios, withLong, withD, withE, withF)
	if err != nil {
		fmt.Fprintln(os.Stderr, "bench:", err)
		return 2
	}
	if withE && (len(vars) != 1 || len(names) != 1 || names[0] != "lowrate") {
		fmt.Fprintln(os.Stderr, "bench: вариант E запускается только отдельно: -variants E -scenarios lowrate")
		return 2
	}
	if *rest <= 0 {
		fmt.Fprintln(os.Stderr, "bench: rest должен быть > 0")
		return 2
	}
	if *sample < 200*time.Millisecond {
		fmt.Fprintln(os.Stderr, "bench: sample должен быть >= 200ms")
		return 2
	}
	if *longDur < 0 {
		fmt.Fprintln(os.Stderr, "bench: long-dur должен быть >= 0")
		return 2
	}
	switch *engine {
	case "xray", "sing-box", "auto":
	default:
		fmt.Fprintln(os.Stderr, "bench: engine должен быть xray, sing-box или auto")
		return 2
	}
	if *scale <= 0 || *scale > 5 {
		fmt.Fprintln(os.Stderr, "bench: scale должен быть в (0, 5]")
		return 2
	}
	if *repeats < 1 {
		fmt.Fprintln(os.Stderr, "bench: repeats должен быть >= 1")
		return 2
	}
	if *warmup < 0 {
		fmt.Fprintln(os.Stderr, "bench: warmup должен быть >= 0")
		return 2
	}
	cmdline := "go run -tags lab ./tools/lab/bench " + strings.Join(os.Args[1:], " ")
	rc := runConfig{
		Scale: *scale, Repeats: *repeats, Warmup: *warmup, Seed: *seed, Long: withLong, Variants: vars,
		Scenarios: names, Out: *outPath, MD: *mdPath, Command: strings.TrimSpace(cmdline),
		GoVersion: runtime.Version(), OS: runtime.GOOS + "/" + runtime.GOARCH, NumCPU: runtime.NumCPU(),
		StartedAt: time.Now(), Steady: *steady, LongDur: *longDur, Rest: *rest, Sample: *sample,
		Engine: *engine, EngineBin: *engineBin,
	}
	fmt.Printf("bench: go=%s os=%s cpu=%d scale=%g repeats=%d warmup=%s seed=%d variants=%v scenarios=%v steady=%v rest=%s sample=%s engine=%s\n", rc.GoVersion, rc.OS, rc.NumCPU, rc.Scale, rc.Repeats, rc.Warmup, rc.Seed, vars, names, rc.Steady, rc.Rest, rc.Sample, rc.Engine)
	report, err := runAll(rc, func(msg string) {
		fmt.Printf("[%s] %s\n", time.Now().Format("15:04:05"), msg)
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, "bench: ошибка:", err)
		return 1
	}
	if err := writeOutputs(rc, report); err != nil {
		fmt.Fprintln(os.Stderr, "bench: запись результатов:", err)
		return 1
	}
	fmt.Printf("bench: готово за %s; JSON: %s; MD: %s\n", time.Since(rc.StartedAt).Round(time.Second), rc.Out, rc.MD)
	return 0
}
