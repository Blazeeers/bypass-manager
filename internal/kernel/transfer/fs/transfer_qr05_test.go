package fs

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Blazeeers/bypass-manager/internal/storage"
)

// errDiskFull — имитация полного диска для инъекции отказа записи.
var errDiskFull = errors.New("нет места на диске")

// TestImportPhaseFailuresQR05 — обрыв записи по фазам (инъекция отказа,
// имитация полного диска): отказ на резерве и на манифесте оставляет
// состояние прежним и не оставляет частичных файлов; повтор после снятия
// инъекции завершается успешно.
func TestImportPhaseFailuresQR05(t *testing.T) {
	for _, failOn := range []string{BackupName, ManifestName} {
		t.Run(failOn, func(t *testing.T) {
			p := t.TempDir()
			dir := filepath.Join(p, "transfer")
			store := storage.NewStore(p)
			file := filepath.Join(p, "in.json")
			if err := os.WriteFile(file, []byte(`{"format":1,"settings":{"mode":"all"}}`), 0600); err != nil {
				t.Fatal(err)
			}
			injectWriteFailure = func(path string) error {
				if strings.HasSuffix(path, failOn) {
					return errDiskFull
				}
				return nil
			}
			defer func() { injectWriteFailure = nil }()

			if _, err := Import(store, dir, file, 0, []string{"mode"}); err == nil {
				t.Fatal("ожидался отказ записи")
			}
			st, err := store.Load()
			if err != nil {
				t.Fatal(err)
			}
			if st.Revision != 0 || len(st.Data) != 0 {
				t.Fatalf("отказ изменил состояние: rev=%d data=%v", st.Revision, st.Data)
			}
			// Частичных файлов фазы нет: резерв/манифест не записаны.
			if _, err := os.Stat(filepath.Join(dir, failOn)); err == nil {
				t.Fatalf("частичный файл фазы %s остался", failOn)
			}

			injectWriteFailure = nil
			r, err := Import(store, dir, file, 0, []string{"mode"})
			if err != nil {
				t.Fatalf("повтор после снятия инъекции: %v", err)
			}
			if r.Revision != 1 {
				t.Fatalf("ревизия после повтора = %d", r.Revision)
			}
		})
	}
}
