"""Кадровый формат IPC на стороне клиента: encode/decode и построчный буфер.

Зеркало серверного ``bypass_manager.daemon.jsonrpc``: одно сообщение — один
JSON-объект UTF-8 с завершающим LF. Клиент не проверяет вложенность/дубли
строго (это забота сервера), но ограничивает размер сообщения при чтении.
"""

from __future__ import annotations

import json
from typing import Any

from . import protocol


def encode_message(obj: Any) -> bytes:
    """Собрать сообщение: компактный JSON + завершающий LF."""
    text = json.dumps(obj, ensure_ascii=False, separators=(",", ":"),
                      allow_nan=False)
    return (text + "\n").encode("utf-8")


def decode_message(raw: bytes) -> dict[str, Any]:
    """Разобрать одно сообщение (байты без LF) в JSON-объект."""
    text = raw.decode("utf-8")
    data = json.loads(text)
    if not isinstance(data, dict):
        raise ValueError("сообщение — не JSON-объект")
    return data


class LineBuffer:
    """Накопитель входящих байт → полные строки-сообщения.

    ``overflowed`` ставится, когда сообщение не укладывается в лимит
    ``protocol.MAX_MESSAGE_BYTES``; клиент по этому признаку переподключается.
    """

    def __init__(self, limit: int = protocol.MAX_MESSAGE_BYTES) -> None:
        self._buf = bytearray()
        self._limit = limit
        self.overflowed = False

    def feed(self, data: bytes) -> list[bytes]:
        if self.overflowed:
            return []
        self._buf.extend(data)
        messages: list[bytes] = []
        while True:
            idx = self._buf.find(b"\n")
            if idx < 0:
                break
            line = bytes(self._buf[:idx])
            del self._buf[:idx + 1]
            if len(line) + 1 > self._limit:
                self.overflowed = True
                return []
            messages.append(line)
        if len(self._buf) + 1 > self._limit:
            self.overflowed = True
            return []
        return messages
