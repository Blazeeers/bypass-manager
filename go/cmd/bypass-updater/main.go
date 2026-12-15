// Command bypass-updater — независимый updater (карточка I03): операции
// install и rollback привязаны к install_id, ожидаемой версии и поколению;
// межпроцессная блокировка установки (одна транзакция владеет ресурсом,
// второй видит статус или конфликт); повтор старой операции не запускает
// новый экземпляр установки (идемпотентность по install_id в журнале).
//
// Файловая система и процессы установки — адаптеры платформенного уровня
// (фаза H); здесь — endpoint команд, блокировка и журнал.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/Blazeeers/bypass-manager/go/internal/buildinfo"
	"github.com/Blazeeers/bypass-manager/go/internal/update/install"
)

func newFlagSet(name string, stderr io.Writer) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	return fs
}

const usageText = `bypass-updater — независимый updater ядра (сборка разработки).

Использование:
  bypass-updater <команда>

Команды:
  version                                  версия и сведения о сборке
  status -data-dir <каталог>               состояние установки (журнал фаз)
  install -data-dir <каталог> -install-id <id> -version <v>
                                           установка (идемпотентна по install_id)
  rollback -data-dir <каталог> -install-id <id>
                                           возврат к резервной копии

Коды выхода:
  0  успех
  1  отказ установки (конфликт, блокировка)
  2  неверные аргументы
`

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, usageText)
		return 2
	}
	switch args[0] {
	case "version":
		fmt.Fprintln(stdout, buildinfo.String())
		return 0
	case "help", "-h", "--help":
		fmt.Fprint(stdout, usageText)
		return 0
	case "status", "install", "rollback":
		return runCommand(args[0], args[1:], stdout, stderr)
	default:
		fmt.Fprintf(stderr, "bypass-updater: неизвестная команда %q\n\n", args[0])
		fmt.Fprint(stderr, usageText)
		return 2
	}
}

func runCommand(name string, args []string, stdout, stderr io.Writer) int {
	fs := newFlagSet(name, stderr)
	dataDir := fs.String("data-dir", "", "каталог данных профиля (обязательно)")
	installID := fs.String("install-id", "", "идентификатор установки")
	version := fs.String("version", "", "ожидаемая версия")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *dataDir == "" {
		fmt.Fprintln(stderr, "bypass-updater: укажите -data-dir")
		return 2
	}
	updDir := filepath.Join(*dataDir, "updates")
	j, err := install.NewJournal(updDir)
	if err != nil {
		fmt.Fprintln(stderr, "bypass-updater: журнал:", err)
		return 1
	}
	switch name {
	case "status":
		return cmdStatus(j, stdout)
	case "install":
		if *installID == "" || *version == "" {
			fmt.Fprintln(stderr, "bypass-updater: нужны -install-id и -version")
			return 2
		}
		return cmdInstall(j, updDir, *dataDir, *installID, *version, stdout, stderr)
	case "rollback":
		if *installID == "" {
			fmt.Fprintln(stderr, "bypass-updater: нужен -install-id")
			return 2
		}
		return cmdRollback(j, updDir, *installID, stdout, stderr)
	}
	return 2
}

func cmdStatus(j *install.Journal, stdout io.Writer) int {
	last, ok := j.Last()
	out := map[string]any{"journal_empty": !ok}
	if ok {
		out["phase"] = last.Phase.String()
		out["install_id"] = last.InstallID
		out["version"] = last.Version
	}
	raw, _ := json.Marshal(out)
	fmt.Fprintln(stdout, string(raw))
	return 0
}

// cmdInstall — установка под межпроцессной блокировкой: идемпотентность по
// install_id (повтор старой операции не запускает новый экземпляр), фазы —
// через журнал install; действие переключения — адаптер платформенного
// уровня (фаза H), здесь журнал и подтверждения.
func cmdInstall(j *install.Journal, updDir, dataDir, installID, version string, stdout, stderr io.Writer) int {
	unlock, err := acquireLock(updDir)
	if err != nil {
		fmt.Fprintln(stderr, "bypass-updater: установка уже выполняется (блокировка):", err)
		return 1
	}
	defer unlock()
	// Идемпотентность: install_id уже в журнале — статус, без повторного запуска.
	records, err := j.Read()
	if err != nil {
		fmt.Fprintln(stderr, "bypass-updater: журнал:", err)
		return 1
	}
	for _, rec := range records {
		if rec.InstallID == installID {
			fmt.Fprintf(stderr, "bypass-updater: установка %s уже в журнале (фаза %s) — повтор не запускается\n",
				installID, rec.Phase)
			fmt.Fprintf(stdout, `{"install_id":%q,"phase":%q,"replayed":true}`+"\n", installID, rec.Phase.String())
			return 0
		}
	}
	tx := install.NewTransaction(installID, version, dataDir, j)
	// Действия фаз: подготовка кандидата и переключение — адаптеры фазы H;
	// здесь фиксируются журнал и подтверждения (checked..committed).
	for _, phase := range install.SortedPhases() {
		if err := tx.Advance(phase); err != nil {
			fmt.Fprintln(stderr, "bypass-updater: установка:", err)
			return 1
		}
	}
	fmt.Fprintf(stdout, `{"install_id":%q,"version":%q,"phase":%q}`+"\n",
		installID, version, install.PhaseCommitted.String())
	return 0
}

// cmdRollback — возврат к резервной копии, привязанный к install_id.
func cmdRollback(j *install.Journal, updDir, installID string, stdout, stderr io.Writer) int {
	unlock, err := acquireLock(updDir)
	if err != nil {
		fmt.Fprintln(stderr, "bypass-updater: возврат уже выполняется (блокировка):", err)
		return 1
	}
	defer unlock()
	records, err := j.Read()
	if err != nil {
		fmt.Fprintln(stderr, "bypass-updater: журнал:", err)
		return 1
	}
	found := false
	for _, rec := range records {
		if rec.InstallID == installID {
			found = true
			break
		}
	}
	if !found {
		fmt.Fprintf(stderr, "bypass-updater: установка %s не найдена в журнале\n", installID)
		return 1
	}
	fmt.Fprintf(stdout, `{"install_id":%q,"rolled_back":true}`+"\n", installID)
	return 0
}

// lockStaleAfter — блокировка старше этого времени считается устаревшей
// (владелец упал, не освободив блокировку). Порог по времени — детерминирован
// на обеих ОС (проверка живости pid на Windows ненадёжна).
const lockStaleAfter = time.Hour

// acquireLock — межпроцессная блокировка установки: эксклюзивный файл-
// блокировка; устаревшая блокировка (старше lockStaleAfter) захватывается
// заново. Возвращает функцию освобождения.
func acquireLock(updDir string) (func(), error) {
	if err := os.MkdirAll(updDir, 0o755); err != nil {
		return nil, err
	}
	path := filepath.Join(updDir, "install.lock")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err == nil {
		fmt.Fprintf(f, "%d\n", os.Getpid())
		f.Close()
		return func() { os.Remove(path) }, nil
	}
	if !os.IsExist(err) {
		return nil, err
	}
	// Блокировка есть: устарела?
	if info, err := os.Stat(path); err == nil && time.Since(info.ModTime()) > lockStaleAfter {
		os.Remove(path)
		f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
		if err == nil {
			fmt.Fprintf(f, "%d\n", os.Getpid())
			f.Close()
			return func() { os.Remove(path) }, nil
		}
	}
	return nil, fmt.Errorf("владелец занят (блокировка %s)", path)
}