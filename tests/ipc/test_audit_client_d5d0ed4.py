"""Регрессии повторного аудита d5d0ed4 для IPC-клиента: N02, C05.

Тайм-аут командного запроса на молчащем соединении — документированная
ошибка клиента, а не AttributeError на None из цикла ожидания; разрыв
последовательности событий требует пересинхронизации до вызова обработчика.
"""

from __future__ import annotations

import socket

import pytest
from bypass_manager_ipc.client import IpcClient, _EventStream
from bypass_manager_ipc.errors import IpcClientError
from bypass_manager_ipc.transport import ClientConnection


class TestAuditD5d0ed4Client:
    def test_c05_sequence_gap_triggers_resync(self) -> None:
        # Аудит d5d0ed4, C05: событие seq=4 после курсора 1 — разрыв;
        # RESYNC_REQUIRED до вызова обработчика, курсор не принимается.
        client = IpcClient("/nonexistent-test-dir")
        received: list[dict] = []
        stream = _EventStream(client, received.append, 1)

        class MockConn:
            def __init__(self) -> None:
                self.responses = [
                    {"id": 1, "result": {}},
                    {"method": "event", "params": {"seq": 4}},
                ]

            def send(self, msg) -> None:
                pass

            def recv_message(self, timeout=None):
                return self.responses.pop(0) if self.responses else None

            def close(self) -> None:
                pass

        with pytest.raises(IpcClientError) as exc_info:
            stream._subscribe_and_stream(MockConn())
        assert exc_info.value.kind == "RESYNC_REQUIRED"
        assert received == []

    def test_c05_continuous_events_reach_handler(self) -> None:
        # Контроль: непрерывная последовательность (2 после курсора 1)
        # передаётся обработчику, курсор растёт.
        client = IpcClient("/nonexistent-test-dir")
        received: list[dict] = []
        stream = _EventStream(client, received.append, 1)

        class MockConn:
            def __init__(self) -> None:
                self.responses = [
                    {"id": 1, "result": {}},
                    {"method": "event", "params": {"seq": 2}},
                ]

            def send(self, msg) -> None:
                pass

            def recv_message(self, timeout=None):
                # После первого события поток крутится на None — остонавим.
                if self.responses:
                    return self.responses.pop(0)
                stream._stop.set()
                return None

            def close(self) -> None:
                pass

        stream._subscribe_and_stream(MockConn())
        assert received == [{"seq": 2}]
        assert stream._after_seq == 2

    def test_n02_command_timeout_is_typed_error(self, tmp_path) -> None:
        # Молчащий второй конец сокета + короткий дедлайн: команда обязана
        # вернуть TimeoutError (или ошибку с kind), а не AttributeError.
        client = IpcClient(tmp_path)
        cmd, peer = socket.socketpair()
        with cmd, peer:
            client._conn = ClientConnection(cmd)
            try:
                client.call("state.get", timeout=0.02)
            except AttributeError as exc:
                pytest.fail(str(exc))
            except Exception as exc:
                assert isinstance(exc, TimeoutError) or hasattr(exc, "kind")
            else:
                pytest.fail("тайм-аут команды не заявлен")
            finally:
                client.close()
