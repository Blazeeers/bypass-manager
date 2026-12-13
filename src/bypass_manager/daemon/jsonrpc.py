"""Кадровый формат IPC и строгий разбор сообщений (план §3.1).

Одно сообщение — один JSON-объект UTF-8 с завершающим LF. Разбор строгий:
дубли ключей, ``NaN``/``Infinity``, превышение вложенности и не-UTF-8 —
ошибка разбора. Длину сообщения проверяем ПРИ ЧТЕНИИ, до разбора
(``MessageReader``); при превышении лимита разрывается только проблемное
соединение (решение принимает диспетчер по ``reader.overflowed``).

Фрагментированные строки и несколько строк за одно чтение обрабатываются:
``feed`` буферизует неполную строку и вынимает все полные.
"""

from __future__ import annotations

import json
from typing import Any

from . import protocol
from .errors import IpcError, invalid_request


def _max_container_depth(text: str) -> int:
    """Максимальная вложенность ``[``/``{`` с учётом строк и экранирования.

    Считаем до разбора: adversarial-вложенность не должна доставать
    рекурсивный ``json.loads``. Строковые литералы со скобками не считаем.
    """
    depth = 0
    deepest = 0
    in_string = False
    escape = False
    for ch in text:
        if in_string:
            if escape:
                escape = False
            elif ch == "\\":
                escape = True
            elif ch == '"':
                in_string = False
            continue
        if ch == '"':
            in_string = True
        elif ch in "[{":
            depth += 1
            if depth > deepest:
                deepest = depth
        elif ch in "]}":
            depth -= 1
    return deepest


def _no_duplicate_keys(pairs: list[tuple[str, Any]]) -> dict[str, Any]:
    result: dict[str, Any] = {}
    for key, value in pairs:
        if key in result:
            raise ValueError(f"дублирующий ключ: {key}")
        result[key] = value
    return result


def _reject_constant(value: str) -> Any:
    raise ValueError(f"недопустимая числовая константа: {value}")


class MessageReader:
    """Накопитель входящих байт → список полных строк-сообщений.

    ``overflowed`` ставится, когда сообщение (с разделителем) не укладывается
    в лимит: диспетчер по этому признаку разрывает соединение. После
    переполнения ``feed`` больше ничего не возвращает.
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
        # Неполное сообщение уже не влезает в лимит — дальше только разрыв.
        if len(self._buf) + 1 > self._limit:
            self.overflowed = True
            return []
        return messages


def parse_message(raw: bytes) -> dict[str, Any]:
    """Разобрать одно сообщение (байты без завершающего LF) в объект.

    Бросляет ``IpcError`` (kind ``PARSE_ERROR``/``INVALID_REQUEST``) на не-UTF-8,
    битый JSON, дубли ключей, ``NaN``/``Infinity``, превышение вложенности и
    на объект, не являющийся JSON-словарём.
    """
    try:
        text = raw.decode("utf-8")
    except UnicodeDecodeError as exc:
        raise IpcError("PARSE_ERROR", f"сообщение не UTF-8: {exc}") from exc
    if not text.strip():
        raise invalid_request("пустое сообщение")
    if _max_container_depth(text) > protocol.MAX_DEPTH:
        raise IpcError("PARSE_ERROR",
                       f"вложенность больше {protocol.MAX_DEPTH} уровней")
    try:
        data = json.loads(text, object_pairs_hook=_no_duplicate_keys,
                          parse_constant=_reject_constant)
    except ValueError as exc:
        raise IpcError("PARSE_ERROR", f"битый JSON: {exc}") from exc
    if not isinstance(data, dict):
        raise invalid_request("сообщение — не JSON-объект")
    return data


def encode_message(obj: Any) -> bytes:
    """Собрать сообщение: компактный JSON + завершающий LF.

    ``allow_nan=False`` — сервис не кодирует ``NaN``/``Infinity`` (падение
    вместо тихо испорченного протокола).
    """
    text = json.dumps(obj, ensure_ascii=False, separators=(",", ":"),
                      allow_nan=False)
    return (text + "\n").encode("utf-8")


def has_id(msg: dict[str, Any]) -> bool:
    """Есть ли у сообщения ``id`` (запрос/ответ, а не уведомление)."""
    return "id" in msg and msg["id"] is not None


#: Допустимые поля оболочки запроса (схема request.schema.json).
_ENVELOPE_FIELDS = frozenset({"jsonrpc", "method", "params", "id"})


def validate_request_envelope(msg: dict[str, Any]) -> None:
    """Проверить форму запроса клиента: ``jsonrpc``, ``method``, ``id``.

    Клиентские уведомления без ``id`` диспетчер не выполняет (план §3.1);
    эта проверка вызывается только для сообщений, которые считаются запросом.

    Аудит c2dbaa8, C10: лишние поля оболочки отклоняются — схема запроса их
    запрещает, но раньше валидатор их не проверял.
    """
    if msg.get("jsonrpc") != "2.0":
        raise invalid_request("поле jsonrpc должно быть строкой «2.0»")
    if "method" not in msg or not isinstance(msg["method"], str):
        raise invalid_request("поле method обязательно и должно быть строкой")
    if "id" in msg:
        rid = msg["id"]
        if isinstance(rid, bool) or not isinstance(rid, (str, int)):
            raise invalid_request("id — строка или число")
    params = msg.get("params", {})
    if not isinstance(params, dict):
        raise invalid_request("params — объект")
    extra = set(msg.keys()) - _ENVELOPE_FIELDS
    if extra:
        raise invalid_request(
            "лишние поля оболочки: " + ", ".join(sorted(extra)))
