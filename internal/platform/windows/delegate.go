//go:build windows

package windows

import (
	"errors"

	"github.com/Blazeeers/bypass-manager/internal/helper"
)

var errEmptyHelperPath = errors.New("делегирование: пустой путь хэлпера")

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
	if helperPath == "" {
		return helper.Result{}, errEmptyHelperPath
	}
	srv, err := helper.NewChannelServer()
	if err != nil {
		return helper.Result{}, err
	}
	defer srv.Close()
	if err := launch(srv.Addr(), srv.Token()); err != nil {
		return helper.Result{}, err
	}
	if err := srv.Accept(); err != nil {
		return helper.Result{}, err
	}
	return srv.Request(op)
}

// ElevatedLauncher — запуск хэлпера elevated для делегирования (продакшн:
// UAC "runas" с доверенным путём хэлпера).
func ElevatedLauncher(helperPath string) LaunchFunc {
	return func(socketAddr, token string) error {
		return LaunchHelperElevated(helperPath, socketAddr, token)
	}
}
