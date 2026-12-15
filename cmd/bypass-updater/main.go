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
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/buildinfo"
	"github.com/Blazeeers/bypass-manager/internal/transport"
	"github.com/Blazeeers/bypass-manager/internal/update/install"
	"github.com/Blazeeers/bypass-manager/internal/update/verify"
)

// maxPackageBytes — предел размера пакета (метаданные установщика).
const maxPackageBytes = 64 << 20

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
  status [-simulate] -data-dir <каталог>               состояние установки (журнал фаз)
  install -data-dir <каталог> -install-id <id> -version <v>
                                           только с -simulate, запись в тестовый журнал
  rollback -data-dir <каталог> -install-id <id>
                                           только с -simulate, проверка записи без отката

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
	simulate := fs.Bool("simulate", false, "изолированная проверка журнала без установки")
	metaPath := fs.String("meta", "", "путь к подписанным метаданным пакета (проверка до установки)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *dataDir == "" {
		fmt.Fprintln(stderr, "bypass-updater: укажите -data-dir")
		return 2
	}
	updDir := filepath.Join(*dataDir, "updates")
	if name != "status" {
		if !regexp.MustCompile(`^[\pL0-9_-][\pL0-9._-]{0,127}$`).MatchString(*installID) || !filepath.IsLocal(*installID) || (name == "install" && *version == "") {
			fmt.Fprintln(stderr, "нужны корректный -install-id и для установки -version")
			return 2
		}
		if !*simulate {
			fmt.Fprintln(stderr, "смена бинарника не реализована, доступен только -simulate")
			return 1
		}
	}
	// Проверка доверия до любых изменений (Q4-U02): отказ оставляет
	// рабочую версию и резерв неизменными.
	if name == "install" && *metaPath != "" {
		if err := verifyPackageMeta(*dataDir, *metaPath); err != nil {
			fmt.Fprintln(stderr, "bypass-updater: метаданные не доверены:", err)
			return 1
		}
	}
	if *simulate {
		updDir = filepath.Join(*dataDir, "updates-simulation")
	}
	j, err := install.NewJournal(updDir)
	if err != nil {
		fmt.Fprintln(stderr, "bypass-updater: журнал:", err)
		return 1
	}
	switch name {
	case "status":
		return cmdStatus(j, stdout, stderr, *simulate)
	case "install":
		if *installID == "" || *version == "" {
			fmt.Fprintln(stderr, "bypass-updater: нужны -install-id и -version")
			return 2
		}
		return cmdInstall(j, updDir, filepath.Join(updDir, "confirmations"), *installID, *version, stdout, stderr)
	case "rollback":
		if *installID == "" {
			fmt.Fprintln(stderr, "bypass-updater: нужен -install-id")
			return 2
		}
		return cmdRollback(j, updDir, *installID, stdout, stderr)
	}
	return 2
}

func cmdStatus(j *install.Journal, stdout, stderr io.Writer, simulate bool) int {
	records, err := j.Read()
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	ok := len(records) > 0
	out := map[string]any{"journal_empty": !ok, "simulation": simulate}
	if ok {
		last := records[len(records)-1]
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
	for i := len(records) - 1; i >= 0; i-- {
		rec := records[i]
		if rec.InstallID == installID {
			if rec.Version != version {
				fmt.Fprintln(stderr, "конфликт версии")
				return 1
			}
			fmt.Fprintf(stderr, "bypass-updater: установка %s уже в журнале (фаза %s) — повтор не запускается\n",
				installID, rec.Phase)
			json.NewEncoder(stdout).Encode(map[string]any{"simulation": true, "install_id": installID, "phase": rec.Phase.String(), "replayed": true})
			if rec.Phase != install.PhaseCommitted {
				return 1
			}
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
	json.NewEncoder(stdout).Encode(map[string]any{"simulation": true, "install_id": installID, "phase": install.PhaseCommitted.String(), "version": version})
	return 0
}

// cmdRollback — только с -simulate, проверка записи без отката, привязанный к install_id.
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
	fmt.Fprintf(stdout, `{"simulation":true,"install_id":%q,"rolled_back":false,"record_found":true}`+"\n", installID)
	return 0
}

// Блокировку освобождает ОС при завершении владельца.
func acquireLock(updDir string) (func(), error) {
	l := transport.NewProfileLock(updDir)
	if err := l.Acquire(); err != nil {
		return nil, err
	}
	return l.Release, nil
}

// verifyPackageMeta — проверка подписанных метаданных пакета до установки
// (Q4-U02): доверенный корень <data-dir>/updates/root.json
// (keyID → base64 публичного ключа), подпись, срок действия, nonce,
// размер и пути. Любой отказ — ошибка до записи в журнал.
func verifyPackageMeta(dataDir, metaPath string) error {
	rootRaw, err := os.ReadFile(filepath.Join(dataDir, "updates", "root.json"))
	if err != nil {
		return fmt.Errorf("доверенный корень: %w", err)
	}
	var rootMap map[string]string
	if err := json.Unmarshal(rootRaw, &rootMap); err != nil {
		return fmt.Errorf("доверенный корень: %w", err)
	}
	roots := verify.RootSet{}
	for keyID, encoded := range rootMap {
		pub, err := base64.StdEncoding.DecodeString(encoded)
		if err != nil {
			return fmt.Errorf("корень: ключ %q: %w", keyID, err)
		}
		roots[keyID] = ed25519.PublicKey(pub)
	}
	raw, err := os.ReadFile(metaPath)
	if err != nil {
		return err
	}
	_, err = verify.Verify(roots, raw, time.Now().Unix(), "", maxPackageBytes)
	return err
}
