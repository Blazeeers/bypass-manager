"""Диспетчер соединений: рукопожатие ``hello`` и цикл запросов (план §3).

Одно соединение — один канал (``commands`` или ``events``), объявленный в
``core.hello``. Командный канал — запрос/ответ по методам реестра; канал
событий — ``events.subscribe`` и потоковая передача событий профиля.

Жизненный цикл соединения:
 1. первое сообщение — ``core.hello`` (согласование версии/возможностей);
 2. далее — запросы канала до закрытия соединения или превышения лимита;
 3. переполнение буфера разбора рвёт ТОЛЬКО проблемное соединение.

Число соединений на профиль ограничено ``protocol.MAX_CONNECTIONS``; лишние
отклоняются ошибкой, не трогая существующие соединения.
"""

from __future__ import annotations

import threading
from typing import Any, Protocol, runtime_checkable

from . import protocol, registry
from .errors import IpcError, internal_error, invalid_request, method_not_found
from .events import Subscriber
from .handlers import HANDLERS
from .jsonrpc import (
    MessageReader,
    encode_message,
    has_id,
    parse_message,
    validate_request_envelope,
)

#: Размер одного чтения из соединения.
_RECV_CHUNK = 65536


def _send(conn: Connection, obj: dict[str, Any]) -> None:
    """Закодировать сообщение и отправить в соединение.

    Аудит d5d0ed4, C12: лимит применяется в общем пути кодирования —
    и результатам, и ошибкам. Переполненное сообщение клиент отклонил бы
    на разборе, поэтому вместо него отдаётся небольшая определённая
    протоколом ошибка (kind стабилен, текст локализуем).
    """
    data = encode_message(obj)
    if len(data) > protocol.MAX_MESSAGE_BYTES:
        data = encode_message({
            "jsonrpc": "2.0", "id": obj.get("id"),
            "error": {"code": protocol.ERROR_CODES["RESPONSE_TOO_LARGE"],
                      "message": "сообщение превышает лимит протокола",
                      "data": {"kind": "RESPONSE_TOO_LARGE",
                               "retryable": False}}})
    conn.send(data)


def _send_event(conn: Connection, event: dict[str, Any]) -> None:
    """Отправить событие; чрезмерное — заменой на требование снимка (C12)."""
    data = encode_message({"jsonrpc": "2.0", "method": "event",
                           "params": event})
    if len(data) > protocol.MAX_MESSAGE_BYTES:
        data = encode_message({
            "jsonrpc": "2.0", "method": "event",
            "params": {"instance_id": event.get("instance_id"),
                       "seq": event.get("seq"),
                       "topic": "resync_required",
                       "reason": "событие превышает лимит протокола — "
                                 "перечитайте снимок"}})
    conn.send(data)


@runtime_checkable
class Connection(Protocol):
    """Минимальный двусторонний канал, который ожидает диспетчер."""

    def recv(self, n: int) -> bytes:
        """Прочитать до ``n`` байт; ``b""`` — соединение закрыто."""
        ...

    def send(self, data: bytes) -> None:
        """Отправить байты (одно сообщение с завершающим LF)."""
        ...

    def close(self) -> None:
        ...


class Dispatcher:
    """Разбор соединений профиля и маршрутизация методов реестра."""

    def __init__(self, core: Any, auth_token: str | None = None) -> None:
        self._core = core
        self._conn_lock = threading.Lock()
        self._conn_count = 0
        # Аудит c2dbaa8, C07: токен локального сеанса (TCP-loopback). Если
        # задан, каждый hello обязан предъявить тот же токен — иначе
        # подключение отклоняется (эндпоинт доступен только владельцу
        # каталога профиля, знающему токен).
        self._auth_token = auth_token

    # -- входная точка -------------------------------------------------------

    def serve(self, conn: Connection) -> None:
        """Обслужить одно соединение от ``hello`` до закрытия."""
        with self._conn_lock:
            self._conn_count += 1
            over = self._conn_count > protocol.MAX_CONNECTIONS
        if over:
            with self._conn_lock:
                self._conn_count -= 1
            self._reject_too_many(conn)
            return
        reader = MessageReader()
        pending: list[bytes] = []
        try:
            channel = self._handshake(conn, reader, pending)
            if channel == protocol.CHANNEL_EVENTS:
                self._serve_events(conn, reader, pending)
            else:
                self._serve_commands(conn, reader, pending)
        except (IpcError, OSError):
            pass  # соединение уже ответило ошибкой или разорвано
        finally:
            with self._conn_lock:
                self._conn_count -= 1
            try:
                conn.close()
            except OSError:
                pass

    def _reject_too_many(self, conn: Connection) -> None:
        err = IpcError("BUSY",
                       f"Слишком много соединений (лимит "
                       f"{protocol.MAX_CONNECTIONS}).",
                       retryable=True)
        try:
            _send(conn, err.to_response(None))
        except OSError:
            pass

    # -- рукопожатие ---------------------------------------------------------

    def _handshake(self, conn: Connection, reader: MessageReader,
                   pending: list[bytes]) -> str:
        raw = self._next_message(conn, reader, pending)
        if raw is None:
            raise invalid_request("соединение закрыто до рукопожатия")
        # Аудит c2dbaa8, C11: проверки формы hello выполняются внутри блока,
        # который отправляет структурированную ошибку (когда сообщение
        # разобрано и имеет id), а не рвут соединение молча.
        msg: Any = None
        try:
            msg = parse_message(raw)
            validate_request_envelope(msg)
            if msg["method"] != "core.hello":
                raise method_not_found(msg["method"])
            params = msg.get("params", {})
            registry.validate_params("core.hello", params)
        except IpcError as exc:
            request_id = msg.get("id") if isinstance(msg, dict) else None
            try:
                _send(conn, exc.to_response(request_id))
            except OSError:
                pass
            raise
        # Аудит c2dbaa8, C07: сверка токена локального сеанса до любых
        # изменений. Без токена (или с чужим) подключение отклоняется.
        if self._auth_token is not None:
            if params.get("token") != self._auth_token:
                _send(conn, IpcError(
                    "PERMISSION_DENIED",
                    "Неверный токен локального сеанса.",
                    retryable=False).to_response(msg.get("id")))
                raise IpcError("PERMISSION_DENIED",
                               "Неверный токен локального сеанса.")
        try:
            result = self._core.negotiate(params, "core")
        except IpcError as exc:
            _send(conn, exc.to_response(msg.get("id")))
            raise
        _send(conn, {"jsonrpc": "2.0", "id": msg.get("id"), "result": result})
        return str(params["channel"])

    # -- канал команд ---------------------------------------------------------

    def _serve_commands(self, conn: Connection, reader: MessageReader,
                        pending: list[bytes]) -> None:
        while True:
            raw = self._next_message(conn, reader, pending)
            if raw is None:
                return
            self._handle_request(conn, raw)

    def _handle_request(self, conn: Connection, raw: bytes) -> None:
        request_id: Any = None
        try:
            msg = parse_message(raw)
            # Аудит c2dbaa8, C10: сообщение без ``id`` — уведомление. Политика
            # проекта запрещает выполнение клиентских уведомлений: ни записи,
            # ни задания, ни ответа (JSON-RPC 2.0 §4.1). Раньше диспетчер
            # выполнял мутацию и слал ответ с ``id=null``.
            if not has_id(msg):
                return
            validate_request_envelope(msg)
            request_id = msg.get("id")
            method = msg["method"]
            spec = registry.get_method(method)
            if spec is None or spec["service"] != "core":
                raise method_not_found(method)
            if protocol.CHANNEL_COMMANDS not in spec["channels"]:
                raise invalid_request(
                    f"метод {method} не принимается на канале команд")
            params = msg.get("params", {})
            registry.validate_params(method, params)
            if method == "events.subscribe":
                result = self._events_catchup(params)
            else:
                handler = HANDLERS.get(method)
                if handler is None:
                    raise internal_error(f"нет обработчика: {method}")
                result = handler(self._core, params)
            response = {"jsonrpc": "2.0", "id": request_id, "result": result}
            # Аудит d5d0ed4, C12: ограничиваем закодированный ответ до
            # отправки. Клиент отклонит сообщение больше лимита протокола,
            # поэтому вместо переполненного ответа отдаём явный отказ.
            if len(encode_message(response)) > protocol.MAX_MESSAGE_BYTES:
                raise IpcError("RESPONSE_TOO_LARGE",
                               "ответ превышает лимит протокола",
                               retryable=False)
            _send(conn, response)
        except IpcError as exc:
            _send(conn, exc.to_response(request_id))
        except Exception as exc:  # noqa: BLE001 — изоляция запроса
            _send(conn, internal_error(f"{type(exc).__name__}: {exc}")
                  .to_response(request_id))

    def _events_catchup(self, params: dict[str, Any]) -> dict[str, Any]:
        """Одноразовая догонка пропущенных событий на канале команд."""
        sub, missed = self._core.bus.subscribe(params["instance_id"],
                                               params["after_seq"])
        self._core.bus.unsubscribe(sub)
        return {"instance_id": self._core.bus.instance_id,
                "after_seq": params["after_seq"], "events": missed}

    # -- канал событий -------------------------------------------------------

    def _serve_events(self, conn: Connection, reader: MessageReader,
                      pending: list[bytes]) -> None:
        raw = self._next_message(conn, reader, pending)
        if raw is None:
            return
        msg = parse_message(raw)
        validate_request_envelope(msg)
        if msg["method"] != "events.subscribe":
            _send(conn, method_not_found(msg["method"]).to_response(
                msg.get("id")))
            return
        params = msg.get("params", {})
        try:
            registry.validate_params("events.subscribe", params)
            sub, missed = self._core.bus.subscribe(params["instance_id"],
                                                   params["after_seq"])
        except IpcError as exc:
            _send(conn, exc.to_response(msg.get("id")))
            return
        _send(conn, {"jsonrpc": "2.0", "id": msg.get("id"), "result": {
            "instance_id": self._core.bus.instance_id,
            "after_seq": params["after_seq"], "accepted": True}})
        try:
            for event in missed:
                _send_event(conn, event)
            self._stream(conn, sub)
        except (OSError, IpcError):
            pass
        finally:
            self._core.bus.unsubscribe(sub)

    def _stream(self, conn: Connection, sub: Subscriber) -> None:
        # Аудит d5d0ed4, C01: событийный канал не читает сокет, поэтому
        # мёртвое соединение замечается лишь при отправке. На тайм-ауте
        # чтения зондируем отключение peer, если соединение это умеет
        # (минимальные тестовые двойники peer_closed не имеют).
        probe = getattr(conn, "peer_closed", None)
        while True:
            event = sub.get(timeout=0.5)
            if event is None:
                if sub.overflowed or sub.closed:
                    return
                if probe is not None and probe():
                    return
                continue
            _send_event(conn, event)

    # -- чтение сообщений ----------------------------------------------------

    def _next_message(self, conn: Connection, reader: MessageReader,
                      pending: list[bytes]) -> bytes | None:
        while not pending:
            data = conn.recv(_RECV_CHUNK)
            if not data:
                return None
            messages = reader.feed(data)
            if reader.overflowed:
                raise invalid_request("сообщение превышает лимит протокола")
            pending.extend(messages)
            # Аудит c2dbaa8, C12: явная граница ожидающих команд — одно
            # чтение не ставит в очередь больше MAX_PENDING_REQUESTS
            # незавершённых запросов (раньше список заполнялся целиком).
            if len(pending) > protocol.MAX_PENDING_REQUESTS:
                raise invalid_request(
                    f"слишком много ожидающих запросов (лимит "
                    f"{protocol.MAX_PENDING_REQUESTS})")
        return pending.pop(0)
