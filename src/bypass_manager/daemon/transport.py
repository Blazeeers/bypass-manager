"""Транспорт IPC: прослушивание эндпоинта и приём соединений (план §3).

Платформенная абстракция:
- Linux — Unix-сокет в каталоге данных профиля (файл с правами владельца);
- Windows — TCP-loopback (``127.0.0.1``) со случайным портом; порт и токен
  записываются в файл эндпоинта в каталоге профиля.

Транспорт не знает о протоколе: он только принимает соединения и отдаёт их
диспетчеру как ``Connection`` (``recv``/``send``/``close``). Каждый запрос
обслуживается в своём потоке; число соединений ограничивает диспетчер.

Файл эндпоинта (``endpoint.json``) — точка входа клиента: в нём тип
транспорта, путь/порт и токен TCP-loopback (доступ к файлу в каталоге
профиль ограничивает подключение владельцу, как и права на Unix-сокет).
"""

from __future__ import annotations

import json
import os
import secrets
import select
import socket
import sys
import tempfile
import threading
from pathlib import Path
from typing import Any, Protocol, runtime_checkable

#: Имя файла эндпоинта в каталоге данных профиля.
ENDPOINT_FILENAME = "endpoint.json"


@runtime_checkable
class Connection(Protocol):
    """Минимальный двусторонний канал, который отдаёт диспетчеру транспорт."""

    def recv(self, n: int) -> bytes:
        """Прочитать до ``n`` байт; ``b""`` — соединение закрыто."""
        ...

    def send(self, data: bytes) -> None:
        """Отправить байты (одно сообщение с завершающим LF)."""
        ...

    def close(self) -> None:
        ...


@runtime_checkable
class Transport(Protocol):
    """Прослушивание эндпоинта и приём соединений профиля."""

    def start(self) -> None:
        """Занять эндпоинт и начать слушать."""
        ...

    def accept(self) -> Connection:
        """Дождаться соединения и вернуть его как ``Connection``."""
        ...

    def stop(self) -> None:
        """Освободить эндпоинт."""
        ...

    @property
    def endpoint_info(self) -> dict[str, Any]:
        """Описание эндпоинта для файла ``endpoint.json``."""
        ...


class SocketConnection:
    """``Connection`` поверх сокета: ``recv``/``send``/``close``."""

    def __init__(self, sock: socket.socket) -> None:
        self._sock = sock
        self._send_lock = threading.Lock()

    def recv(self, n: int) -> bytes:
        try:
            return self._sock.recv(n)
        except OSError:
            return b""

    def send(self, data: bytes) -> None:
        with self._send_lock:
            self._sock.sendall(data)

    def peer_closed(self) -> bool:
        """Peer закрыл соединение? Непоблокирующая проверка без чтения.

        Аудит d5d0ed4, C01: сервер событийного канала не читает сокет,
        поэтому мёртвое соединение замечается лишь при следующей отправке.
        Непоблокирующий peek (select + MSG_PEEK) обнаруживает EOF, не
        забирая данные из буфера; ошибка сокета означает разрыв.
        """
        sock = self._sock
        try:
            readable, _, _ = select.select([sock], [], [], 0)
            if not readable:
                return False
            return sock.recv(1, socket.MSG_PEEK) == b""
        except OSError:
            return True

    def close(self) -> None:
        try:
            self._sock.close()
        except OSError:
            pass


class UnixSocketTransport:
    """Unix-сокет (Linux): эндпоинт — файл в каталоге данных профиля."""

    transport_type = "unix"

    def __init__(self, data_dir: Path | str) -> None:
        self._dir = Path(data_dir)
        self._path = self._dir / "bypass-manager.sock"
        self._sock: socket.socket | None = None

    def start(self) -> None:
        self._dir.mkdir(parents=True, exist_ok=True)
        if self._path.exists():
            self._path.unlink()
        sock = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
        sock.bind(str(self._path))
        sock.listen()
        # Файл сокета — только владелец (план: локальный IPC без чужих).
        try:
            os.chmod(self._path, 0o600)
        except OSError:
            pass
        self._sock = sock

    def accept(self) -> SocketConnection:
        assert self._sock is not None, "транспорт не запущен"
        conn, _ = self._sock.accept()
        return SocketConnection(conn)

    def stop(self) -> None:
        if self._sock is not None:
            try:
                self._sock.close()
            except OSError:
                pass
            self._sock = None
        if self._path.exists():
            try:
                self._path.unlink()
            except OSError:
                pass

    @property
    def endpoint_info(self) -> dict[str, Any]:
        return {"transport": self.transport_type, "path": str(self._path)}


class TcpLoopbackTransport:
    """TCP-loopback (Windows): случайный порт + токен в файле эндпоинта."""

    transport_type = "tcp"

    def __init__(self, data_dir: Path | str) -> None:
        self._dir = Path(data_dir)
        self._host = "127.0.0.1"
        self._sock: socket.socket | None = None
        self._token = secrets.token_urlsafe(24)

    def start(self) -> None:
        self._dir.mkdir(parents=True, exist_ok=True)
        sock = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
        sock.bind((self._host, 0))  # случайный свободный порт
        sock.listen()
        self._sock = sock

    def accept(self) -> SocketConnection:
        assert self._sock is not None, "транспорт не запущен"
        conn, _ = self._sock.accept()
        return SocketConnection(conn)

    def stop(self) -> None:
        if self._sock is not None:
            try:
                self._sock.close()
            except OSError:
                pass
            self._sock = None

    @property
    def port(self) -> int:
        assert self._sock is not None, "транспорт не запущен"
        return self._sock.getsockname()[1]

    @property
    def auth_token(self) -> str:
        return self._token

    @property
    def endpoint_info(self) -> dict[str, Any]:
        return {"transport": self.transport_type, "host": self._host,
                "port": self.port, "token": self._token}


def create_transport(data_dir: Path | str) -> Transport:
    """Выбрать транспорт под платформу: Unix-сокет либо TCP-loopback."""
    if sys.platform == "win32" or not hasattr(socket, "AF_UNIX"):
        return TcpLoopbackTransport(data_dir)
    return UnixSocketTransport(data_dir)


class ProfileLock:
    """Межпроцессная блокировка каталога профиля (аудит c2dbaa8, C08).

    Демон захватывает блокировку ДО чтения состояния и освобождает только
    свой экземпляр. Используется советская блокировка открытого файла
    (``fcntl.flock`` на POSIX, ``msvcrt.locking`` на Windows): она
    освобождается ядром при смерти процесса, поэтому «вечных» блокировок
    после аварии не остаётся, а второй экземпляр на тот же профиль
    отклоняется, не трогая состояние первого.
    """

    #: Имя файла блокировки в каталоге данных профиля.
    LOCK_FILENAME = "daemon.lock"

    def __init__(self, data_dir: Path | str) -> None:
        self._path = Path(data_dir) / self.LOCK_FILENAME
        self._fd: int | None = None

    @property
    def acquired(self) -> bool:
        return self._fd is not None

    def acquire(self) -> None:
        """Захватить блокировку; чужой экземпляр — ``RuntimeError``."""
        self._path.parent.mkdir(parents=True, exist_ok=True)
        fd = os.open(str(self._path), os.O_CREAT | os.O_RDWR, 0o600)
        try:
            self._lock_exclusive(fd)
        except OSError:
            os.close(fd)
            raise RuntimeError(
                "другой экземпляр демона уже работает с этим профилем"
            ) from None
        self._fd = fd
        try:
            os.ftruncate(fd, 0)
            os.write(fd, str(os.getpid()).encode("ascii"))
        except OSError:
            pass  # содержимое PID — для диагностики, блокировка уже есть

    def _lock_exclusive(self, fd: int) -> None:
        if os.name == "nt":
            import msvcrt
            os.lseek(fd, 0, os.SEEK_SET)
            msvcrt.locking(fd, msvcrt.LK_NBLCK, 1)
        else:
            import fcntl
            fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)

    def release(self) -> None:
        """Освободить блокировку (только свой экземпляр)."""
        if self._fd is None:
            return
        fd = self._fd
        self._fd = None
        try:
            if os.name == "nt":
                import msvcrt
                os.lseek(fd, 0, os.SEEK_SET)
                msvcrt.locking(fd, msvcrt.LK_UNLCK, 1)
            else:
                import fcntl
                fcntl.flock(fd, fcntl.LOCK_UN)
        except OSError:
            pass
        try:
            os.close(fd)
        except OSError:
            pass


def write_endpoint_file(data_dir: Path | str, transport: Transport) -> Path:
    """Записать ``endpoint.json`` (точка входа клиента).

    Аудит c2dbaa8, C07: файл публикуется атомарно (временный файл + замена)
    и с правами владельца (0600) — в файле есть токен TCP-loopback, и
    подключение ограничивается владельцем каталога профиля.
    """
    path = Path(data_dir) / ENDPOINT_FILENAME
    path.parent.mkdir(parents=True, exist_ok=True)
    # Уникальное временное имя (mkstemp) + атомарная замена; mkstemp создаёт
    # файл закрытым (0600 на POSIX).
    fd, tmp_name = tempfile.mkstemp(dir=str(path.parent),
                                    prefix=path.name + ".tmp-",
                                    suffix=".part")
    tmp = Path(tmp_name)
    try:
        with os.fdopen(fd, "w", encoding="utf-8") as handle:
            handle.write(json.dumps(transport.endpoint_info,
                                    ensure_ascii=False, indent=2))
        try:
            os.chmod(tmp, 0o600)
        except OSError:
            pass  # Windows: права наследует каталог профиля
        os.replace(tmp, path)
    finally:
        try:
            tmp.unlink(missing_ok=True)
        except OSError:
            pass
    return path


def read_endpoint_file(data_dir: Path | str) -> dict[str, Any]:
    """Прочитать ``endpoint.json``; ``None`` — демон не запущен."""
    path = Path(data_dir) / ENDPOINT_FILENAME
    if not path.exists():
        return None  # type: ignore[return-value]
    try:
        return json.loads(path.read_text(encoding="utf-8"))
    except (OSError, ValueError):
        return None  # type: ignore[return-value]


def serve_forever(dispatcher: Any, transport: Transport) -> threading.Event:
    """Принимать соединения и отдавать их диспетчеру; вернуть флаг стопа.

    Транспорт должен быть запущен (``transport.start()``) до вызова: вызыва
    сторона сначала занимает эндпоинт и записывает ``endpoint.json``, затем
    передаёт транспорт сюда. Останов: ``stop_flag.set()`` + ``transport.stop()``.
    """
    stop_flag = threading.Event()

    def loop() -> None:
        while not stop_flag.is_set():
            try:
                conn = transport.accept()
            except OSError:
                break  # сокет закрыт при остановке
            threading.Thread(target=dispatcher.serve, args=(conn,),
                             daemon=True,
                             name="bypass-manager-conn").start()

    threading.Thread(target=loop, daemon=True,
                     name="bypass-manager-accept").start()
    return stop_flag
