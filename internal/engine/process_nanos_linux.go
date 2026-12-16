//go:build linux

package engine

import (
	"os"
	"strconv"
	"strings"
	"time"
)

// ProcessCreationNanos — время создания процесса (unix-нс) средствами ОС
// (R06): starttime из /proc/<pid>/stat (тики от загрузки) + btime из
// /proc/stat. Точность — секунды (тики/100); сверка в reaper — с допуском.
// 0 — идентичность недоступна.
func ProcessCreationNanos(pid int) int64 {
	raw, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return 0
	}
	s := string(raw)
	// comm может содержать пробелы и скобки: поля начинаются после последней ')'.
	idx := strings.LastIndexByte(s, ')')
	if idx < 0 {
		return 0
	}
	fields := strings.Fields(s[idx+1:])
	// После comm: state — поле 1; starttime — поле 22 полного stat => индекс 19.
	if len(fields) < 20 {
		return 0
	}
	startTicks, err := strconv.ParseInt(fields[19], 10, 64)
	if err != nil {
		return 0
	}
	btime, err := bootTimeSeconds()
	if err != nil {
		return 0
	}
	const hz = 100 // тиков в секунду (обычное значение ядра Linux)
	return (btime + startTicks/hz) * int64(time.Second)
}

func bootTimeSeconds() (int64, error) {
	raw, err := os.ReadFile("/proc/stat")
	if err != nil {
		return 0, err
	}
	for _, line := range strings.Split(string(raw), "\n") {
		if strings.HasPrefix(line, "btime ") {
			return strconv.ParseInt(strings.TrimSpace(strings.TrimPrefix(line, "btime ")), 10, 64)
		}
	}
	return 0, errNotFound
}

var errNotFound = os.ErrNotExist
