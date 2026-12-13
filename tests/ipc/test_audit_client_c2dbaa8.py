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


class TestAuditC2dbaa8ClientRecovery:
    def test_c05_resync_snapshot_updates_cursor_and_notifies(
            self, monkeypatch) -> None:
        # Разрыв последовательности: клиент берёт новый согласованный
        # снимок (state.get), обновляет курсор и передаёт его приложению.
        from bypass_manager_ipc.client import _EventStream
        client = IpcClient("/nonexistent-test-dir")
        received: list[dict] = []
        stream = _EventStream(client, lambda params: None, 0,
                              on_resync=received.append)
        monkeypatch.setattr(client, "call",
                            lambda method: {"seq": 42, "level": "off"})
        stream._resync_snapshot()
        assert stream._after_seq == 42
        assert received == [{"seq": 42, "level": "off"}]

    def test_c05_resync_snapshot_survives_offline_core(
            self, monkeypatch) -> None:
        # Ядро недоступно при синхронизации — поток не рвётся, курсор не
        # портится (повтор на следующем переподключении).
        from bypass_manager_ipc.client import _EventStream
        from bypass_manager_ipc.errors import CoreOfflineError
        client = IpcClient("/nonexistent-test-dir")
        received: list[dict] = []
        stream = _EventStream(client, lambda params: None, 7,
                              on_resync=received.append)

        def offline(method):
            raise CoreOfflineError("ядро недоступно")

        monkeypatch.setattr(client, "call", offline)
        stream._resync_snapshot()
        assert stream._after_seq == 7  # курсор не изменён
        assert received == []

    def test_c06_concurrent_calls_get_own_responses(self, monkeypatch) -> None:
        # Параллельные вызовы сериализуются: каждый получает свой ответ,
        # без смешения запросов/ответов одного соединения.
        import threading
        import time
        client = IpcClient("/nonexistent-test-dir")

        class SlowFakeConn:
            """Задержка между отправкой и чтением — без сериализации
            второй вызов вмешался бы в обмен первого."""

            def __init__(self) -> None:
                self._last: dict | None = None
                self._guard = threading.Lock()

            def send(self, obj: dict) -> None:
                with self._guard:
                    self._last = obj
                time.sleep(0.01)

            def recv_message(self, timeout=None):
                time.sleep(0.01)
                with self._guard:
                    req = self._last
                return {"jsonrpc": "2.0", "id": req["id"],
                        "result": {"echo": req["method"]}}

            def close(self) -> None:
                pass

        client._conn = SlowFakeConn()
        client.negotiated = {"instance_id": "run-test"}
        results: list = []
        errors: list = []

        def worker(method: str) -> None:
            try:
                results.append((method, client.call(method)))
            except BaseException as exc:  # noqa: BLE001
                errors.append(exc)

        threads = [threading.Thread(target=worker, args=(f"m{i}",))
                   for i in range(6)]
        for thread in threads:
            thread.start()
        for thread in threads:
            thread.join(timeout=10)
        assert not errors, errors
        assert len(results) == 6
        # Каждый вызов получил ответ со СВОИМ методом (без подмены).
        for method, result in results:
            assert result == {"echo": method}
