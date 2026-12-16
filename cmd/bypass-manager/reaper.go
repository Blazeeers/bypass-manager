package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/daemon"
	"github.com/Blazeeers/bypass-manager/internal/engine"
)

// executorReaper — порт возврата owned-ресурса исполнителя после аварии
// (QR08/R06). Сигнал посылается только при доказанном владении:
//   - pid — наш неотобранный дочерний процесс (дескриптор владельца);
//   - либо идентичность совпадает: StartedAt маркера и время создания
//     процесса средствами ОС (защита от повторного использования PID).
//
// Порт не доказывает владение и не основание удалять маркер (недоступный
// порт живого процесса — не «процесса нет»). Маркер отсутствующий —
// возвращать нечего; нечитаемый/повреждённый — сохраняется для разбора;
// при сомнении сигнал не посылается и маркер сохраняется. Удаление маркера
// — только после подтверждённого выхода процесса или его отсутствия.
func executorReaper(dataDir string, liveChild func(pid int) bool) daemon.ExecutorReaper {
	markerPath := filepath.Join(dataDir, "executor-owned.json")
	return func(pid int, generation int64) error {
		raw, err := os.ReadFile(markerPath)
		if err != nil {
			if os.IsNotExist(err) {
				return nil // маркера нет: процесс прежнего поколения уже не существует
			}
			return fmt.Errorf("маркер владельца нечитаем (сохранён): %w", err)
		}
		var m engine.OwnedMarker
		if err := json.Unmarshal(raw, &m); err != nil {
			return fmt.Errorf("маркер владельца повреждён (сохранён для разбора): %w", err)
		}
		if m.PID != pid || m.Generation != generation {
			return fmt.Errorf("конфликт владения: маркер pid=%d gen=%d, реестр pid=%d gen=%d",
				m.PID, m.Generation, pid, generation)
		}
		// Процесса нет: маркер устарел, возвращать нечего (сигнал не участвует).
		if !processAlive(m.PID) {
			_ = os.Remove(markerPath)
			return nil
		}
		owned := false
		if liveChild != nil && liveChild(m.PID) {
			owned = true // наш неотобранный дочерний процесс: владение доказано
		} else if m.StartedAt > 0 {
			actual := engine.ProcessCreationNanos(m.PID)
			if actual > 0 && absDiff(actual-m.StartedAt) < int64(3*time.Second) {
				owned = true // идентичность совпала: PID не переиспользован
			}
		}
		if !owned {
			return fmt.Errorf("владение не доказано (pid=%d gen=%d): маркер сохранён, сигнал не послан", m.PID, m.Generation)
		}
		if terr := terminateProcess(m.PID); terr != nil {
			return fmt.Errorf("ошибка завершения (маркер сохранён): %w", terr)
		}
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			if !processAlive(m.PID) {
				_ = os.Remove(markerPath) // выход подтверждён наблюдением
				return nil
			}
			time.Sleep(50 * time.Millisecond)
		}
		return fmt.Errorf("процесс не вышел в срок (маркер сохранён)")
	}
}

func absDiff(d int64) int64 {
	if d < 0 {
		return -d
	}
	return d
}
