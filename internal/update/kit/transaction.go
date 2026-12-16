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
	txRollback   txPhase = "rollback_pending"
	txRolledBack txPhase = "rolled_back"
)

// txRecord — запись журнала транзакций (JSONL, одна строка — одна фаза).
type txRecord struct {
	Previous     string            `json:"previous,omitempty"`
	Target       string            `json:"target,omitempty"`
	Source       string            `json:"source,omitempty"`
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

func (c *Coordinator) install(opID, releaseID, version, kitDir, candDir string, verified map[string]string) (map[string]string, error) {
	if opID == "" {
		return nil, errors.New("empty operation_id")
	}
	dst, err := rootPath(kitDir)
	if err != nil {
		return nil, err
	}
	src, err := rootPath(candDir)
	if err != nil {
		return nil, err
	}
	state, err := filepath.Abs(c.dir)
	if err != nil {
		return nil, err
	}
	if !disjoint(dst, src) || !disjoint(dst, state) || !disjoint(src, state) {
		return nil, errors.New("overlapping package directories")
	}
	if err := c.lockDir(); err != nil {
		return nil, err
	}
	defer c.lock.Release()
	records, err := c.readJournal()
	if err != nil {
		return nil, err
	}
	want, err := snapshot(src, c.goos)
	if err != nil {
		return nil, err
	}
	if verified != nil && !hashesEqual(verified, want) {
		return nil, errors.New("candidate changed after verification")
	}
	intent := intentOf(dst, want, version, releaseID)
	var pending *txRecord
	for i := len(records) - 1; i >= 0; i-- {
		r := records[i]
		if r.OpID != opID {
			continue
		}
		if r.Intent != intent || r.KitDir != dst || r.Phase == txRollback || r.Phase == txRolledBack {
			return nil, ErrOperationConflict
		}
		if r.Phase == txCommitted {
			if i != len(records)-1 {
				return nil, ErrOperationConflict
			}
			got, e := snapshot(dst, c.goos)
			if e != nil || !hashesEqual(got, r.Hashes) {
				return nil, ErrOutcomeUnknown
			}
			return r.Hashes, nil
		}
		if r.Phase != txIntent || i != len(records)-1 {
			return nil, ErrOperationConflict
		}
		pending = &r
		break
	}
	if pending == nil {
		if unresolved(records) {
			return nil, ErrBusy
		}
		before, err := snapshot(dst, c.goos)
		if err != nil {
			return nil, err
		}
		var previous, target string
		if verified != nil {
			previous, err = packageVersion(dst)
			if err != nil {
				return nil, err
			}
			target, err = packageVersion(src)
			if err != nil {
				return nil, err
			}
		}
		if err := checkActiveVersion(dst, version); err != nil {
			return nil, err
		}
		if before["@layout"] != want["@layout"] || (before["manifest.json"] != "" && want["manifest.json"] == "") {
			return nil, errors.New("incompatible package layout")
		}
		r := txRecord{Previous: previous, Target: target, OpID: opID, KitDir: dst, ReleaseID: releaseID, Version: version, Intent: intent, Phase: txIntent, BackupHashes: before, Hashes: want}
		if err := c.append(r); err != nil {
			return nil, err
		}
		pending = &r
	} else if err := c.recoverRename(dst, pending.BackupHashes, want); err != nil {
		return nil, err
	}
	current, err := snapshot(dst, c.goos)
	if err != nil {
		return nil, err
	}
	if hashesEqual(current, pending.BackupHashes) {
		if err := c.backupKit(dst); err != nil {
			return nil, err
		}
	} else if !hashesEqual(current, want) {
		return nil, ErrOutcomeUnknown
	}
	if err := c.checkBackup(pending.BackupHashes); err != nil {
		return nil, err
	}
	if !hashesEqual(current, want) {
		if err := c.publish(src, dst, want, current); err != nil {
			return nil, err
		}
	}
	got, err := snapshot(dst, c.goos)
	if err != nil || !hashesEqual(got, want) {
		return nil, ErrOutcomeUnknown
	}
	pending.Phase = txCommitted
	pending.Hashes = want
	if err := c.append(*pending); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrOutcomeUnknown, err)
	}
	return want, nil
}

func unresolved(records []txRecord) bool {
	if len(records) == 0 {
		return false
	}
	phase := records[len(records)-1].Phase
	return phase == txIntent || phase == txRollback
}

func (c *Coordinator) checkBackup(want map[string]string) error {
	got, err := snapshot(c.backupDir, c.goos)
	if err != nil || !hashesEqual(got, want) {
		return fmt.Errorf("%w: incomplete or mismatched backup", ErrOutcomeUnknown)
	}
	return nil
}

func (c *Coordinator) backupKit(src string) error {
	want, err := snapshot(src, c.goos)
	if err != nil {
		return err
	}
	if c.checkBackup(want) == nil {
		return nil
	}
	// The active generation is still intact. Replace only a managed backup.
	if _, err := os.Lstat(c.backupDir); err == nil {
		if _, err := layout(c.backupDir, c.goos); err != nil {
			return err
		}
		tmp, err := stage(src, c.backupDir, c.goos, want)
		if err != nil {
			return err
		}
		defer os.RemoveAll(tmp)
		if err := os.RemoveAll(c.backupDir); err != nil {
			return err
		}
		return os.Rename(tmp, c.backupDir)
	} else if !os.IsNotExist(err) {
		return err
	}
	return c.publish(src, c.backupDir, want, nil)
}

func (c *Coordinator) Rollback(opID, kitDir string) error { return c.rollback(opID, kitDir, "") }

// RollbackInstall binds the CLI -install-id to the exact committed install.
func (c *Coordinator) RollbackInstall(id, kitDir string) error {
	return c.rollback("rollback:"+id, kitDir, id)
}

func (c *Coordinator) rollback(opID, kitDir, installID string) error {
	if opID == "" {
		return errors.New("empty operation_id")
	}
	dst, err := rootPath(kitDir)
	if err != nil {
		return err
	}
	if err := c.lockDir(); err != nil {
		return err
	}
	defer c.lock.Release()
	records, err := c.readJournal()
	if err != nil {
		return err
	}
	if len(records) == 0 {
		return ErrOperationConflict
	}
	for i := len(records) - 1; i >= 0; i-- {
		r := records[i]
		if r.OpID != opID {
			continue
		}
		if r.KitDir != dst || (installID != "" && r.Source != installID) {
			return ErrOperationConflict
		}
		if r.Phase == txRolledBack {
			if i != len(records)-1 {
				return ErrOperationConflict
			}
			return nil
		}
		if r.Phase != txRollback || i != len(records)-1 {
			return ErrOperationConflict
		}
		break
	}
	r := records[len(records)-1]
	if r.KitDir != dst {
		return ErrOperationConflict
	}
	if r.Phase == txCommitted {
		if installID != "" && r.OpID != installID {
			return ErrOperationConflict
		}
		got, err := snapshot(dst, c.goos)
		if err != nil || !hashesEqual(got, r.Hashes) {
			return fmt.Errorf("%w: active generation changed", ErrOperationConflict)
		}
		if err := c.checkBackup(r.BackupHashes); err != nil {
			return err
		}
		r.Source = r.OpID
		r.OpID = opID
		r.Phase = txRollback
		if err := c.append(r); err != nil {
			return err
		}
	} else if r.Phase == txRollback && r.OpID == opID {
		if err := c.recoverRename(dst, r.Hashes, r.BackupHashes); err != nil {
			return err
		}
	} else {
		return ErrOperationConflict
	}
	got, err := snapshot(dst, c.goos)
	if err != nil {
		return err
	}
	if !hashesEqual(got, r.BackupHashes) {
		if !hashesEqual(got, r.Hashes) {
			return ErrOutcomeUnknown
		}
		if err := c.checkBackup(r.BackupHashes); err != nil {
			return err
		}
		if err := c.publish(c.backupDir, dst, r.BackupHashes, r.Hashes); err != nil {
			return err
		}
	}
	if got, err := snapshot(dst, c.goos); err != nil || !hashesEqual(got, r.BackupHashes) {
		return ErrOutcomeUnknown
	}
	r.Phase = txRolledBack
	return c.append(r)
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
	if m.Version != expected {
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

// Status returns the durable phase for both the standalone updater and IPC.
func (c *Coordinator) Status() (map[string]any, error) {
	if err := c.lockDir(); err != nil {
		return nil, err
	}
	defer c.lock.Release()
	records, err := c.readJournal()
	if err != nil || len(records) == 0 {
		return nil, err
	}
	last := records[len(records)-1]
	id := last.OpID
	if last.Source != "" {
		id = last.Source
	}
	out := map[string]any{"journal_empty": false, "phase": string(last.Phase), "install_id": id}
	switch last.Phase {
	case txCommitted:
		out["version"] = last.Target
	case txRolledBack:
		out["version"] = last.Previous
	default:
		out["in_flight"] = true
	}
	return out, nil
}

func packageVersion(dir string) (string, error) {
	raw, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
	if err != nil {
		return "", err
	}
	var m struct {
		Version string `json:"version"`
	}
	if err := json.Unmarshal(raw, &m); err != nil {
		return "", err
	}
	if m.Version == "" {
		return "", errors.New("package version required")
	}
	return m.Version, nil
}
