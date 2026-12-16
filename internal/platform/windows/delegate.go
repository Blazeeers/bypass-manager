//go:build windows

package windows

import (
	"errors"

	"github.com/Blazeeers/bypass-manager/internal/helper"
)

var errEmptyHelperPath = errors.New("делегирование: пустой путь хэлпера")

// PhaseError — типизированная причина отказа elevated-операции (R07.3):
// фаза (launch | connect | operation) и исходная ошибка. Фаза позволяет
// вызывающей стороне различить отказ запуска (в т.ч. отказ UAC), утрату
// подключения/аутентификации и неопределённый исход операции.
type PhaseError struct {
	Phase string
	Err   error
}

func (e *PhaseError) Error() string { return "фаза " + e.Phase + ": " + e.Err.Error() }
func (e *PhaseError) Unwrap() error { return e.Err }

// Делегирование elevated-операций хэлперу (W2, интеграция демона). Демон
// непривилегирован: elevated-операция (TUN/служба) выполняется хэлпером,
// запущенным повышенным через UAC. Демон слушает канал (ChannelServer),
// запускает хэлпер elevated (LaunchHelperElevated, аргументы -socket/-token),
// принимает подключение (аутентификация токеном), отправляет операцию и
// получает результат. Ложного успеха нет: отказ UAC/отказ хэлпера — ошибка.

// LaunchFunc — запуск хэлпера elevated (адрес сокета канала + токен).
// Продакшн — LaunchHelperElevated (UAC "runas"); тесты — шв (фейк-хэлпер).
type LaunchFunc func(socketAddr, token string) error

// DelegateElevatedOp выполняет одну elevated-операцию через хэлпер:
// канал → UAC-запуск → подключение → операция → результат. helperPath —
// доверенный бинарник хэлпера (не от GUI).
func DelegateElevatedOp(helperPath string, op helper.Request, launch LaunchFunc) (helper.Result, error) {
	srv, err := OpenChannel(helperPath, launch)
	if err != nil {
		return helper.Result{}, err
	}
	defer srv.Close()
	res, err := srv.Request(op)
	if err != nil {
		// Результат операции не получен: исход неопределённый (R07.4 —
		// сверка состояния до повтора, побочный эффект не дублируется).
		return helper.Result{}, &PhaseError{Phase: "operation", Err: err}
	}
	return res, nil
}

// ElevatedLauncher — запуск хэлпера elevated для делегирования (продакшн:
// UAC "runas" с доверенным путём хэлпера).
func ElevatedLauncher(helperPath string) LaunchFunc {
	return func(socketAddr, token string) error {
		return LaunchHelperElevated(helperPath, socketAddr, token)
	}
}

// OpenChannel transfers ownership of a connected helper to the caller.
func OpenChannel(helperPath string, launch LaunchFunc) (*helper.ChannelServer, error) {
	if helperPath == "" {
		return nil, errEmptyHelperPath
	}
	srv, err := helper.NewChannelServer()
	if err != nil {
		return nil, err
	}

	if err := launch(srv.Addr(), srv.Token()); err != nil {
		srv.Close()
		return nil, &PhaseError{Phase: "launch", Err: err}
	}
	if err := srv.Accept(); err != nil {
		srv.Close()
		return nil, &PhaseError{Phase: "connect", Err: err}
	}
	return srv, nil
}
