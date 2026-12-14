"""Минимальный IPC-сервер обновлятора: эндпоинт + диспетчер ``updater.*``.

Обновлятор самостоятелен и ядро не импортирует, поэтому у него свой
небольшой сервер: кадрирование (JSON + LF), приём соединений и маршрутизация
методов ``updater.*`` на экземпляр ``Updater``. Рукопожатие — ``updater.hello``
(согласование версии API), далее — запросы до закрытия соединения.

Транспорт тот же, что у демона: Unix-сокет (Linux) либо TCP-loopback
(Windows); эндпоинт публикуется в ``endpoint.json`` каталога обновлятора.
"""

from __future__ import annotations

import json
import os
import secrets
import socket
import sys
import threading
from pathlib import Path
from typing import Any

from . import UPDATER_API_VERSION
from .updater import UpdateError, Updater

_RECV_CHUNK = 65536
ENDPOINT_FILENAME = "endpoint.json"

#: Возможности, которые объявляет обновлятор (аудит d5d0ed4, U11): у всех
#: его методов capability=null, поэтому именованных возможностей нет —
#: требование любой из них в ``required`` рукопожатия есть Недостающая.
UPDATER_CAPABILITIES: tuple[str, ...] = ()

#: Числовой код JSON-RPC по стабильной причине (аудит 80dec1f, U11): код
#: обязан соответствовать полю ``kind`` (OPERATION_CONFLICT — -32006, а не
#: -32602). Зеркало protocol.ERROR_CODES демона для видов отказов, которые
#: поднимает обновлятор; обновлятор автономен и свою копию держит.
_ERROR_CODES: dict[str, int] = {
    "INVALID_REQUEST": -32600,
    "METHOD_NOT_FOUND": -32601,
    "INVALID_PARAMS": -32602,
    "INTERNAL_ERROR": -32603,
    "API_INCOMPATIBLE": -32001,
    "BUSY": -32002,
    "OPERATION_CONFLICT": -32006,
    "UPDATE_IN_PROGRESS": -32008,
    "DATA_INCOMPATIBLE": -32009,
    "VERIFY_FAILED": -32010,
}

#: Разрешённые поля параметров ``updater.*`` (аудит d5d0ed4, U11): лишние
#: ключи отвергаются, контракт сервера и клиента совпадают.
_UPDATER_PARAM_FIELDS: dict[str, set[str]] = {
    "updater.status": set(),
    "updater.check": {"operation_id"},
    "updater.install": {"operation_id", "release_id",
                        "expected_active_version", "allow_interrupt"},
    "updater.rollback": {"operation_id", "transaction_id"},
    "updater.policy.get": set(),
    "updater.policy.set": {"policy"},
}


def _encode(obj: Any) -> bytes:
    return (json.dumps(obj, ensure_ascii=False, separators=(",", ":"),
                       allow_nan=False) + "\n").encode("utf-8")


def _decode(raw: bytes) -> dict[str, Any]:
    data = json.loads(raw.decode("utf-8"))
    if not isinstance(data, dict):
        raise ValueError("сообщение — не JSON-объект")
    return data


class _LineBuffer:
    def __init__(self) -> None:
        self._buf = bytearray()

    def feed(self, data: bytes) -> list[bytes]:
        self._buf.extend(data)
        out: list[bytes] = []
        while True:
            idx = self._buf.find(b"\n")
            if idx < 0:
                break
            out.append(bytes(self._buf[:idx]))
            del self._buf[:idx + 1]
        return out


class _Conn:
    def __init__(self, sock: socket.socket) -> None:
        self._sock = sock
        self._reader = _LineBuffer()
        self._lock = threading.Lock()
        # Аудит c2dbaa8, U10: полные строки, ещё не выданные диспетчеру.
        self._pending: list[bytes] = []

    def recv_line(self) -> bytes | None:
        # Очередь расходуется до нового чтения (U10: соседние строки не
        # теряются, когда одно чтение принесло несколько).
        if self._pending:
            return self._pending.pop(0)
        # Ждём LF до настоящего конца потока: фрагмент JSON — это ещё не
        # закрытие соединения (U10: раньше первая часть без LF давала None,
        # и обработчик считал это закрытием).
        while True:
            data = self._sock.recv(_RECV_CHUNK)
            if not data:
                return None  # настоящий EOF
            lines = self._reader.feed(data)
            if lines:
                if len(lines) > 1:
                    self._pending.extend(lines[1:])
                return lines[0]

    def send(self, obj: Any) -> None:
        with self._lock:
            self._sock.sendall(_encode(obj))

    def close(self) -> None:
        try:
            self._sock.close()
        except OSError:
            pass


class UpdaterServer:
    """Сервер методов ``updater.*`` поверх одного Updater."""

    def __init__(self, updater: Updater, data_dir: Path | str) -> None:
        self._updater = updater
        self._data_dir = Path(data_dir)
        self._sock: socket.socket | None = None
        self._stop = threading.Event()
        self._info: dict[str, Any] = {}
        # Аудит d5d0ed4, C07: токен локального сеанса для TCP-loopback.
        # Unix-сокет токена не имеет (права файла ограничивают доступ).
        self._token: str | None = None
        # Аудит d5d0ed4, C08: дескриптор владельческой блокировки профиля.
        self._owner_fh: Any = None

    @property
    def endpoint_info(self) -> dict[str, Any]:
        """Описание занятого эндпоинта (для ``endpoint.json``)."""
        return dict(self._info)

    @property
    def safe_endpoint_info(self) -> dict[str, Any]:
        """Описание эндпоинта БЕЗ секретов — для stdout/stderr.

        Аудит d5d0ed4, C07: токен локального сеанса — контрольное значение;
        stdout/stderr попадают в логи CI, поэтому в лог выводится только
        тип транспорта и безопасные диагностические поля (хост/порт/путь).
        """
        return {k: v for k, v in self._info.items() if k != "token"}

    @property
    def token(self) -> str | None:
        """Токен TCP-подключения (``None`` для Unix-сокета)."""
        return self._token

    # -- транспорт -----------------------------------------------------------

    def start(self) -> None:
        # Аудит d5d0ed4, C08: владение профилем захватывается ДО публикации
        # адреса — второй обновлятор на том же каталоге не стартует (два
        # сервера на одном профиле одновременно не поднимаются).
        self._acquire_ownership()
        if sys.platform == "win32" or not hasattr(socket, "AF_UNIX"):
            sock = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
            sock.bind(("127.0.0.1", 0))
            # Аудит d5d0ed4, C07: TCP-loopback открыт всем локальным
            # процессам — генерируем токен, который клиент передаёт в hello.
            self._token = secrets.token_urlsafe(24)
            info: dict[str, Any] = {"transport": "tcp", "host": "127.0.0.1",
                                    "port": sock.getsockname()[1],
                                    "token": self._token}
        else:
            path = self._data_dir / "bypass-updater.sock"
            path.parent.mkdir(parents=True, exist_ok=True)
            if path.exists():
                path.unlink()
            sock = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
            sock.bind(str(path))
            info = {"transport": "unix", "path": str(path)}
        sock.listen()
        self._sock = sock
        self._info = info
        self._write_endpoint(info)

    def _write_endpoint(self, info: dict[str, Any]) -> None:
        path = self._data_dir / ENDPOINT_FILENAME
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(json.dumps(info, ensure_ascii=False, indent=2),
                        encoding="utf-8")

    def stop(self) -> None:
        self._stop.set()
        if self._sock is not None:
            try:
                self._sock.close()
            except OSError:
                pass
            self._sock = None
        self._release_ownership()

    # -- владение профилем (аудит d5d0ed4, C08) ------------------------------

    def _acquire_ownership(self) -> None:
        """Единственный владелец каталога: блокировка на всё время жизни.

        ОС снимает блокировку при выходе процесса, поэтому «осиротевшая»
        блокировка не зависает. Занятая — явный отказ (BUSY), адрес
        endpoint.json не публикуется.
        """
        path = self._data_dir / "updater-owner.lock"
        path.parent.mkdir(parents=True, exist_ok=True)
        fh = path.open("a+")
        try:
            if sys.platform == "win32":
                import msvcrt
                msvcrt.locking(fh.fileno(), msvcrt.LK_NBLCK, 1)
            else:
                import fcntl
                fcntl.flock(fh.fileno(), fcntl.LOCK_EX | fcntl.LOCK_NB)
        except OSError as exc:
            fh.close()
            raise UpdateError(
                "профиль уже используется другим обновлятором",
                kind="BUSY") from exc
        fh.seek(0)
        fh.truncate()
        fh.write(f"{os.getpid()}\n")
        fh.flush()
        self._owner_fh = fh

    def _release_ownership(self) -> None:
        fh = self._owner_fh
        if fh is None:
            return
        try:
            if sys.platform == "win32":
                import msvcrt
                fh.seek(0)
                msvcrt.locking(fh.fileno(), msvcrt.LK_UNLCK, 1)
        except OSError:
            pass
        finally:
            fh.close()
            self._owner_fh = None

    def serve_forever(self) -> None:
        assert self._sock is not None, "сервер не запущен"
        while not self._stop.is_set():
            try:
                conn, _ = self._sock.accept()
            except OSError:
                break
            threading.Thread(target=self._handle, args=(conn,), daemon=True,
                             name="bypass-updater-conn").start()

    # -- обработка соединения ------------------------------------------------

    def _handle(self, raw_sock: socket.socket) -> None:
        conn = _Conn(raw_sock)
        try:
            line = conn.recv_line()
            if line is None:
                return
            msg = _decode(line)
            if msg.get("method") != "updater.hello":
                conn.send({"jsonrpc": "2.0", "id": msg.get("id"),
                           "error": {"code": -32601,
                                     "message": "первое сообщение — "
                                                "updater.hello"}})
                return
            # Аудит d5d0ed4, C07: TCP-loopback открыт всем локальным
            # процессам — hello обязан нести токен из endpoint.json.
            if not self._check_token(msg):
                conn.send({"jsonrpc": "2.0", "id": msg.get("id"),
                           "error": {"code": -32001,
                                     "message": "Неверный токен локального "
                                                "сеанса.",
                                     "data": {"kind": "AUTH_FAILED"}}})
                return
            # Аудит c2dbaa8, U11: рукопожатие сверяет версии API — клиент без
            # общей версии получает отказ ДО любых изменений, а не успех с
            # заведомо чужой версией.
            params = msg.get("params") or {}
            # Аудит 80dec1f, U11: полнота контракта рукопожатия — client и
            # client_version обязательны (зеркало _COMMON_HELLO_PARAMS
            # реестра ядра); hello без них отвергается до согласования версии.
            # Канал (channel) — специфика демона (команды/события), у
            # обновлятора каналов IPC нет, поэтому здесь не требуется.
            client = params.get("client")
            client_version = params.get("client_version")
            if not isinstance(client, str) or not client.strip() \
                    or not isinstance(client_version, str) \
                    or not client_version.strip():
                conn.send({"jsonrpc": "2.0", "id": msg.get("id"),
                           "error": {"code": -32602,
                                     "message": "поля client и "
                                                "client_version — "
                                                "непустые строки",
                                     "data": {"kind": "INVALID_PARAMS"}}})
                return
            api_versions = params.get("api_versions") or []
            common = [v for v in api_versions
                      if isinstance(v, int) and not isinstance(v, bool)
                      and 1 <= v <= UPDATER_API_VERSION]
            if not common:
                conn.send({"jsonrpc": "2.0", "id": msg.get("id"),
                           "error": {"code": -32001,
                                     "message": "Нет общей версии протокола "
                                                "API обновлятора.",
                                     "data": {"kind": "API_INCOMPATIBLE",
                                              "supported_versions":
                                                  [UPDATER_API_VERSION]}}})
                return
            # Аудит d5d0ed4, U11: обязательные возможности и поля
            # рукопожатия сверяются ДО вызова. Обновлятор не объявляет
            # возможностей (capability=null у его методов), поэтому
            # требование любой возможности — Недостающая (отказ до изменений).
            # Аудит 2f60ff8, U11: тип проверяется ДО подстановки —
            # ``params.get("required") or []`` стирал разницу между
            # false/{}/0/"" и пустым массивом (любой falsy принимался).
            # Реестр (_COMMON_HELLO_PARAMS) помечает required как массив
            # строк; клиент всегда шлёт массив — отсутствие поля
            # отвергается так же, как неверный тип. Пустой массив —
            # корректный положительный случай.
            required = params.get("required")
            if not isinstance(required, list) or \
                    not all(isinstance(c, str) for c in required):
                conn.send({"jsonrpc": "2.0", "id": msg.get("id"),
                           "error": {"code": -32602,
                                     "message": "поле required — список строк",
                                     "data": {"kind": "INVALID_PARAMS"}}})
                return
            missing = [c for c in required if c not in UPDATER_CAPABILITIES]
            if missing:
                conn.send({"jsonrpc": "2.0", "id": msg.get("id"),
                           "error": {"code": -32001,
                                     "message": "Недостающие возможности: "
                                                + ", ".join(missing),
                                     "data": {"kind": "API_INCOMPATIBLE",
                                              "missing": missing}}})
                return
            conn.send({"jsonrpc": "2.0", "id": msg.get("id"),
                       "result": {"api_version": max(common),
                                  "service": "updater"}})
            while not self._stop.is_set():
                line = conn.recv_line()
                if line is None:
                    return
                self._dispatch(conn, line)
        except (OSError, ValueError):
            pass
        finally:
            conn.close()

    def _check_token(self, msg: dict[str, Any]) -> bool:
        # Аудит d5d0ed4, C07: Unix-сокет защищён правами файла — токен не
        # требуется; TCP-loopback требует совпадения с токеном endpoint.json.
        if self._token is None:
            return True
        params = msg.get("params") or {}
        token = params.get("token")
        return isinstance(token, str) and secrets.compare_digest(
            token, self._token)

    def _dispatch(self, conn: _Conn, line: bytes) -> None:
        request_id: Any = None
        try:
            msg = _decode(line)
            # Аудит d5d0ed4, U11: сообщение без ``id`` — уведомление; не
            # исполняется и не получает ответ (JSON-RPC 2.0 §4.1, как ядро
            # C10). Раньше ``updater.policy.set`` без ID менял политику.
            if "id" not in msg:
                return
            request_id = msg.get("id")
            method = msg.get("method", "")
            params = msg.get("params", {})
            result = self._call(method, params)
            conn.send({"jsonrpc": "2.0", "id": request_id, "result": result})
        except UpdateError as exc:
            # Аудит 80dec1f, U11: числовой код соответствует полю ``kind``
            # (OPERATION_CONFLICT — -32006, а не -32602); неизвестный вид —
            # внутренняя ошибка (-32603).
            code = _ERROR_CODES.get(exc.kind, -32603)
            conn.send({"jsonrpc": "2.0", "id": request_id,
                       "error": {"code": code, "message": str(exc),
                                 "data": {"kind": exc.kind}}})
        # Аудит 5540294: изоляция запроса — любое неожиданное исключение
        # (не только OSError/ValueError) даёт определённую ошибку, а не
        # гибель потока соединения без ответа (зеркало диспетчера демона).
        except Exception as exc:  # noqa: BLE001
            conn.send({"jsonrpc": "2.0", "id": request_id,
                       "error": {"code": -32603,
                                 "message": f"внутренняя ошибка: {exc}"}})

    @staticmethod
    def _require_str(params: dict[str, Any], field: str) -> str:
        """Обязательное непустое строковое поле (U11: не KeyError)."""
        value = params.get(field)
        if not isinstance(value, str) or not value:
            raise UpdateError(f"поле {field} — непустая строка",
                              kind="INVALID_PARAMS")
        return value

    def _call(self, method: str, params: dict[str, Any]) -> Any:
        if not isinstance(params, dict):
            raise UpdateError("params — объект", kind="INVALID_PARAMS")
        # Аудит d5d0ed4, U11: запросы сверяются со схемой контракта —
        # лишние поля отвергаются (status раньше принимал лишний ключ).
        allowed = _UPDATER_PARAM_FIELDS.get(method)
        if allowed is not None:
            extra = sorted(str(k) for k in params if k not in allowed)
            if extra:
                raise UpdateError(
                    f"неизвестное поле параметра: {', '.join(extra)}",
                    kind="INVALID_PARAMS")
        if method == "updater.status":
            return self._updater.status()
        if method == "updater.check":
            return self._updater.check()
        if method == "updater.install":
            # U11: обязательные поля проверяются явно — отсутствие ключа
            # не должно завершаться необработанным KeyError.
            # Аудит d5d0ed4, U11: тип согласия проверяется ДО приведения —
            # строка ``"false"`` не булево значение и отвергается (раньше
            # ``bool("false")`` давало true и сервер разрешал паузу).
            allow_interrupt = params.get("allow_interrupt", False)
            if "allow_interrupt" in params and \
                    not isinstance(allow_interrupt, bool):
                raise UpdateError(
                    "поле allow_interrupt — булево значение",
                    kind="INVALID_PARAMS")
            return self._updater.install(
                self._require_str(params, "operation_id"),
                self._require_str(params, "release_id"),
                self._require_str(params, "expected_active_version"),
                allow_interrupt)
        if method == "updater.rollback":
            return self._updater.rollback(
                self._require_str(params, "operation_id"),
                params.get("transaction_id"))
        if method == "updater.policy.get":
            return self._updater.policy_get()
        if method == "updater.policy.set":
            # U11: обязательный объект политики — пустая правка без него
            # не принимается.
            policy = params.get("policy")
            if not isinstance(policy, dict):
                raise UpdateError("поле policy — объект",
                                  kind="INVALID_PARAMS")
            return self._updater.policy_set(policy)
        raise UpdateError(f"неизвестный метод: {method}",
                          kind="METHOD_NOT_FOUND")
