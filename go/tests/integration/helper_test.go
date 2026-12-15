// Пакет integration — композиционные тесты ядра (разные сборки компонентов
// в одном прогоне): демон+транспорт+протокол+клиент, jobs+worker (реальный
// дочерний процесс), операции+восстановление, состояние+хранилище.
//
// Worker-роль исполняется тем же тестовым бинарником (паттерн C05):
// -test.run=TestHelperProcess + среда BYPASS_INTEGRATION_HELPER=1.
package integration

import (
	"os"
	"testing"
	"time"

	"github.com/Blazeeers/bypass-manager/go/internal/worker"
)

const helperEnv = "BYPASS_INTEGRATION_HELPER"

// TestHelperProcess — внутренняя роль: diagnostics over stdin/stdout.
// os.Exit в конце: фреймворк тестов не должен писать «PASS» в stdout —
// это канал протокола worker'а (паттерн C05).
func TestHelperProcess(t *testing.T) {
	if os.Getenv(helperEnv) != "1" {
		return
	}
	handler := func(task map[string]any) (map[string]any, error) {
		mode, _ := task["mode"].(string)
		switch mode {
		case "hang":
			// Вечное ожидание БЕЗ select{}: select{} во всех гортинах сна
			// ловится deadlock-детектором рантайма (exit 2) — помощник умирал
			// бы раньше, чем родитель успевал отменить. Таймер держит
			// рантайм бодрствующим; родитель убивает процесс по пределу.
			time.Sleep(100 * 365 * 24 * time.Hour)
			return map[string]any{"status": "never"}, nil
		case "crash":
			os.Exit(3) // падение дочернего процесса
		}
		return map[string]any{"status": "ok", "echo": task}, nil
	}
	if err := worker.ServeWorker(os.Stdin, os.Stdout, 1, handler); err != nil {
		os.Exit(1)
	}
	os.Exit(0)
}
