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
	wintun := fs.String("wintun", "", "путь к wintun.dll (AMD64) для комплекта Windows; по умолчанию <src>/wintun.dll")
	wintunLicense := fs.String("wintun-license", "third_party/wintun/LICENSE.txt", "путь к LICENSE.txt wintun (включается в комплект рядом с DLL)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	wintunPath := *wintun
	if wintunPath == "" {
		wintunPath = filepath.Join(*src, "wintun.dll")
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
	// W2: wintun.dll (сторонний TUN-драйвер, MIT-лицензия prebuilt) кладётся в
	// комплект рядом с бинарником хэлпера — loadWintunExeDir грузит его из
	// каталога исполняемого файла. Только Windows; DLL готовится заранее
	// (скачан + сверен по sha256), в Git не коммитится (вход сборки, как и
	// бинарники в bin/).
	if runtime.GOOS == "windows" {
		wintunData, err := os.ReadFile(wintunPath)
		if err != nil {
			fmt.Fprintf(stderr, "pack: wintun.dll не найден (%s): %v\n", wintunPath, err)
			return 1
		}
		files[filepath.ToSlash("bin/wintun.dll")] = wintunData
		// Лицензия WireGuard (Prebuilt Binaries License) — атрибуция при
		// распространении (п.3.c: не снимать уведомления); кладётся в комплект.
		licData, err := os.ReadFile(*wintunLicense)
		if err != nil {
			fmt.Fprintf(stderr, "pack: лицензия wintun не найдена (%s): %v\n", *wintunLicense, err)
			return 1
		}
		files[filepath.ToSlash("bin/wintun.LICENSE.txt")] = licData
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
