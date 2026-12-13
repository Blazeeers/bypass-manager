"""Ошибка IPC и её представление в ответе JSON-RPC (план §4.4).

``IpcError`` несёт стабильный ``kind`` (для решения клиента о повторе),
локализуемый ``message`` и произвольные ``data`` (например, текущая
ревизия для ``STALE_REVISION``). Текст сообщения клиент НЕ анализирует —
решение о повторе принимается по ``kind``.

Секреты в ошибки не попадают: ``data`` собирается обработчиками из
разрешённых полей (правило маскирования — в реестре методов).
"""

from __future__ import annotations

from typing import Any

from . import protocol


class IpcError(Exception):
    """Отказ обработчика: код и kind из ``protocol.ERROR_CODES``.

    ``retryable`` — подсказка клиенту (повтор осмыслен или нет); по умолчанию
    ``False``: повтор без изменения состояния лишь продлит аварию.
    """

    def __init__(self, kind: str, message: str, *,
                 data: dict[str, Any] | None = None,
                 retryable: bool = False) -> None:
        if kind not in protocol.ERROR_CODES:
            raise ValueError(f"неизвестный kind ошибки: {kind}")
        super().__init__(message)
        self.kind = kind
        self.message = message
        self.data = data or {}
        self.retryable = retryable

    @property
    def code(self) -> int:
        return protocol.ERROR_CODES[self.kind]

    def to_response(self, request_id: Any) -> dict[str, Any]:
        """Готовый объект ответа JSON-RPC с тем же ``id`` запроса.

        ``data`` содержит стабильный ``kind`` (для решения клиента о повторе)
        и подсказку ``retryable``; текст ``message`` клиент не анализирует.
        """
        data = dict(self.data)
        data["kind"] = self.kind
        data["retryable"] = self.retryable
        return {
            "jsonrpc": "2.0",
            "id": request_id,
            "error": {
                "code": self.code,
                "message": self.message,
                "data": data,
            },
        }


def parse_error(message: str = "не удалось разобрать запрос") -> IpcError:
    return IpcError("PARSE_ERROR", message)


def invalid_request(message: str = "некорректный запрос") -> IpcError:
    return IpcError("INVALID_REQUEST", message)


def method_not_found(method: str) -> IpcError:
    return IpcError("METHOD_NOT_FOUND", f"неизвестный метод: {method}")


def invalid_params(message: str = "неверные параметры запроса") -> IpcError:
    return IpcError("INVALID_PARAMS", message)


def internal_error(message: str = "внутренняя ошибка сервиса") -> IpcError:
    return IpcError("INTERNAL_ERROR", message, retryable=True)
