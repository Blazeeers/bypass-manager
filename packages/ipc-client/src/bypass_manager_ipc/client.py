"""Высокоуровневый клиент IPC v1: запросы, события, переподключение.

``IpcClient`` — точка входа приложения: подключается к демону по эндпоинту,
проходит ``core.hello`` (согласование версии и возможностей), выполняет
запросы командного канала и подписывается на события отдельным соединением
канала событий.

Переподключение (план §3.3): при обрыве клиент повторяет подключение с
растущей задержкой до ``protocol.RECONNECT_MAX_DELAY_SECONDS``; при
``RESYNC_REQUIRED`` или чужом ``instance_id`` перечитывает снимок
(``state.get``) и продолжает с нового ``seq``.
"""

from __future__ import annotations

import itertools
import threading
import time
from collections.abc import Callable
from pathlib import Path
from typing import Any

from . import protocol
from .errors import CoreOfflineError, IpcClientError, from_response_error
from .transport import ClientConnection, read_endpoint

#: Начальная задержка переподключения, секунды.
_RECONNECT_BASE_DELAY = 0.5


class IpcClient:
    """Клиент демона: командный канал + подписка на события."""

    def __init__(self, data_dir: Path | str, *,
                 client_name: str = "bypass-manager-client",
                 client_version: str = "1.0",
                 required: list[str] | None = None) -> None:
        # Аудит c2dbaa8, C13: «~» раскрывается — оболочка Python не раскрывает
        # его внутри строки, и пример ``IpcClient("~/.local/share/...")`` из
        # документации не находил файл подключения.
        self._data_dir = Path(data_dir).expanduser()
        self._client_name = client_name
        self._client_version = client_version
        self._required = list(required or [])
        self._conn: ClientConnection | None = None
        self._ids = itertools.count(1)
        self._lock = threading.Lock()
        # Аудит c2dbaa8, C06: сериализация полного обмена командного канала
        # (отправка + чтение ответа). Два потока раньше могли отправлять и
        # читать через один ``_conn`` параллельно: ответ с чужим ID
        # пропускался, ожидающий терял свой.
        self._call_lock = threading.Lock()
        #: Согласованные параметры после ``core.hello``.
        self.negotiated: dict[str, Any] = {}
        self._subscribers: list[_EventStream] = []

    # -- подключение ---------------------------------------------------------

    @property
    def connected(self) -> bool:
        return self._conn is not None

    @property
    def instance_id(self) -> str | None:
        return self.negotiated.get("instance_id")

    def connect(self) -> dict[str, Any]:
        """Подключиться и пройти ``core.hello``; вернуть согласование."""
        info = read_endpoint(self._data_dir)
        if info is None:
            raise CoreOfflineError(
                f"эндпоинт не найден в {self._data_dir}")
        conn = ClientConnection.connect(info)
        try:
            negotiated = self._hello(conn, info)
        except BaseException:
            conn.close()
            raise
        self._conn = conn
        self.negotiated = negotiated
        return negotiated

    def _hello(self, conn: ClientConnection,
               info: dict[str, Any] | None = None) -> dict[str, Any]:
        request_id = next(self._ids)
        params: dict[str, Any] = {
            "client": self._client_name,
            "client_version": self._client_version,
            "api_versions": [protocol.API_VERSION],
            "required": self._required,
            "channel": protocol.CHANNEL_COMMANDS}
        # Аудит c2dbaa8, C07: токен локального сеанса (TCP-loopback) из
        # endpoint.json предъявляется в hello — демон его сверяет.
        token = (info or {}).get("token")
        if token:
            params["token"] = token
        conn.send({"jsonrpc": "2.0", "id": request_id, "method": "core.hello",
                   "params": params})
        msg = conn.recv_message()
        if msg.get("id") != request_id:
            raise CoreOfflineError("некорректный ответ на hello")
        if "error" in msg:
            raise from_response_error(msg["error"], request_id)
        return msg.get("result", {})

    def close(self) -> None:
        with self._lock:
            streams = list(self._subscribers)
            self._subscribers.clear()
            conn = self._conn
            self._conn = None
        for stream in streams:
            stream.stop()
        if conn is not None:
            conn.close()

    # -- запросы командного канала ------------------------------------------

    def call(self, method: str, params: dict[str, Any] | None = None,
             timeout: float | None = None) -> Any:
        """Выполнить запрос; при обрыве — один повтор после переподключения."""
        if self._conn is None:
            self.connect()
        try:
            return self._call_once(method, params or {}, timeout)
        except CoreOfflineError:
            # Один автоматический повтор: переподключиться и повторить запрос.
            self._reconnect()
            return self._call_once(method, params or {}, timeout)

    def _call_once(self, method: str, params: dict[str, Any],
                   timeout: float | None) -> Any:
        # Аудит c2dbaa8, C06: полный обмен (отправка + чтение до своего
        # ответа) под одной блокировкой — параллельные вызовы не смешивают
        # запросы и ответы одного соединения.
        with self._call_lock:
            assert self._conn is not None
            request_id = next(self._ids)
            self._conn.send({"jsonrpc": "2.0", "id": request_id,
                             "method": method, "params": params})
            while True:
                msg = self._conn.recv_message(timeout)
                # Аудит d5d0ed4, N02: тайм-аут ожидания — это None, а не
                # сообщение. Дедлайн команды истёк — документированная ошибка
                # клиента, а не AttributeError на None. Мутация с неизвестным
                # результатом не повторяется вслепую: сверяйте operation_id.
                if msg is None:
                    raise TimeoutError(
                        f"тайм-аут команды {method}: ответ не получен")
                if msg.get("id") != request_id:
                    continue  # чужих ответов на командном канале не бывает
                if "error" in msg:
                    raise from_response_error(msg["error"], request_id)
                return msg.get("result")

    def _reconnect(self) -> None:
        """Переподключиться с растущей задержкой до лимита (§3.3)."""
        if self._conn is not None:
            self._conn.close()
            self._conn = None
        delay = _RECONNECT_BASE_DELAY
        deadline = time.monotonic() + protocol.RECONNECT_MAX_DELAY_SECONDS
        while True:
            try:
                self.connect()
                return
            except (CoreOfflineError, IpcClientError):
                if time.monotonic() >= deadline:
                    raise CoreOfflineError(
                        f"ядро недоступно в течение "
                        f"{protocol.RECONNECT_MAX_DELAY_SECONDS:.0f}с"
                    ) from None
                time.sleep(delay)
                delay = min(delay * 2, protocol.RECONNECT_MAX_DELAY_SECONDS)

    # -- события -------------------------------------------------------------

    def subscribe_events(
            self, callback: Callable[[dict[str, Any]], None],
            after_seq: int = 0,
            on_resync: Callable[[dict[str, Any]], None] | None = None,
    ) -> _EventStream:
        """Подписаться на события отдельным соединением канала событий.

        Аудит c2dbaa8, C05: ``on_resync`` вызывается свежим согласованным
        снимком (``state.get``) при смене экземпляра демона, разрыве
        последовательности (``RESYNC_REQUIRED``) или запросе синхронизации —
        раньше клиент повторял прежний курсор и не читал снимок.
        """
        stream = _EventStream(self, callback, after_seq, on_resync)
        with self._lock:
            self._subscribers.append(stream)
        stream.start()
        return stream

    def _remove_stream(self, stream: _EventStream) -> None:
        with self._lock:
            if stream in self._subscribers:
                self._subscribers.remove(stream)

    def _open_event_connection(self) -> tuple[ClientConnection, dict[str, Any]]:
        """Открыть соединение канала событий; вернуть (conn, результат hello).

        Аудит c2dbaa8, C05: результат hello канала событий больше не
        отбрасывается — по ``instance_id`` определяется смена экземпляра
        демона.
        """
        info = read_endpoint(self._data_dir)
        if info is None:
            raise CoreOfflineError(f"эндпоинт не найден в {self._data_dir}")
        conn = ClientConnection.connect(info)
        request_id = next(self._ids)
        params: dict[str, Any] = {
            "client": self._client_name,
            "client_version": self._client_version,
            "api_versions": [protocol.API_VERSION],
            "required": self._required,
            "channel": protocol.CHANNEL_EVENTS}
        # Аудит c2dbaa8, C07: токен локального сеанса в hello канала событий.
        token = info.get("token")
        if token:
            params["token"] = token
        conn.send({"jsonrpc": "2.0", "id": request_id,
                   "method": "core.hello", "params": params})
        msg = conn.recv_message()
        if msg.get("id") != request_id:
            conn.close()
            raise CoreOfflineError("некорректный ответ на hello канала событий")
        if "error" in msg:
            conn.close()
            raise from_response_error(msg["error"], request_id)
        return conn, msg.get("result", {})


class _EventStream:
    """Потоковая передача событий одного подписчика с переподключением."""

    def __init__(self, client: IpcClient,
                 callback: Callable[[dict[str, Any]], None],
                 after_seq: int,
                 on_resync: Callable[[dict[str, Any]], None] | None = None
                 ) -> None:
        self._client = client
        self._callback = callback
        self._after_seq = after_seq
        self._on_resync = on_resync
        self._stop = threading.Event()
        self._thread: threading.Thread | None = None

    def start(self) -> None:
        self._thread = threading.Thread(target=self._run, daemon=True,
                                        name="bypass-manager-events")
        self._thread.start()

    def stop(self) -> None:
        self._stop.set()
        if self._thread is not None:
            self._thread.join(timeout=2.0)

    def _run(self) -> None:
        delay = _RECONNECT_BASE_DELAY
        while not self._stop.is_set():
            conn: ClientConnection | None = None
            try:
                conn, hello = self._client._open_event_connection()
                delay = _RECONNECT_BASE_DELAY
                # Аудит c2dbaa8, C05: смена экземпляра демона — новый
                # согласованный снимок перед подпиской (иначе поток
                # повторял прежний курсор чужого экземпляра).
                event_instance = hello.get("instance_id")
                command_instance = self._client.instance_id
                if (event_instance is not None
                        and command_instance is not None
                        and event_instance != command_instance):
                    self._resync_snapshot()
                self._subscribe_and_stream(conn)
            except IpcClientError as exc:
                # Аудит c2dbaa8, C05: разрыв последовательности
                # (RESYNC_REQUIRED) — новый снимок и подписка с нового seq,
                # а не бесконечный повтор прежнего курсора.
                if exc.kind == "RESYNC_REQUIRED":
                    self._resync_snapshot()
                    continue
                # Прочие отказы сервиса — переподключение с задержкой.
            except CoreOfflineError:
                pass
            finally:
                if conn is not None:
                    conn.close()
            if self._stop.is_set():
                break
            # Переподключение с растущей задержкой до лимита (§3.3).
            if self._stop.wait(delay):
                break
            delay = min(delay * 2, protocol.RECONNECT_MAX_DELAY_SECONDS)

    def _resync_snapshot(self) -> None:
        """Получить новый согласованный снимок и передать приложению (C05).

        Вызывается при смене экземпляра или разрыве последовательности:
        ``state.get`` через командный канал (он переподключится при
        необходимости), курсор обновляется по ``seq`` снимка, приложение
        получает снимок через ``on_resync``.
        """
        try:
            snapshot = self._client.call("state.get")
        except (CoreOfflineError, IpcClientError):
            return  # ядро недоступно — повтор на следующем переподключении
        if not isinstance(snapshot, dict):
            return
        seq = snapshot.get("seq")
        if isinstance(seq, int):
            self._after_seq = seq
        if self._on_resync is not None:
            try:
                self._on_resync(snapshot)
            except Exception:  # noqa: BLE001 — сбой приложения не рвёт поток
                pass

    def _subscribe_and_stream(self, conn: ClientConnection) -> None:
        request_id = next(self._client._ids)
        conn.send({"jsonrpc": "2.0", "id": request_id,
                   "method": "events.subscribe",
                   "params": {"instance_id": self._client.instance_id,
                              "after_seq": self._after_seq}})
        msg = conn.recv_message()
        if "error" in msg:
            raise from_response_error(msg["error"], request_id)
        # Подтверждение принято; читаем поток событий.
        while not self._stop.is_set():
            event_msg = conn.recv_message(timeout=0.5)
            if event_msg is None:
                continue
            if event_msg.get("method") == "event":
                params = event_msg.get("params", {})
                seq = params.get("seq")
                # Аудит d5d0ed4, C05: непрерывность каждого события
                # проверяется ДО вызова обработчика — разрыв (seq=4 после
                # seq=1) требует пересинхронизации, а не принятия как нового
                # курсора (иначе приложение пропускает события молча).
                if isinstance(seq, int):
                    if seq != self._after_seq + 1:
                        raise IpcClientError(
                            "RESYNC_REQUIRED",
                            f"разрыв последовательности событий: ожидалось "
                            f"{self._after_seq + 1}, получено {seq}")
                    self._after_seq = seq
                # Аудит 80dec1f, N11: тема ``resync_required`` — сигнал
                # перечитать снимок (демон подменяет им чрезмерное событие),
                # а не рядовое событие: приложение получает снимок через
                # ``on_resync``, обычный обработчик его не видит.
                if params.get("topic") == "resync_required":
                    self._resync_snapshot()
                    continue
                self._callback(params)
