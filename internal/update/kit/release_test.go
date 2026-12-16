package kit

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func sampleRelease(t *testing.T, v string) string {
	d := t.TempDir()
	for _, n := range Programs {
		writeCoordKit(t, d, map[string]string{n: v})
	}
	return d
}
func TestReleaseWrongTarget(t *testing.T) {
	c := NewCoordinator(t.TempDir(), runtime.GOOS)
	a, b, x := sampleRelease(t, "A"), sampleRelease(t, "B"), sampleRelease(t, "X")
	if _, e := c.Install("i", "b", "A", a, b); e != nil {
		t.Fatal(e)
	}
	e := c.Rollback("r", x)
	if got := readCoordKit(t, x); e == nil || got[Programs[0]] != "X" {
		t.Fatalf("unrelated directory after rollback: %v err=%v", got, e)
	}
}
func TestReleaseRetryRollback(t *testing.T) {
	c := NewCoordinator(t.TempDir(), runtime.GOOS)
	a, b, d := sampleRelease(t, "A"), sampleRelease(t, "B"), sampleRelease(t, "C")
	if _, e := c.Install("i", "b", "A", a, b); e != nil {
		t.Fatal(e)
	}
	if e := c.Rollback("r", a); e != nil {
		t.Fatal(e)
	}
	if _, e := c.Install("j", "c", "A", a, d); e != nil {
		t.Fatal(e)
	}
	e := c.Rollback("r", a)
	if got := readCoordKit(t, a); got[Programs[0]] != "C" {
		t.Fatalf("replayed rollback changed C: %v err=%v", got, e)
	}
}
func TestReleaseResume(t *testing.T) {
	c := NewCoordinator(t.TempDir(), runtime.GOOS)
	a, b := sampleRelease(t, "A"), sampleRelease(t, "B")
	ah, e := Hashes(a, runtime.GOOS)
	if e != nil {
		t.Fatal(e)
	}
	bh, e := Hashes(b, runtime.GOOS)
	if e != nil {
		t.Fatal(e)
	}
	if e := c.append(txRecord{OpID: "i", Phase: txIntent, KitDir: a, ReleaseID: "b", Version: "A", BackupHashes: ah, Intent: intentOf(a, bh, "A", "b")}); e != nil {
		t.Fatal(e)
	}
	if _, e := c.Install("i", "b", "A", a, b); e != nil {
		t.Fatal(e)
	}
	if e := c.Rollback("r", a); e != nil {
		t.Fatal(e)
	}
}
func TestReleaseManifest(t *testing.T) {
	c := NewCoordinator(t.TempDir(), runtime.GOOS)
	a, b := sampleRelease(t, "A"), sampleRelease(t, "B")
	for dir, v := range map[string]string{a: "A", b: "B"} {
		if e := os.WriteFile(filepath.Join(dir, "manifest.json"), []byte(`{"version":"`+v+`"}`), 0600); e != nil {
			t.Fatal(e)
		}
	}
	if _, e := c.Install("i", "b", "A", a, b); e != nil {
		t.Fatal(e)
	}
	if e := checkActiveVersion(a, "B"); e != nil {
		t.Fatal(e)
	}
}

func TestReleaseChangedIntent(t *testing.T) {
	c := NewCoordinator(t.TempDir(), runtime.GOOS)
	a, b := sampleRelease(t, "A"), sampleRelease(t, "B")
	ah, e := Hashes(a, runtime.GOOS)
	if e != nil {
		t.Fatal(e)
	}
	bh, e := Hashes(b, runtime.GOOS)
	if e != nil {
		t.Fatal(e)
	}
	if e := c.append(txRecord{OpID: "i", Phase: txIntent, KitDir: a, ReleaseID: "b", Version: "A", BackupHashes: ah, Intent: intentOf(a, bh, "A", "b")}); e != nil {
		t.Fatal(e)
	}
	_, e = c.Install("i", "d", "A", a, sampleRelease(t, "D"))
	if !errors.Is(e, ErrOperationConflict) {
		t.Fatalf("changed intent: %v, disk=%v", e, readCoordKit(t, a))
	}
}

func TestReleasePackLayout(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "bin")
	if e := os.Mkdir(dir, 0755); e != nil {
		t.Fatal(e)
	}
	for _, n := range Programs {
		writeCoordKit(t, dir, map[string]string{n: "A"})
	}
	if e := os.WriteFile(filepath.Join(root, "manifest.json"), []byte(`{"version":"A"}`), 0600); e != nil {
		t.Fatal(e)
	}
	c := NewCoordinator(t.TempDir(), runtime.GOOS)
	_, err := c.Install("i", "b", "WRONG", dir, sampleRelease(t, "B"))
	if err == nil || readCoordKit(t, dir)[Programs[0]] != "A" {
		t.Fatalf("expected version WRONG accepted on A, err=%v disk=%v", err, readCoordKit(t, dir))
	}
}

func TestReleaseRecoverInterruptedRename(t *testing.T) {
	c := NewCoordinator(t.TempDir(), runtime.GOOS)
	a, b := sampleRelease(t, "A"), sampleRelease(t, "B")
	if _, err := c.Install("i", "release", "A", a, b); err != nil {
		t.Fatal(err)
	}
	records, err := c.readJournal()
	if err != nil {
		t.Fatal(err)
	}
	r := records[len(records)-1]
	r.Source, r.OpID, r.Phase = r.OpID, "undo", txRollback
	if err := c.append(r); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(a, a+".bm-previous"); err != nil {
		t.Fatal(err)
	}
	if err := c.Rollback("undo", a); err != nil {
		t.Fatal(err)
	}
	if got := readCoordKit(t, a); got[Programs[1]] != "A" {
		t.Fatal(got)
	}
}

func TestReleaseForeignGeneration(t *testing.T) {
	c := NewCoordinator(t.TempDir(), runtime.GOOS)
	a, b := sampleRelease(t, "A"), sampleRelease(t, "B")
	if _, err := c.Install("i", "release", "A", a, b); err != nil {
		t.Fatal(err)
	}
	writeCoordKit(t, a, map[string]string{Programs[1]: "local change"})
	if err := c.Rollback("undo", a); !errors.Is(err, ErrOperationConflict) {
		t.Fatal(err)
	}
	if got := readCoordKit(t, a); got[Programs[1]] != "local change" || got[Programs[0]] != "B" {
		t.Fatal(got)
	}
}
