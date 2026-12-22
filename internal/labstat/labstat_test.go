package labstat

import (
	"os"
	"testing"
	"time"
)

// TestReadSelf — снимок собственного процесса даёт ненулевые RSS/потоки и
// неотрицательный прирост CPU за интервал.
func TestReadSelf(t *testing.T) {
	c1, err := Read(os.Getpid())
	if err != nil {
		t.Fatalf("read self: %v", err)
	}
	if c1.RSSBytes == 0 || c1.Threads < 1 {
		t.Fatalf("self counters look empty: %+v", c1)
	}
	if c1.Handles <= 0 {
		t.Fatalf("handles not read: %+v", c1)
	}
	time.Sleep(1100 * time.Millisecond)
	c2, err := Read(os.Getpid())
	if err != nil {
		t.Fatalf("second read: %v", err)
	}
	d := Diff(c1, c2)
	if !d.Valid || d.CPUPct < 0 || d.CPUPct > 1600 {
		t.Fatalf("cpu diff out of range: %+v (%+v -> %+v)", d, c1, c2)
	}
	if _, err := Read(0); err == nil {
		t.Fatal("pid 0 must be rejected")
	}
}

// TestReadMany — пакетное чтение нескольких PID за один снимок таблицы
// потоков даёт те же счётчики, что и Read, и ошибку для несуществующего PID.
func TestReadMany(t *testing.T) {
	pid := os.Getpid()
	const missing = 0x7FFFFFF0
	counters, errs := ReadMany([]int{pid, missing})
	c1, ok := counters[pid]
	if !ok {
		t.Fatalf("self отсутствует в ReadMany: %v", errs)
	}
	c2, err := Read(pid)
	if err != nil {
		t.Fatal(err)
	}
	if c1.RSSBytes == 0 || c1.Handles <= 0 || c1.Threads <= 0 || c1.Threads > 4096 {
		t.Fatalf("ReadMany self: %+v", c1)
	}
	if c1.Handles != c2.Handles && c1.Handles != c2.Handles+1 && c1.Handles+1 != c2.Handles {
		t.Fatalf("ReadMany/Read расходятся по handles: %d vs %d", c1.Handles, c2.Handles)
	}
	if _, ok := counters[missing]; ok {
		t.Fatal("несуществующий PID не должен попасть в out")
	}
	if errs[missing] == nil {
		t.Fatal("для несуществующего PID нет ошибки")
	}
}
