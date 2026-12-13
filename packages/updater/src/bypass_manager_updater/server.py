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
import socket
import sys
import threading
from pathlib import Path
from typing import Any

from . import UPDATER_API_VERSION
from .updater import UpdateError, Updater

_RECV_CHUNK = 65536
ENDPOINT_FILENAME = "endpoint.json"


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

    def recv_line(self) -> bytes | None:
        data = self._sock.recv(_RECV_CHUNK)
        if not data:
            return None
        lines = self._reader.feed(data)
        return lines[0] if lines else None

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

    @property
    def endpoint_info(self) -> dict[str, Any]:
        """Описание занятого эндпоинта (для ``endpoint.json`` и лога)."""
        return dict(self._info)

    # -- транспорт -----------------------------------------------------------

    def start(self) -> None:
        if sys.platform == "win32" or not hasattr(socket, "AF_UNIX"):
            sock = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
            sock.bind(("127.0.0.1", 0))
            info: dict[str, Any] = {"transport": "tcp", "host": "127.0.0.1",
                                    "port": sock.getsockname()[1]}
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
            conn.send({"jsonrpc": "2.0", "id": msg.get("id"),
                       "result": {"api_version": UPDATER_API_VERSION,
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

    def _dispatch(self, conn: _Conn, line: bytes) -> None:
        request_id: Any = None
        try:
            msg = _decode(line)
            request_id = msg.get("id")
            method = msg.get("method", "")
            params = msg.get("params", {})
            result = self._call(method, params)
            conn.send({"jsonrpc": "2.0", "id": request_id, "result": result})
        except UpdateError as exc:
            conn.send({"jsonrpc": "2.0", "id": request_id,
                       "error": {"code": -32602, "message": str(exc),
                                 "data": {"kind": exc.kind}}})
        except (OSError, ValueError) as exc:
            conn.send({"jsonrpc": "2.0", "id": request_id,
                       "error": {"code": -32603,
                                 "message": f"внутренняя ошибка: {exc}"}})

    def _call(self, method: str, params: dict[str, Any]) -> Any:
        if method == "updater.status":
            return self._updater.status()
        if method == "updater.check":
            return self._updater.check()
        if method == "updater.install":
            return self._updater.install(
                str(params["operation_id"]), str(params["release_id"]),
                str(params["expected_active_version"]),
                bool(params.get("allow_interrupt", False)))
        if method == "updater.rollback":
            return self._updater.rollback(str(params["operation_id"]),
                                          params.get("transaction_id"))
        if method == "updater.policy.get":
            return self._updater.policy_get()
        if method == "updater.policy.set":
            return self._updater.policy_set(params.get("policy", {}))
        raise UpdateError(f"неизвестный метод: {method}",
                          kind="METHOD_NOT_FOUND")
