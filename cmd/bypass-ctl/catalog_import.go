package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"time"
)

// runCatalogCmd — подкоманды каталога сервисов (service_catalog.import):
// import и rollback. Без подкоманды сохраняется прежний смысл `catalog`
// (обновление каталога узлов через catalog.update).
func runCatalogCmd(args []string, stdout, stderr io.Writer) int {
	if len(args) > 0 && (args[0] == "import" || args[0] == "rollback") {
		return runCatalogVerified(args[0], args[1:], stdout, stderr)
	}
	return runCatalog(args, stdout, stderr)
}

func runCatalogVerified(action string, args []string, stdout, stderr io.Writer) int {
	dataDir, timeout, params, code := parseCatalogImportArgs(action, args, stderr)
	if code != exitOK {
		return code
	}
	return callMethod(dataDir, timeout, "service_catalog.import", params, stdout, stderr)
}

// parseCatalogImportArgs разбирает `catalog import|rollback` в параметры
// service_catalog.import. Пакет передаётся только локальным файлом (не
// аргументом командной строки); для rollback файл не нужен и запрещён.
func parseCatalogImportArgs(action string, args []string, stderr io.Writer) (string, time.Duration, map[string]any, int) {
	fs := flag.NewFlagSet("catalog "+action, flag.ContinueOnError)
	fs.SetOutput(stderr)
	dataDir := fs.String("data-dir", "", "каталог данных профиля (обязательно)")
	timeout := fs.Duration("timeout", 10*time.Second, "предел на чтение/запись")
	opID := fs.String("operation-id", "", "ключ операции (обязательно)")
	expectedRev := fs.Int("expected-rev", -1, "ожидаемая ревизия конфигурации (необязательно)")
	var file *string
	if action == "import" {
		file = fs.String("file", "", "локальный JSON-файл подписанного пакета (обязательно)")
	}
	if err := fs.Parse(args); err != nil || fs.NArg() != 0 || *dataDir == "" || *opID == "" {
		fmt.Fprintf(stderr, "bypass-ctl catalog %s: укажите -data-dir и -operation-id%s\n", action, importFileHint(action))
		return "", 0, nil, exitArgs
	}
	if action == "import" && *file == "" {
		fmt.Fprintln(stderr, "bypass-ctl catalog import: укажите -file")
		return "", 0, nil, exitArgs
	}
	params := map[string]any{"operation_id": *opID, "action": action}
	if *expectedRev >= 0 {
		params["expected_config_rev"] = json.Number(fmt.Sprint(*expectedRev))
	}
	if action == "import" {
		pkg, perr := readJSONObjectFile(*file)
		if perr != "" {
			fmt.Fprintf(stderr, "bypass-ctl catalog import: %s\n", perr)
			return "", 0, nil, exitArgs
		}
		params["package"] = pkg
	}
	return *dataDir, *timeout, params, exitOK
}

func importFileHint(action string) string {
	if action == "import" {
		return " и -file"
	}
	return ""
}
