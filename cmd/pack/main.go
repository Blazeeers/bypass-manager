// Command pack — артефакты выпуска (QR16, M15): собирает пакет установки из
// готовых бинарников (манифест + контрольные суммы). Поддерживаются комплекты
// (M15.1): core-only, minimal-linux, desktop-windows, expanded, headless —
// каждый комплект задаёт состав; невыбранные бинарники, DLL и файлы данных в
// комплект не входят. Публичный релиз не создаётся: вызывающий указывает
// каталог назначения.
package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sort"

	"github.com/Blazeeers/bypass-manager/internal/buildinfo"
	"github.com/Blazeeers/bypass-manager/packaging"
)

// kitSpec — состав комплекта (M15.1): программы из src, внешние файлы
// (движки) и wintun.dll. TargetOS — целевая ОС комплекта: сборка на другой
// ОС отклоняется явно (неподдерживаемая конфигурация).
type kitSpec struct {
	Name     string
	Programs []string
	External []string // пути внешних бинарников движков относительно src
	Wintun   bool
	TargetOS string // "" — любая ОС хоста
}

var kits = []kitSpec{
	{Name: "core-only", Programs: []string{"bypass-manager", "bypass-ctl", "bypass-updater"}},
	{Name: "minimal-linux", Programs: []string{"bypass-manager", "bypass-ctl", "bypass-updater"},
		External: []string{"xray"}, TargetOS: "linux"},
	{Name: "desktop-windows", Programs: []string{"bypass-manager", "bypass-ctl", "bypass-updater"},
		External: []string{"xray"}, Wintun: true, TargetOS: "windows"},
	{Name: "expanded", Programs: []string{"bypass-manager", "bypass-ctl", "bypass-updater"},
		External: []string{"xray", "sing-box"}},
	{Name: "headless", Programs: []string{"bypass-manager", "bypass-ctl", "bypass-updater"},
		External: []string{"xray"}, TargetOS: "linux"},
}

func findKit(name string) (kitSpec, bool) {
	for _, k := range kits {
		if k.Name == name {
			return k, true
		}
	}
	return kitSpec{}, false
}

// kitNames — имена комплектов для справки (отсортированно).
func kitNames() []string {
	names := make([]string, 0, len(kits))
	for _, k := range kits {
		names = append(names, k.Name)
	}
	sort.Strings(names)
	return names
}

func run(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("pack", flag.ContinueOnError)
	fs.SetOutput(stderr)
	src := fs.String("src", "bin", "каталог с готовыми бинарниками")
	out := fs.String("out", "dist", "каталог назначения артефактов")
	version := fs.String("version", "", "версия пакета (по умолчанию — версия сборки)")
	buildID := fs.String("build-id", "", "идентификатор сборки (по умолчанию — версия сборки)")
	kit := fs.String("kit", "", "комплект: "+joinNames(kitNames())+" (по умолчанию — все программы + wintun на Windows)")
	engine := fs.String("engine", "", "headless: xray или sing-box")
	appGuard := fs.Bool("with-appguard", false, "добавить отдельный фильтр приложения Windows amd64")
	importer := fs.Bool("with-import", false, "добавить bypass-import")
	wintun := fs.String("wintun", "", "путь к wintun.dll (AMD64) для комплекта Windows; по умолчанию <src>/wintun.dll")
	wintunLicense := fs.String("wintun-license", "third_party/wintun/LICENSE.txt", "путь к LICENSE.txt wintun (включается в комплект рядом с DLL)")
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

	// Состав комплекта (M15.1): программы, внешние движки, wintun.
	programs := []string{"bypass-manager", "bypass-ctl", "bypass-updater"}
	var external []string
	wanted := false
	if *kit != "" {
		k, ok := findKit(*kit)
		if !ok {
			fmt.Fprintf(stderr, "pack: неизвестный комплект %q; доступно: %s\n", *kit, joinNames(kitNames()))
			return 2
		}
		// Неподдерживаемая конфигурация отклоняется явно до записи.
		if k.TargetOS != "" && k.TargetOS != runtime.GOOS {
			fmt.Fprintf(stderr, "pack: комплект %q предназначен для %s; сборка выполняется на %s\n", k.Name, k.TargetOS, runtime.GOOS)
			return 1
		}
		programs = k.Programs
		external = k.External
		wanted = k.Wintun
	} else {
		wanted = runtime.GOOS == "windows"
	}

	if *engine != "" {
		if *kit != "headless" || (*engine != "xray" && *engine != "sing-box") {
			fmt.Fprintln(stderr, "-engine requires headless and xray or sing-box")
			return 2
		}
		external = []string{*engine}
	}
	if *appGuard {
		if runtime.GOOS != "windows" || runtime.GOARCH != "amd64" || (*kit != "desktop-windows" && *kit != "expanded") {
			fmt.Fprintln(stderr, "appguard requires desktop-windows or expanded on windows/amd64")
			return 2
		}
		programs = append(append([]string(nil), programs...), "bypass-appguard")
	}
	if *importer {
		if *kit == "core-only" || *kit == "minimal-linux" {
			fmt.Fprintln(stderr, "import excluded from minimal kits")
			return 2
		}
		programs = append(append([]string(nil), programs...), "bypass-import")
	}
	suffix := ""
	if runtime.GOOS == "windows" {
		suffix = ".exe"
	}
	files := map[string][]byte{}
	for _, name := range programs {
		data, err := os.ReadFile(filepath.Join(*src, name+suffix))
		if err != nil {
			fmt.Fprintf(stderr, "pack: бинарник %s не найден: %v\n", name, err)
			return 1
		}
		files[filepath.ToSlash("bin/"+name+suffix)] = data
	}
	// Внешние бинарники движков (xray/sing-box): готовятся заранее
	// (tools/lab/get-components.ps1); отсутствие — явный отказ.
	for _, name := range external {
		data, err := os.ReadFile(filepath.Join(*src, name+suffix))
		if err != nil {
			fmt.Fprintf(stderr, "pack: движок %s не найден в %s (загрузите через tools/lab/get-components.ps1): %v\n", name, *src, err)
			return 1
		}
		files[filepath.ToSlash("bin/"+name+suffix)] = data
	}
	// W2: wintun.dll (сторонний TUN-драйвер, MIT-лицензия prebuilt) кладётся в
	// комплект рядом с бинарником хэлпера — loadWintunExeDir грузит его из
	// каталога исполняемого файла. Только Windows и только где комплект его
	// предусматривает; DLL готовится заранее (скачан + сверен по sha256),
	// в Git не коммитится (вход сборки, как и бинарники в bin/).
	if wanted && runtime.GOOS == "windows" {
		wintunPath := *wintun
		if wintunPath == "" {
			wintunPath = filepath.Join(*src, "wintun.dll")
		}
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
	fmt.Fprintf(stdout, "пакет собран: %s (версия %s, комплект %q)\n", *out, ver, kitName(*kit))
	return 0
}

func kitName(kit string) string {
	if kit == "" {
		return "default"
	}
	return kit
}

func joinNames(names []string) string {
	out := ""
	for i, n := range names {
		if i > 0 {
			out += ", "
		}
		out += n
	}
	return out
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}
