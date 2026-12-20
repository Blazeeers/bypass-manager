// Command pack-module — сборка пакета сервисного модуля (P5.1): каталог
// файлов → manifest.json (contracts/modules/v1) с digest/размером каждого
// файла и проверкой пределов состава (256 файлов, 256 МиБ). Воспроизводимое
// ядро рецептов сборки zapret2 и tg-ws-proxy: платформенные сценарии готовят
// входные файлы (бинарники, зависимости) и вызывают этот упаковщик.
//
// Пакет остаётся неподписанным: подпись index.json выполняется отдельно
// (testkit.ModulePublisher для тестов, ключ сборки для поставки) — здесь
// только манифест и состав, без ключей в коде.
//
// Использование:
//
//	pack-module -dir <каталог файлов> -id <id> -version <v> -kind service
//	            -entry <путь> [-os <ос>] [-arch <арх>] [-out <каталог>]
//	            [-provides a,b] [-requires a,b] [-conflicts a,b]
package main

import (
	"crypto/sha256"
	"encoding/hex"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"

	mod "github.com/Blazeeers/bypass-manager/contracts/modules/v1"
)

func run(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("pack-module", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dir := fs.String("dir", "", "каталог с файлами пакета (рекурсивно)")
	id := fs.String("id", "", "идентификатор модуля")
	version := fs.String("version", "", "версия major.minor.patch")
	kind := fs.String("kind", mod.KindService, "тип модуля: service или oneshot")
	entry := fs.String("entry", "", "путь точки входа относительно -dir")
	targetOS := fs.String("os", runtime.GOOS, "целевая ОС пакета")
	arch := fs.String("arch", runtime.GOARCH, "целевая архитектура пакета")
	out := fs.String("out", "", "каталог назначения (по умолчанию <dir>)")
	provides := fs.String("provides", "", "предоставляемые возможности (через запятую)")
	requires := fs.String("requires", "", "требуемые возможности (через запятую)")
	conflicts := fs.String("conflicts", "", "конфликтующие возможности (через запятую)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *dir == "" || *id == "" || *version == "" || *entry == "" {
		fmt.Fprintln(stderr, "pack-module: нужны -dir, -id, -version, -entry")
		return 2
	}
	if *kind != mod.KindService && *kind != mod.KindOneshot {
		fmt.Fprintf(stderr, "pack-module: неизвестный kind %q\n", *kind)
		return 2
	}
	files, err := collect(*dir)
	if err != nil {
		fmt.Fprintf(stderr, "pack-module: %v\n", err)
		return 1
	}
	entryPath := filepath.ToSlash(*entry)
	found := false
	for _, f := range files {
		if f.Path == entryPath {
			found = true
			break
		}
	}
	if !found {
		fmt.Fprintf(stderr, "pack-module: точка входа %q отсутствует в каталоге\n", entryPath)
		return 1
	}
	m := mod.Manifest{
		Schema: mod.SchemaVersion, ID: *id, Version: *version, Kind: *kind,
		OS: *targetOS, Arch: *arch, HostAPI: mod.APIRange{Min: 1, Max: 1},
		ModuleAPI: 1, Entry: entryPath,
		Provides: splitList(*provides), Requires: splitList(*requires), Conflicts: splitList(*conflicts),
		Files: files,
	}
	// Валидация схемы v1 (пределы состава, пути, digest) — до записи.
	if err := m.Validate(); err != nil {
		fmt.Fprintf(stderr, "pack-module: манифест не прошёл проверку: %v\n", err)
		return 1
	}
	outDir := *out
	if outDir == "" {
		outDir = *dir
	}
	if err := writePackage(*dir, outDir, m); err != nil {
		fmt.Fprintf(stderr, "pack-module: %v\n", err)
		return 1
	}
	fmt.Fprintf(stdout, "пакет собран: %s (id %s, версия %s, файлов %d)\n", outDir, m.ID, m.Version, len(m.Files))
	return 0
}

// collect — относительные пути всех обычных файлов каталога (сортировка).
func collect(dir string) ([]mod.FileEntry, error) {
	var paths []string
	err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		paths = append(paths, filepath.ToSlash(rel))
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Strings(paths)
	out := make([]mod.FileEntry, 0, len(paths))
	for _, rel := range paths {
		data, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(rel)))
		if err != nil {
			return nil, err
		}
		sum := sha256.Sum256(data)
		out = append(out, mod.FileEntry{
			Path: rel, SHA256: hex.EncodeToString(sum[:]), Size: int64(len(data)),
		})
	}
	return out, nil
}

// writePackage — копирует файлы в каталог назначения и пишет manifest.json.
func writePackage(srcDir, outDir string, m mod.Manifest) error {
	for _, f := range m.Files {
		src := filepath.Join(srcDir, filepath.FromSlash(f.Path))
		dst := filepath.Join(outDir, filepath.FromSlash(f.Path))
		if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
			return err
		}
		data, err := os.ReadFile(src)
		if err != nil {
			return err
		}
		if err := os.WriteFile(dst, data, 0o700); err != nil {
			return err
		}
	}
	raw, err := m.Encode()
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(outDir, "manifest.json"), raw, 0o600)
}

func splitList(s string) []string {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	var out []string
	for _, part := range strings.Split(s, ",") {
		if t := strings.TrimSpace(part); t != "" {
			out = append(out, t)
		}
	}
	return out
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}
