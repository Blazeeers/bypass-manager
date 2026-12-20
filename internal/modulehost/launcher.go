// Package modulehost — изолированный запуск модулей-дополнений (M05):
// отдельный процесс, каталог и окружение; запуск по требованию; отмена при
// старте; graceful при отсутствующем модуле (основной демон не мешает);
// остановка без сирот. Ресурсные лимиты CPU/памяти — платформозависимы
// (Job Objects/cgroups) и вынесены за пределы этого слоя.
package modulehost

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"

	"github.com/Blazeeers/bypass-manager/internal/childproc"
	"github.com/Blazeeers/bypass-manager/internal/modulelimits"
)

// ErrModuleLimitsUnsupported — платформа не поддерживает запрошенные
// ресурсные лимиты модуля (явный отказ до эффекта, не ложный успех).
var ErrModuleLimitsUnsupported = errors.New("ресурсные лимиты модуля не поддерживаются")

// Spec — описание модуля для запуска.
type Spec struct {
	Binary string   // путь к бинарнику модуля (относительно каталога или абсолютный)
	Args   []string // аргументы
	Dir    string   // изолированный рабочий каталог (обязателен, абсолютный)
	Env    []string // окружение; nil — минимальное изолированное (не наследуется)
	// Limits — ресурсные лимиты процесса модуля (M05). Пустые — без
	// ограничений (только kill-on-close). Платформа без поддержки —
	// явный отказ ErrModuleLimitsUnsupported до запуска.
	Limits modulelimits.Limits
	// Secret — данные, передаваемые модулю приватным каналом stdin (P4:
	// секрет tg-ws-proxy). Записываются в pipe и закрываются после старта;
	// в argv, окружении и файлах не попадают. nil — stdin не создаётся.
	Secret []byte
}

// Process — запущенный процесс модуля.
type Process struct {
	cmd     *exec.Cmd
	done    chan struct{}
	once    sync.Once
	waitErr error
	// Applied — какие измерения лимита применены платформой.
	Applied modulelimits.Applied
	// Diag — диагностика лимитов (доступна после Wait).
	Diag *modulelimits.Diagnostics
}

// ErrModuleMissing — модуль отсутствует (graceful: не паника, основной демон
// работает).
var ErrModuleMissing = errors.New("модуль отсутствует")

// Launch — изолированный запуск модуля по требованию. ctx отменяет старте
// (до и во время spawn). Отсутствующий/необычный бинарник — ErrModuleMissing.
// Окружение не наследуется от родителя (proxy/конфиг/плагины), каталог —
// изолированный рабочий каталог.
func Launch(ctx context.Context, spec Spec) (*Process, error) {
	if spec.Dir == "" || !filepath.IsAbs(spec.Dir) {
		return nil, errors.New("изолированный каталог обязателен (абсолютный путь)")
	}
	path, err := resolveBinary(spec.Binary, spec.Dir)
	if err != nil {
		return nil, err
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%w: %s", ErrModuleMissing, spec.Binary)
	}
	if err := ctx.Err(); err != nil {
		return nil, err // отмена до spawn
	}
	cmd := exec.Command(path, spec.Args...)
	cmd.Dir = spec.Dir
	cmd.Env = isolatedEnv(spec.Env)
	// Приватный канал секрета (P4): pipe stdin создаётся до старта, секрет
	// записывается и закрывается после успешного старта. При ошибке старта
	// pipe закрывается; в argv/окружении/файлах секрет не появляется.
	var secretPipe io.WriteCloser
	if spec.Secret != nil {
		secretPipe, err = cmd.StdinPipe()
		if err != nil {
			return nil, fmt.Errorf("канал секрета: %w", err)
		}
	}
	// Ресурсные лимиты (M05): при заданных лимитах — платформенное задание
	// (Job/cgroups); отказ платформы — явный ErrModuleLimitsUnsupported
	// до запуска процесса. Без лимитов — kill-on-close (childproc).
	var (
		release func()
		applied modulelimits.Applied
		diag    *modulelimits.Diagnostics
	)
	if spec.Limits.Empty() {
		release, err = childproc.Start(cmd)
		if err != nil {
			if secretPipe != nil {
				_ = secretPipe.Close()
			}
			return nil, fmt.Errorf("запуск модуля: %w", err)
		}
	} else {
		release, applied, diag, err = modulelimits.StartLimited(cmd, spec.Limits)
		if err != nil {
			if secretPipe != nil {
				_ = secretPipe.Close()
			}
			if errors.Is(err, modulelimits.ErrUnsupported) {
				return nil, fmt.Errorf("%w: %v", ErrModuleLimitsUnsupported, err)
			}
			return nil, fmt.Errorf("запуск модуля: %w", err)
		}
	}
	if secretPipe != nil {
		go func() {
			if _, werr := secretPipe.Write(spec.Secret); werr != nil {
				// Ошибка записи: закрываем канал — модуль увидит EOF и
				// завершится с явной ошибкой, а не будет ждать вечно.
				_ = secretPipe.Close()
				return
			}
			_ = secretPipe.Close()
		}()
	}
	p := &Process{cmd: cmd, done: make(chan struct{}), Applied: applied, Diag: diag}
	go func() {
		p.waitErr = cmd.Wait()
		release()
		p.once.Do(func() { close(p.done) })
	}()
	// Отмена во время spawn/сразу после: прерываем запущенный процесс.
	if err := ctx.Err(); err != nil {
		_ = p.terminate()
		return nil, err
	}
	return p, nil
}

// resolveBinary — путь к бинарнику: абсолютный или относительно каталога.
func resolveBinary(binary, dir string) (string, error) {
	if binary == "" {
		return "", errors.New("путь к бинарнику модуля пуст")
	}
	if filepath.IsAbs(binary) {
		return binary, nil
	}
	return filepath.Join(dir, binary), nil
}

// isolatedEnv — минимальное изолированное окружение: не наследуем proxy/конфиг/
// плагины родителя. Переданные spec.Env имеют приоритет; на Windows добавляем
// системные переменные (как в component).
func isolatedEnv(spec []string) []string {
	if len(spec) > 0 {
		return spec
	}
	env := []string{}
	if runtime.GOOS == "windows" {
		for _, k := range []string{"SystemRoot", "WINDIR", "TEMP", "TMP"} {
			if v := os.Getenv(k); v != "" {
				env = append(env, k+"="+v)
			}
		}
	}
	return env
}

// Done — канал завершения процесса (закрыть после Wait).
func (p *Process) Wait() error { <-p.done; return p.waitErr }

func (p *Process) Done() <-chan struct{} { return p.done }

// PID — идентификатор процесса.
func (p *Process) PID() int {
	if p.cmd.Process != nil {
		return p.cmd.Process.Pid
	}
	return 0
}

// Stop — остановка модуля без сирот: SIGTERM/terminate, ожидание завершения.
func (p *Process) Stop() error {
	if p.cmd.Process == nil {
		return nil
	}
	if err := p.terminate(); err != nil && !errors.Is(err, os.ErrProcessDone) {
		return err
	}
	<-p.done
	return nil
}

// terminate — платформенное завершение процесса.
func (p *Process) terminate() error {
	if p.cmd.Process == nil {
		return nil
	}
	return p.cmd.Process.Kill()
}
