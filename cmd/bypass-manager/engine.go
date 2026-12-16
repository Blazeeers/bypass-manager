package main

import (
	"flag"
	"fmt"
	"io"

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
	ownedFile := fs.String("owned-file", "", "путь маркера владельца (QR08)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *upstream == "" || *token == "" {
		fmt.Fprintln(stderr, "bypass-manager engine: укажите -upstream и -token")
		return 2
	}
	if _, err := engine.RunSignal(engine.Options{
		ListenAddr:   *listen,
		UpstreamAddr: *upstream,
		Generation:   *gen,
		Token:        *token,
		Version:      buildinfo.Version(),
		OwnedFile:    *ownedFile,
	}, stdout); err != nil {
		fmt.Fprintln(stderr, "bypass-manager engine:", err)
		return 1
	}
	return 0
}
