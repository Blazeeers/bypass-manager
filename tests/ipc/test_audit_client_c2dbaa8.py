"""Регрессии аудита c2dbaa8 для IPC-клиента: C01, C02, C03, C13.

Транспорт проверяется на настоящих сокетах (socketpair): тайм-аут, EOF и
несколько строк в одном чтении.
"""

from __future__ import annotations

import socket

import pytest
from bypass_manager_ipc.client import IpcClient
from bypass_manager_ipc.errors import CoreOfflineError
from bypass_manager_ipc.framing import encode_message
from bypass_manager_ipc.transport import ClientConnection


def _pair() -> tuple[socket.socket, socket.socket]:
    a, b = socket.socketpair()
    return a, b


class TestAuditC2dbaa8Client:
    def test_c01_timeout_returns_none_not_offline(self) -> None:
        # Обычный тайм-аут — штатная пауза чтения (None), а не потеря канала.
        # Раньше socket.timeout (потомок OSError) превращался в
        # CoreOfflineError, и поток событий переподключался на каждом тайм-ауте.
        sock_a, sock_b = _pair()
        try:
            conn = ClientConnection(sock_a)
            # sock_b держим открытым, но данных нет — сработает тайм-аут.
            result = conn.recv_message(timeout=0.1)
            assert result is None
        finally:
            sock_a.close()
            sock_b.close()

    def test_c02_eof_raises_typed_error_not_loop(self) -> None:
        # Пустое чтение (EOF) — типизированная ошибка, а не зацикливание.
        sock_a, sock_b = _pair()
        sock_b.close()  # другой конец закрыт → recv вернёт b""
        try:
            conn = ClientConnection(sock_a)
            with pytest.raises(CoreOfflineError):
                conn.recv_message(timeout=0.5)
        finally:
            sock_a.close()

    def test_c03_two_messages_one_read(self) -> None:
        # Одно чтение с двумя полными строками: обе должны быть доставлены.
        sock_a, sock_b = _pair()
        try:
            msg1 = encode_message({"jsonrpc": "2.0", "id": 1,
                                   "result": {"n": 1}})
            msg2 = encode_message({"jsonrpc": "2.0", "id": 2,
                                   "result": {"n": 2}})
            sock_b.sendall(msg1 + msg2)  # обе строки в одном отправлении
            conn = ClientConnection(sock_a)
            first = conn.recv_message(timeout=1.0)
            second = conn.recv_message(timeout=1.0)  # из очереди, без чтения
            assert first["id"] == 1
            assert second["id"] == 2
        finally:
            sock_a.close()
            sock_b.close()

    def test_c13_tilde_expanded(self) -> None:
        # «~» в пути раскрывается — пример из документации работает.
        client = IpcClient("~/.local/share/bypass-manager/default")
        assert "~" not in str(client._data_dir)
        assert client._data_dir.is_absolute()
