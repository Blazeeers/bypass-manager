package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/Blazeeers/bypass-manager/internal/buildinfo"
	"github.com/Blazeeers/bypass-manager/internal/engine"
)

// runEngine — исполнительная роль сеанса (QR07): запускается демоном
// (доверенный путь — сам бинарник комплекта, фиксированная роль), не для
// ручного вызова. Готовность подтверждается кадром Ready в stdout.
func runEngine(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("engine", flag.ContinueOnError)
	fs.SetOutput(stderr)
	listen := fs.String("listen", "127.0.0.1:0", "адрес прослушивания исполнителя")
	upstream := fs.String("upstream", "", "адрес узла (обязательно)")
	gen := fs.Int64("gen", 0, "поколение сеанса")
	token := fs.String("token", "", "токен цепочки (обязательно)")
	private := fs.Bool("config-stdin", false, "прочитать параметры сеанса из stdin")
	ownedFile := fs.String("owned-file", "", "путь маркера владельца (QR08)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	statsKey := ""
	if *private {
		cfg, ok := readEngineInput(os.Stdin)
		if !ok || *token != "" || *upstream != "" {
			fmt.Fprintln(stderr, "invalid private engine input")
			return 2
		}
		*token, *upstream = cfg.Token, cfg.Upstream
		statsKey = cfg.StatsKey
	}
	if *upstream == "" || *token == "" {
		fmt.Fprintln(stderr, "bypass-manager engine: укажите -upstream и -token")
		return 2
	}
	if _, err := engine.RunSignal(engine.Options{
		ListenAddr:   *listen,
		UpstreamAddr: *upstream,
		Generation:   *gen,
		Token:        *token, StatsKey: statsKey,
		Version:   buildinfo.Version(),
		OwnedFile: *ownedFile,
	}, stdout); err != nil {
		fmt.Fprintln(stderr, "bypass-manager engine:", err)
		return 1
	}
	return 0
}

type engineInput struct{ Token, Upstream, StatsKey string }

func readEngineInput(r io.Reader) (engineInput, bool) {
	var cfg engineInput
	b, err := io.ReadAll(io.LimitReader(r, 8193))
	if err != nil || len(b) > 8192 || json.Unmarshal(b, &cfg) != nil || cfg.Token == "" || cfg.Upstream == "" {
		return engineInput{}, false
	}
	return cfg, true
}
