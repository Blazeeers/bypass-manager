"""Точка входа демона ``bypass-managerd``: аргументы, транспорт, остановка.

Запуск: ``python -m bypass_manager.daemon [--data-dir DIR] [--profile-id ID]
[--instance-id ID]``. Демон занимает эндпоинт транспорта, пишет ``endpoint.json``
и обслуживает соединения до сигнала остановки (SIGINT/SIGTERM).

Каталог данных по умолчанию — платформенный (Linux ``~/.local/share``,
Windows ``%LOCALAPPDATA%``); профиль изолируется подкаталогом ``profile_id``.
"""

from __future__ import annotations

import argparse
import os
import secrets
import signal
import sys
from pathlib import Path

from .context import DaemonCore
from .dispatcher import Dispatcher
from .transport import ProfileLock, create_transport, serve_forever, write_endpoint_file


def default_data_dir(profile_id: str) -> Path:
    """Каталог данных профиля по умолчанию (платформенный)."""
    if sys.platform == "win32":
        base = os.environ.get("LOCALAPPDATA") or (Path.home() / "AppData"
                                                  / "Local")
    elif sys.platform == "darwin":
        base = Path.home() / "Library" / "Application Support"
    else:
        xdg = os.environ.get("XDG_DATA_HOME")
        base = Path(xdg) if xdg else Path.home() / ".local" / "share"
    return Path(base) / "bypass-manager" / profile_id


def parse_args(argv: list[str] | None = None) -> argparse.Namespace:
    parser = argparse.ArgumentParser(
        prog="bypass-managerd",
        description="Демон bypass-manager: локальный IPC API v1.")
    parser.add_argument("--data-dir", default=None,
                        help="каталог данных профиля (по умолчанию "
                             "платформенный)")
    parser.add_argument("--profile-id", default="default",
                        help="идентификатор профиля")
    parser.add_argument("--instance-id", default=None,
                        help="идентификатор запуска (по умолчанию случайный)")
    # Аудит c2dbaa8, D05: симуляция — явный тестовый режим. Рабочий запуск
    # (дефолт) не симулирует: до системных адаптеров (P7) функции соединения/
    # проверок/аварийной остановок отвечают явным отказом FEATURE_UNAVAILABLE.
    parser.add_argument("--simulate", action="store_true",
                        help="тестовый режим: бэкенд без системных эффектов "
                             "(не использовать для рабочего запуска)")
    return parser.parse_args(argv)


def main(argv: list[str] | None = None) -> int:
    # Windows выбирает cp1252 для перенаправленного stdout даже при
    # русскоязычных сообщениях. Не меняем потоки вызывающего приложения.
    for stream in (sys.stdout, sys.stderr):
        if stream is not None and stream in (sys.__stdout__, sys.__stderr__):
            stream.reconfigure(encoding="utf-8", errors="replace")
    args = parse_args(argv)
    data_dir = (Path(args.data_dir) if args.data_dir
                else default_data_dir(args.profile_id))
    instance_id = args.instance_id or f"run-{secrets.token_hex(4)}"

    # Аудит c2dbaa8, C08: межпроцессная блокировка профиля захватывается
    # ДО чтения состояния — второй экземпляр отклоняется, не трогая
    # состояние первого. Освобождение — только своего экземпляра (finally).
    lock = ProfileLock(data_dir)
    try:
        lock.acquire()
    except RuntimeError as exc:
        print(f"bypass-managerd: {exc}", file=sys.stderr, flush=True)
        return 1

    try:
        core = DaemonCore(data_dir=data_dir, instance_id=instance_id,
                          profile_id=args.profile_id,
                          simulate=bool(args.simulate))
        transport = create_transport(data_dir)
        # Эндпоинт занимаем до записи файла: TCP-порт известен лишь после bind.
        transport.start()
        write_endpoint_file(data_dir, transport)
        # Аудит c2dbaa8, C07: токен локального сеанса (TCP-loopback)
        # передаётся диспетчеру для сверки в hello; у Unix-сокета токена
        # нет (права файла).
        dispatcher = Dispatcher(core,
                                auth_token=getattr(transport, "auth_token",
                                                   None))

        stop_flag = serve_forever(dispatcher, transport)

        def request_stop(*_: object) -> None:
            stop_flag.set()

        signal.signal(signal.SIGINT, request_stop)
        try:
            signal.signal(signal.SIGTERM, request_stop)
        except (AttributeError, OSError):
            pass  # не все платформы дают SIGTERM

        # Аудит c2dbaa8, C07: секреты (токен) не печатаются — в вывод уходит
        # только тип транспорта и путь/порт без токена.
        safe_info = {k: v for k, v in transport.endpoint_info.items()
                     if k != "token"}
        print(f"bypass-managerd: профиль {args.profile_id}, "
              f"запуск {instance_id}, эндпоинт {safe_info}", flush=True)

        # Ожидаем сигнала остановки.
        try:
            stop_flag.wait()
        except KeyboardInterrupt:
            stop_flag.set()

        transport.stop()
        core.close()
        print("bypass-managerd: остановлен", flush=True)
        return 0
    finally:
        lock.release()


if __name__ == "__main__":
    raise SystemExit(main())
