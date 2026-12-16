package kit

// R02/R03: единый координатор установки и отката комплекта — общий путь для
// IPC демона и CLI обновлятора. Журнал намерения до эффекта, идемпотентность
// по operation_id, отпечаток намерения (тот же ID с другим намерением —
// конфликт), сверка диска с журналом при незавершённой операции, резерв с
// проверкой состава и хэшей до переключения, копирование с сохранением прав,
// межпроцессная блокировка (один писатель на каталог updates).

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/transport"
)

// Типизированные причины отказа координатора (вызывающая сторона маппит в коды
// контракта: OPERATION_CONFLICT, BUSY, OUTCOME_UNKNOWN и др.).
var (
	ErrOperationConflict = errors.New("operation_conflict")
	ErrBusy              = errors.New("busy")
	ErrOutcomeUnknown    = errors.New("outcome_unknown")
)

type txPhase string

const (
	txIntent     txPhase = "intent"
	txCommitted  txPhase = "committed"
	txFailed     txPhase = "failed"
	txRolledBack txPhase = "rolled_back"
)

// txRecord — запись журнала транзакций (JSONL, одна строка — одна фаза).
type txRecord struct {
	OpID         string            `json:"op_id"`
	ReleaseID    string            `json:"release_id,omitempty"`
	Version      string            `json:"version,omitempty"`
	Intent       string            `json:"intent,omitempty"`
	Phase        txPhase           `json:"phase"`
	KitDir       string            `json:"kit_dir,omitempty"`
	BackupHashes map[string]string `json:"backup_hashes,omitempty"`
	Hashes       map[string]string `json:"hashes,omitempty"`
	Error        string            `json:"error,omitempty"`
	At           int64             `json:"at"`
}

// Coordinator — координатор установки/отката в каталоге updates (журнал
// transaction.jsonl, резерв backup/, блокировка daemon.lock).
type Coordinator struct {
	dir       string
	backupDir string
	goos      string
	now       func() int64
	lock      *transport.ProfileLock
}

// NewCoordinator — координатор в каталоге dir (например <dataDir>/updates).
func NewCoordinator(dir, goos string) *Coordinator {
	return &Coordinator{
		dir:       dir,
		backupDir: filepath.Join(dir, "backup"),
		goos:      goos,
		now:       func() int64 { return time.Now().Unix() },
		lock:      transport.NewProfileLock(dir),
	}
}

func (c *Coordinator) journalPath() string { return filepath.Join(c.dir, "transaction.jsonl") }

func (c *Coordinator) readJournal() ([]txRecord, error) {
	raw, err := os.ReadFile(c.journalPath())
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var records []txRecord
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var rec txRecord
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			return nil, fmt.Errorf("журнал транзакций: битая строка: %w", err)
		}
		records = append(records, rec)
	}
	return records, nil
}

func (c *Coordinator) append(rec txRecord) error {
	rec.At = c.now()
	line, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(c.journalPath(), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	if _, err := f.Write(append(line, '\n')); err != nil {
		return err
	}
	return f.Sync()
}

func (c *Coordinator) lockDir() error {
	if err := os.MkdirAll(c.dir, 0o755); err != nil {
		return err
	}
	if err := c.lock.Acquire(); err != nil {
		return fmt.Errorf("%w: каталог updates занят: %v", ErrBusy, err)
	}
	return nil
}

// Install — установка кандидата в комплект: журнал намерения до эффекта,
// резерв текущего комплекта, замена, сверка хэшей, фиксация. Повтор того же
// operation_id с тем же намерением возвращает сохранённый результат без нового
// копирования; тот же ID с другим намерением — ErrOperationConflict;
// незавершённая операция сверяется с журналом и доводится или отклоняется.
func (c *Coordinator) Install(opID, releaseID, version, kitDir, candDir string) (map[string]string, error) {
	if opID == "" || kitDir == "" || candDir == "" {
		return nil, fmt.Errorf("нужны operation_id, kit_dir и candidate_dir")
	}
	if err := c.lockDir(); err != nil {
		return nil, err
	}
	defer c.lock.Release()
	records, err := c.readJournal()
	if err != nil {
		return nil, err
	}
	candHashes, candErr := Hashes(candDir, c.goos)
	var last *txRecord
	for i := range records {
		if records[i].OpID == opID {
			last = &records[i]
		}
	}
	if last != nil {
		switch last.Phase {
		case txCommitted:
			if candErr != nil {
				return nil, fmt.Errorf("кандидат: %w", candErr)
			}
			if last.Intent == intentOf(kitDir, candHashes, version, releaseID) {
				return last.Hashes, nil
			}
			return nil, fmt.Errorf("%w: operation_id %s уже зафиксирован с другим намерением", ErrOperationConflict, opID)
		case txIntent:
			return c.reconcile(*last, kitDir, candDir, candHashes, candErr)
		}
		// txFailed/txRolledBack — повтор того же ID запускает новую попытку.
	}
	if candErr != nil {
		return nil, fmt.Errorf("кандидат: %w", candErr)
	}
	kitHashes, err := Hashes(kitDir, c.goos)
	if err != nil {
		return nil, fmt.Errorf("комплект: %w", err)
	}
	if err := checkActiveVersion(kitDir, version); err != nil {
		return nil, err
	}
	intent := intentOf(kitDir, candHashes, version, releaseID)
	if err := c.append(txRecord{OpID: opID, ReleaseID: releaseID, Version: version, Intent: intent, Phase: txIntent, KitDir: kitDir, BackupHashes: kitHashes}); err != nil {
		return nil, err
	}
	if err := c.backupKit(kitDir); err != nil {
		_ = c.append(txRecord{OpID: opID, Phase: txFailed, Error: err.Error()})
		return nil, err
	}
	if err := c.switchTo(candDir, kitDir); err != nil {
		_ = c.restoreKit(kitDir)
		_ = c.append(txRecord{OpID: opID, Phase: txFailed, Error: err.Error()})
		return nil, fmt.Errorf("замена: %w", err)
	}
	got, verr := Hashes(kitDir, c.goos)
	if verr != nil || !hashesEqual(got, candHashes) {
		_ = c.restoreKit(kitDir)
		emsg := "хэш комплекта не совпал с кандидатом после замены"
		if verr != nil {
			emsg = verr.Error()
		}
		_ = c.append(txRecord{OpID: opID, Phase: txFailed, Error: emsg})
		return nil, fmt.Errorf("%s", emsg)
	}
	if err := c.append(txRecord{OpID: opID, ReleaseID: releaseID, Version: version, Intent: intent, Phase: txCommitted, KitDir: kitDir, BackupHashes: kitHashes, Hashes: candHashes}); err != nil {
		return nil, err
	}
	return candHashes, nil
}

// reconcile — незавершённая операция: сначала сверка диска с журналом.
// Комплект равен кандидату — доводится фиксация; комплект равен резерву —
// переключение возобновляется; иначе — явный неопределённый исход без изменений.
func (c *Coordinator) reconcile(last txRecord, kitDir, candDir string, candHashes map[string]string, candErr error) (map[string]string, error) {
	if candErr != nil {
		return nil, fmt.Errorf("кандидат: %w", candErr)
	}
	kitHashes, kitErr := Hashes(kitDir, c.goos)
	if kitErr == nil && hashesEqual(kitHashes, candHashes) {
		if err := c.append(txRecord{OpID: last.OpID, ReleaseID: last.ReleaseID, Version: last.Version, Intent: last.Intent, Phase: txCommitted, KitDir: kitDir, BackupHashes: last.BackupHashes, Hashes: candHashes}); err != nil {
			return nil, err
		}
		return candHashes, nil
	}
	if kitErr == nil && last.BackupHashes != nil && hashesEqual(kitHashes, last.BackupHashes) {
		if err := c.switchTo(candDir, kitDir); err != nil {
			return nil, fmt.Errorf("замена: %w", err)
		}
		got, verr := Hashes(kitDir, c.goos)
		if verr != nil || !hashesEqual(got, candHashes) {
			_ = c.restoreKit(kitDir)
			return nil, fmt.Errorf("возобновление: хэш комплекта не совпал с кандидатом")
		}
		if err := c.append(txRecord{OpID: last.OpID, ReleaseID: last.ReleaseID, Version: last.Version, Intent: last.Intent, Phase: txCommitted, KitDir: kitDir, BackupHashes: last.BackupHashes, Hashes: candHashes}); err != nil {
			return nil, err
		}
		return candHashes, nil
	}
	return nil, fmt.Errorf("%w: незавершённая операция %s: состояние диска не совпадает с журналом", ErrOutcomeUnknown, last.OpID)
}

// Rollback — возврат комплекта из резерва последней зафиксированной
// установки: сначала проверка состава и хэшей резерва по журналу (отказ до
// переключения при неполном резерве), затем замена и сверка.
func (c *Coordinator) Rollback(opID, kitDir string) error {
	if opID == "" || kitDir == "" {
		return fmt.Errorf("нужны operation_id и kit_dir")
	}
	if err := c.lockDir(); err != nil {
		return err
	}
	defer c.lock.Release()
	records, err := c.readJournal()
	if err != nil {
		return err
	}
	var last *txRecord
	for i := range records {
		if records[i].Phase == txCommitted {
			last = &records[i]
		}
	}
	if last == nil {
		return fmt.Errorf("в журнале нет зафиксированной установки")
	}
	backupHashes, err := Hashes(c.backupDir, c.goos)
	if err != nil {
		return fmt.Errorf("резерв неполон или нечитаем: %w", err)
	}
	if !hashesEqual(backupHashes, last.BackupHashes) {
		return fmt.Errorf("резерв не совпадает с журналом установки %s", last.OpID)
	}
	for _, name := range Programs {
		if err := copyFile(filepath.Join(c.backupDir, name+Suffix(c.goos)), filepath.Join(kitDir, name+Suffix(c.goos))); err != nil {
			return fmt.Errorf("возврат %s: %w", name, err)
		}
	}
	got, verr := Hashes(kitDir, c.goos)
	if verr != nil || !hashesEqual(got, last.BackupHashes) {
		return fmt.Errorf("возврат: хэши комплекта не совпали с резервом")
	}
	return c.append(txRecord{OpID: opID, Phase: txRolledBack, KitDir: kitDir})
}

// backupKit — резерв текущего комплекта: во временный файл с переименованием
// (файл резерва не остаётся полузаписанным при сбое).
func (c *Coordinator) backupKit(kitDir string) error {
	if err := os.MkdirAll(c.backupDir, 0o755); err != nil {
		return err
	}
	for _, name := range Programs {
		src := filepath.Join(kitDir, name+Suffix(c.goos))
		tmp := filepath.Join(c.backupDir, name+Suffix(c.goos)+".tmp")
		dst := filepath.Join(c.backupDir, name+Suffix(c.goos))
		if err := copyFile(src, tmp); err != nil {
			_ = os.Remove(tmp)
			return fmt.Errorf("резерв %s: %w", name, err)
		}
		if err := os.Rename(tmp, dst); err != nil {
			_ = os.Remove(tmp)
			return fmt.Errorf("резерв %s: %w", name, err)
		}
	}
	return nil
}

func (c *Coordinator) switchTo(candDir, kitDir string) error {
	for _, name := range Programs {
		if err := copyFile(filepath.Join(candDir, name+Suffix(c.goos)), filepath.Join(kitDir, name+Suffix(c.goos))); err != nil {
			return fmt.Errorf("замена %s: %w", name, err)
		}
	}
	return nil
}

func (c *Coordinator) restoreKit(kitDir string) error {
	var firstErr error
	for _, name := range Programs {
		src := filepath.Join(c.backupDir, name+Suffix(c.goos))
		if err := copyFile(src, filepath.Join(kitDir, name+Suffix(c.goos))); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// checkActiveVersion — expected_active_version по фактической активной
// версии: если в комплекте есть манифест, его версия обязана совпадать.
func checkActiveVersion(kitDir, expected string) error {
	if expected == "" {
		return nil
	}
	raw, err := os.ReadFile(filepath.Join(kitDir, "manifest.json"))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	var m struct {
		Version string `json:"version"`
	}
	if err := json.Unmarshal(raw, &m); err != nil {
		return fmt.Errorf("манифест комплекта: %w", err)
	}
	if m.Version != "" && m.Version != expected {
		return fmt.Errorf("expected_active_version %s не совпадает с фактической версией комплекта %s", expected, m.Version)
	}
	return nil
}

func intentOf(kitDir string, candHashes map[string]string, version, releaseID string) string {
	names := make([]string, 0, len(candHashes))
	for n := range candHashes {
		names = append(names, n)
	}
	sort.Strings(names)
	parts := []string{filepath.Clean(kitDir), version, releaseID}
	for _, n := range names {
		parts = append(parts, n+"="+candHashes[n])
	}
	sum := sha256.Sum256([]byte(strings.Join(parts, "\n")))
	return hex.EncodeToString(sum[:])
}

func hashesEqual(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}
