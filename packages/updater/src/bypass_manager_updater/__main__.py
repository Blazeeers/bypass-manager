"""Точка входа обновлятора ``bypass-manager-updater``.

Запуск: ``python -m bypass_manager_updater --data-dir DIR
--active-version X.Y.Z --releases-dir DIR [--daemon-data-dir DIR]``.

Обновлятор занимает свой эндпоинт, публикует ``endpoint.json`` и обслуживает
методы ``updater.*`` до сигнала остановки. Координация с демоном: при заданном
``--daemon-data-dir`` используется IPC-координатор, иначе — заглушка
(обновление без паузы соединения, например для тестов).
"""

from __future__ import annotations

import argparse
import signal
from pathlib import Path

from .coordinator import IpcDaemonCoordinator, NullCoordinator
from .releases import SimulatedReleaseSource
from .server import UpdaterServer
from .updater import Updater


def parse_args(argv: list[str] | None = None) -> argparse.Namespace:
    parser = argparse.ArgumentParser(
        prog="bypass-manager-updater",
        description="Обновлятор bypass-manager: транзакционное обновление.")
    parser.add_argument("--data-dir", required=True,
                        help="каталог данных обновлятора")
    parser.add_argument("--active-version", required=True,
                        help="версия действующего ядра")
    parser.add_argument("--releases-dir", required=True,
                        help="каталог выпусков (симулированный источник)")
    parser.add_argument("--daemon-data-dir", default=None,
                        help="каталог данных демона для IPC-координации "
                             "(иначе — заглушка)")
    return parser.parse_args(argv)


def main(argv: list[str] | None = None) -> int:
    args = parse_args(argv)
    data_dir = Path(args.data_dir)
    data_dir.mkdir(parents=True, exist_ok=True)

    source = SimulatedReleaseSource(args.releases_dir)
    if args.daemon_data_dir:
        coordinator = IpcDaemonCoordinator(args.daemon_data_dir)
    else:
        coordinator = NullCoordinator()

    updater = Updater(data_dir=data_dir, release_source=source,
                      coordinator=coordinator,
                      active_version=args.active_version)
    server = UpdaterServer(updater, data_dir)
    server.start()
    # Аудит d5d0ed4, C07: в лог — только безопасные поля (без токена).
    print(f"bypass-manager-updater: эндпоинт {server.safe_endpoint_info}",
          flush=True)

    stop = {"flag": False}

    def request_stop(*_: object) -> None:
        stop["flag"] = True
        server.stop()

    signal.signal(signal.SIGINT, request_stop)
    try:
        signal.signal(signal.SIGTERM, request_stop)
    except (AttributeError, OSError):
        pass

    try:
        server.serve_forever()
    except KeyboardInterrupt:
        pass

    if hasattr(coordinator, "close"):
        coordinator.close()
    print("bypass-manager-updater: остановлен", flush=True)
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
