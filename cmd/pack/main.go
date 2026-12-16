// Command pack — артефакты выпуска (QR16): собирает пакет установки из
// готовых бинарников (манифест + контрольные суммы). Публичный релиз не
// создаётся: вызывающий указывает каталог назначения.
package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"

	"github.com/Blazeeers/bypass-manager/internal/buildinfo"
	"github.com/Blazeeers/bypass-manager/packaging"
)

func run(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("pack", flag.ContinueOnError)
	fs.SetOutput(stderr)
	src := fs.String("src", "bin", "каталог с готовыми бинарниками")
	out := fs.String("out", "dist", "каталог назначения артефактов")
	version := fs.String("version", "", "версия пакета (по умолчанию — версия сборки)")
	buildID := fs.String("build-id", "", "идентификатор сборки (по умолчанию — версия сборки)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	ver := *version
	if ver == "" {
		ver = buildinfo.Version()
	}
	bid := *buildID
	if bid == "" {
		bid = buildinfo.Version()
	}
	suffix := ""
	if runtime.GOOS == "windows" {
		suffix = ".exe"
	}
	programs := []string{"bypass-manager", "bypass-ctl", "bypass-updater"}
	files := map[string][]byte{}
	for _, name := range programs {
		data, err := os.ReadFile(filepath.Join(*src, name+suffix))
		if err != nil {
			fmt.Fprintf(stderr, "pack: бинарник %s не найден: %v\n", name, err)
			return 1
		}
		files[filepath.ToSlash("bin/"+name+suffix)] = data
	}
	if _, err := packaging.WritePackage(*out, ver, bid, files); err != nil {
		fmt.Fprintf(stderr, "pack: %v\n", err)
		return 1
	}
	fmt.Fprintf(stdout, "пакет собран: %s (версия %s)\n", *out, ver)
	return 0
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}
