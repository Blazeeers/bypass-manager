"""Клиентские ошибки IPC: отказ сервиса и локальная недоступность ядра.

``IpcClientError`` — ответ демона с ошибкой (kind из ``protocol.ERROR_CODES``);
``retryable`` — подсказка о повторе. ``CoreOfflineError`` — локальная ошибка:
связь с сервисом отсутствует (демон не отвечает), кода сервера не имеет.

Клиент принимает решение о повторе по ``kind`` (стабильному), а не по тексту
сообщения (локализуемого).
"""

from __future__ import annotations

from typing import Any

from . import protocol


class IpcClientError(Exception):
    """Ошибка ответа сервиса: kind + сообщение + данные."""

    def __init__(self, kind: str, message: str, *,
                 data: dict[str, Any] | None = None,
                 retryable: bool = False,
                 code: int | None = None) -> None:
        super().__init__(message)
        self.kind = kind
        self.message = message
        self.data = data or {}
        self.retryable = retryable
        self.code = code if code is not None else protocol.ERROR_CODES.get(
            kind, protocol.ERROR_INTERNAL)

    def __repr__(self) -> str:
        return (f"IpcClientError(kind={self.kind!r}, code={self.code}, "
                f"retryable={self.retryable}, message={self.message!r})")


class CoreOfflineError(IpcClientError):
    """Сервис недоступен: демон не отвечает (локальная ошибка клиента)."""

    def __init__(self, message: str = "ядро недоступно") -> None:
        super().__init__(protocol.CORE_OFFLINE, message, retryable=True)


def from_response_error(error: dict[str, Any],
                        request_id: Any = None) -> IpcClientError:
    """Собрать клиентскую ошибку из объекта ``error`` ответа JSON-RPC."""
    code = error.get("code")
    data = error.get("data") or {}
    kind = data.get("kind") if isinstance(data, dict) else None
    if kind is None:
        kind = protocol.CODE_TO_KIND.get(code, "INTERNAL_ERROR")
    if not isinstance(data, dict):
        data = {}
    retryable = bool(data.get("retryable", False)) if data else False
    return IpcClientError(str(kind), str(error.get("message", "")),
                          data={k: v for k, v in data.items()
                                if k != "retryable"},
                          retryable=retryable, code=code)
