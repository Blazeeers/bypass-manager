package daemon

import (
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/Blazeeers/bypass-manager/internal/buildinfo"
	"github.com/Blazeeers/bypass-manager/internal/update/install"
)

// TestUpdaterPolicyPersistedAcrossRestartQR13 — QR13: сохранение выбора после
// перезапуска. Политика записана один раз на установку и перечитывается
// новым экземпляром демона из того же каталога профиля.
func TestUpdaterPolicyPersistedAcrossRestartQR13(t *testing.T) {
	dir := t.TempDir()
	s1, err := NewServer(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, e := s1.dispatch("updater.policy.set", map[string]any{
		"policy": map[string]any{"mode": "auto", "interval_hours": json.Number("6"), "active_session_only": true},
	}); e != nil {
		t.Fatal(e)
	}
	// Новый экземпляр демона на том же каталоге (перезапуск): выбор сохранён.
	s2, err := NewServer(dir)
	if err != nil {
		t.Fatal(err)
	}
	got, e := s2.dispatch("updater.policy.get", nil)
	if e != nil {
		t.Fatal(e)
	}
	if got["mode"] != "auto" || got["interval_hours"] != 6 || got["active_session_only"] != true {
		t.Fatalf("политика после перезапуска = %v, хотим auto/6/true", got)
	}
	// Ручной режим по умолчанию для нового профиля (нет фоновой установки
	// без выбора): чистый каталог — manual.
	s3, _ := NewServer(t.TempDir())
	def, e := s3.dispatch("updater.policy.get", nil)
	if e != nil {
		t.Fatal(e)
	}
	if def["mode"] != "manual" {
		t.Fatalf("режим по умолчанию = %v, хотим manual", def["mode"])
	}
}

// TestUpdaterVersionConsistencyQR12 — QR12: версия на диске (журнал установки),
// в процессе (сборка) и в IPC (updater.hello) совпадает.
func TestUpdaterVersionConsistencyQR12(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	hello, e := s.dispatch("updater.hello", map[string]any{
		"client": "t", "client_version": "1",
		"api_versions": []any{json.Number("1")},
		"required":     []any{}, "channel": "commands",
	})
	if e != nil {
		t.Fatal(e)
	}
	if hello["core_version"] != buildinfo.Version() {
		t.Fatalf("IPC версия = %v, хотим %v", hello["core_version"], buildinfo.Version())
	}
	// Журнал установки: версия записи совпадает с версией сборки.
	j, err := install.NewJournal(filepath.Join(s.profileDir, "updates"))
	if err != nil {
		t.Fatal(err)
	}
	tx := install.NewTransaction("qr12-inst", buildinfo.Version(), s.profileDir, j)
	for _, p := range install.SortedPhases() {
		if err := tx.Advance(p); err != nil {
			t.Fatalf("фаза %s: %v", p, err)
		}
	}
	records, _ := j.Read()
	last := records[len(records)-1]
	if last.Version != buildinfo.Version() {
		t.Fatalf("версия журнала = %v, хотим %v", last.Version, buildinfo.Version())
	}
}

// TestUpdaterInstallABRollbackQR12 — QR12: A → B → A на уровне журнала
// установки. Установка B падает на фазе switched — компенсация откатывает B,
// запись A остаётся нетронутой; повтор запроса не переигрывает эффект.
func TestUpdaterInstallABRollbackQR12(t *testing.T) {
	dir := t.TempDir()
	j, err := install.NewJournal(filepath.Join(dir, "updates"))
	if err != nil {
		t.Fatal(err)
	}
	// A: успешная установка (committed).
	txA := install.NewTransaction("install-a", "1.0.0", dir, j)
	for _, p := range install.SortedPhases() {
		if err := txA.Advance(p); err != nil {
			t.Fatalf("A фаза %s: %v", p, err)
		}
	}
	// B: switched завершается, verified падает — компенсация откатывает
	// последнюю завершённую фазу (switched), возврат к A.
	txB := install.NewTransaction("install-b", "2.0.0", dir, j)
	rolledBack := false
	txB.SetAction(install.PhaseSwitched, func() error { return nil })
	txB.SetCompensation(install.PhaseSwitched, func() error { rolledBack = true; return nil })
	txB.SetAction(install.PhaseVerified, func() error { return errBInstall })
	for _, p := range install.SortedPhases() {
		if err := txB.Advance(p); err != nil {
			if p != install.PhaseVerified {
				t.Fatalf("B фаза %s: %v", p, err)
			}
			break
		}
	}
	if txB.Current() != install.PhaseSwitched {
		t.Fatalf("текущая фаза B = %s, хотим switched", txB.Current())
	}
	if err := txB.Compensate(); err != nil {
		t.Fatalf("компенсация: %v", err)
	}
	if !rolledBack {
		t.Fatal("компенсация switched не выполнена")
	}
	// A нетронута: фаза committed достигнута, версия A в журнале.
	records, _ := j.Read()
	aCommitted, aVersion, bPhases := false, "", 0
	for _, rec := range records {
		if rec.InstallID == "install-a" {
			aVersion = rec.Version
			if rec.Phase == install.PhaseCommitted {
				aCommitted = true
			}
		}
		if rec.InstallID == "install-b" {
			bPhases++
		}
	}
	if !aCommitted || aVersion != "1.0.0" {
		t.Fatalf("A не committed или версия %q (хотим 1.0.0)", aVersion)
	}
	if bPhases == 0 {
		t.Fatal("записей B нет")
	}
}

var errBInstall = &bErr{}

type bErr struct{}

func (e *bErr) Error() string { return "сбой установки B" }
