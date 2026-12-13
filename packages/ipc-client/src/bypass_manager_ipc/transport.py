"""Клиентский транспорт: чтение эндпоинта и подключение к демону.

Точка входа — файл ``endpoint.json`` в каталоге данных профиля (пишет демон):
в нём тип транспорта (``unix``/``tcp``), путь или хост/порт. Клиент
подключается сокетом и работает кадрами (см. ``framing``).

Транспорт сам по себе не переподключается: это задача клиента
(``client.IpcClient``), который повторяет подключение с растущей задержкой.
"""

from __future__ import annotations

import json
import socket
from pathlib import Path
from typing import Any

from .errors import CoreOfflineError
from .framing import LineBuffer, decode_message, encode_message

#: Имя файла эндпоинта в каталоге данных профиля.
ENDPOINT_FILENAME = "endpoint.json"

#: Размер одного чтения из сокета.
_RECV_CHUNK = 65536


def read_endpoint(data_dir: Path | str) -> dict[str, Any] | None:
    """Прочитать ``endpoint.json``; ``None`` — демон не опубликовал эндпоинт."""
    path = Path(data_dir) / ENDPOINT_FILENAME
    if not path.exists():
        return None
    try:
        return json.loads(path.read_text(encoding="utf-8"))
    except (OSError, ValueError):
        return None


class ClientConnection:
    """Подключение к демону с кадровым recv/send."""

    def __init__(self, sock: socket.socket) -> None:
        self._sock = sock
        self._reader = LineBuffer()

    @classmethod
    def connect(cls, info: dict[str, Any]) -> ClientConnection:
        """Подключиться по описанию эндпоинта; сбой — ``CoreOfflineError``."""
        try:
            if info.get("transport") == "unix":
                sock = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
                sock.connect(info["path"])
            else:
                sock = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
                sock.connect((info["host"], info["port"]))
        except OSError as exc:
            raise CoreOfflineError(f"не удалось подключиться: {exc}") from exc
        return cls(sock)

    def send(self, obj: dict[str, Any]) -> None:
        try:
            self._sock.sendall(encode_message(obj))
        except OSError as exc:
            raise CoreOfflineError(f"соединение разорвано при отправке: {exc}"
                                   ) from exc

    def recv_message(self, timeout: float | None = None) -> dict[str, Any]:
        """Прочитать одно сообщение; ``None`` при тайм-ауте, сбой — offline."""
        if timeout is not None:
            self._sock.settimeout(timeout)
        try:
            while True:
                messages = self._reader.feed(self._sock.recv(_RECV_CHUNK))
                if messages:
                    return decode_message(messages[0])
                if self._reader.overflowed:
                    raise CoreOfflineError("превышен лимит размера сообщения")
        except OSError as exc:
            raise CoreOfflineError(f"соединение разорвано при чтении: {exc}"
                                   ) from exc
        finally:
            if timeout is not None:
                try:
                    self._sock.settimeout(None)
                except OSError:
                    pass

    def close(self) -> None:
        try:
            self._sock.close()
        except OSError:
            pass
